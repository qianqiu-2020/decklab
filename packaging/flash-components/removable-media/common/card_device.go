package flashplan

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// RemovableRequest is decoded only by the card commands. A card plan cannot
// be sent to the ordinary execute handler (or vice versa).
type RemovableRequest struct {
	Request
	MediaID  string    `json:"media_id,omitempty"`
	CardPlan *cardPlan `json:"card_plan,omitempty"`
}

var cardUSBHint = regexp.MustCompile(`^[a-f0-9]{4}:[a-f0-9]{4}(/[a-zA-Z0-9]{4})?$`)

type cardDisk struct {
	Storage  string `json:"id"`
	Kind     string `json:"kind"`
	ID       string `json:"media_id"`
	Size     int64  `json:"size"`
	Sector   int64  `json:"sector_size"`
	Verified bool   `json:"capacity_verified"`
	USBHint  string `json:"usb_hint,omitempty"`
}

func (disk cardDisk) key() string {
	if disk.Kind == "sd" && disk.Storage == "mmc:0" {
		return "sd"
	}
	if disk.Kind == "usb" && len(disk.Storage) == 5 && strings.HasPrefix(disk.Storage, "usb:") && disk.Storage[4] >= '0' && disk.Storage[4] <= '6' {
		return "usb" + disk.Storage[4:]
	}
	return ""
}

func parseCardScan(text, family string) ([]cardDisk, error) {
	invalid := fmt.Errorf("missing or ambiguous removable media report")
	list := []cardDisk{}
	ended := false
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "DL_") {
			continue
		}
		if ended {
			return nil, invalid
		}
		if fields[0] == "DL_END" && len(fields) == 3 && fields[1] == "1" && fields[2] == strconv.Itoa(len(list)) {
			ended = true
			continue
		}
		if fields[0] != "DL_MEDIA" || (len(fields) != 4 && len(fields) != 5) || !hexDigest.MatchString(fields[3]) {
			return nil, invalid
		}
		blocks, err := strconv.ParseUint(fields[2], 10, 32)
		if err != nil || blocks < 131072 || blocks >= 0xffffffff {
			return nil, invalid
		}
		d := cardDisk{ID: fields[3], Size: int64(blocks) * cardSector, Sector: cardSector, Verified: true}
		switch {
		case fields[1] == "sd":
			d.Storage, d.Kind = "mmc:0", "sd"
		case family == "k3" && len(fields[1]) == 4 && strings.HasPrefix(fields[1], "usb"):
			d.Storage, d.Kind = "usb:"+fields[1][3:], "usb"
		default:
			return nil, invalid
		}
		if d.key() == "" || d.key() != fields[1] {
			return nil, invalid
		}
		if len(fields) == 5 {
			if d.Kind != "usb" || !cardUSBHint.MatchString(fields[4]) {
				return nil, invalid
			}
			d.USBHint = fields[4]
		}
		for _, seen := range list {
			if seen.ID == d.ID || seen.Storage == d.Storage {
				return nil, invalid
			}
		}
		list = append(list, d)
	}
	if !ended {
		return nil, invalid
	}
	return list, nil
}

// A stale USB target or a previous loader that happens to have the same
// version string must never direct a write to the active internal disk.
func cardScan(req Request, device Device) ([]cardDisk, error) {
	n, ok := device.(nativeDevice)
	if !ok {
		return nil, fmt.Errorf("card loader command unavailable")
	}
	if err := device.SetTimeout(executeTimeoutMS); err != nil {
		return nil, err
	}
	check := func() error {
		if err := checkChipFamily(req.Profile.ChipFamily, device); err != nil {
			return err
		}
		version, err := device.GetVar("version-bootloader")
		if err != nil {
			return err
		}
		var serial string
		switch req.Profile.ChipFamily {
		case "k1":
			if strings.TrimSpace(version) != k1DiskVersion {
				return fmt.Errorf("card loader required on K1")
			}
			serial, err = k1ReadIdentity(device, k1NORLoaderVersion)
			if err != nil {
				return err
			}
		case "k3":
			if !strings.HasSuffix(strings.TrimSpace(version), stockRAMVersion) {
				return fmt.Errorf("card loader required on K3")
			}
			image, e := readEEPROM(device)
			if e != nil {
				return e
			}
			serial = image.serial()
		default:
			return fmt.Errorf("unsupported card chip")
		}
		if serial == "" || serial != req.BoardSerial {
			return &IdentityMismatchError{"eeprom-serial"}
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, err
	}
	report, err := n.NativeCommand("deckmedia scan")
	if err != nil {
		return nil, fmt.Errorf("card loader unavailable: %w", err)
	}
	disks, err := parseCardScan(report, req.Profile.ChipFamily)
	if err != nil {
		return nil, err
	}
	if err = check(); err != nil {
		return nil, err
	}
	return disks, nil
}

func selectCard(req RemovableRequest, diskList []cardDisk) (cardDisk, error) {
	for _, disk := range diskList {
		if req.TargetStorage == disk.Storage && req.MediaID == disk.ID && disk.key() != "" && hexDigest.MatchString(disk.ID) {
			return disk, nil
		}
	}
	return cardDisk{}, fmt.Errorf("selected removable medium missing or changed")
}

type cardPlan struct {
	Version    int      `json:"version"`
	Board      string   `json:"board_serial"`
	TargetID   string   `json:"target_id"`
	Generation string   `json:"target_generation"`
	Binding    string   `json:"binding_digest"`
	Mode       string   `json:"mode"`
	Disk       cardDisk `json:"media"`
	Storage    string   `json:"target_storage"`
	Physical   string   `json:"physical_storage"`
	ImageType  string   `json:"image_type"`
	Artifact   Artifact `json:"artifact"`
	Ready      bool     `json:"ready"`
	Layout     bool     `json:"write_layout"`
	Verify     string   `json:"verify"`
	Total      int64    `json:"total_bytes"`
	Writes     []Write  `json:"writes"`
}

// Iterate a scatter/gather representation using one buffer, without
// materializing another copy of the OS or a capacity-sized disk image.
func (r *cardRegion) visit(buf []byte, fn func(offset int64, data []byte) error) error {
	pos := r.offset
	count := 0
	for _, fragment := range r.data {
		var f *os.File
		if fragment.file != "" {
			if e := safeRegular(fragment.file); e != nil {
				return e
			}
			source, err := os.Open(fragment.file)
			if err != nil {
				return err
			}
			f = source
		}
		for off := int64(0); off < fragment.size; {
			n := min(fragment.size-off, int64(len(buf)-count))
			dst := buf[count : count+int(n)]
			switch {
			case f != nil:
				if read, err := f.ReadAt(dst, fragment.offset+off); err != nil || int64(read) != n {
					f.Close()
					return fmt.Errorf("card source was truncated")
				}
			case fragment.data != nil:
				copy(dst, fragment.data[off:off+n])
			default:
				clear(dst)
			}
			count += int(n)
			off += n
			if count == len(buf) {
				if err := fn(pos, buf); err != nil {
					if f != nil {
						f.Close()
					}
					return err
				}
				pos += int64(count)
				count = 0
			}
		}
		if f != nil {
			if err := f.Close(); err != nil {
				return err
			}
		}
	}
	if count%cardSector != 0 {
		return io.ErrUnexpectedEOF
	}
	if count > 0 {
		return fn(pos, buf[:count])
	}
	return nil
}

func sealCard(req RemovableRequest, disk cardDisk, regions []cardRegion, emit Emit) (*cardPlan, error) {
	plan := &cardPlan{Version: 1, Board: req.BoardSerial, TargetID: req.TargetID, Generation: req.TargetGeneration,
		Mode: req.Mode, Disk: disk, Storage: disk.Storage, Physical: disk.Storage, ImageType: "card", Artifact: *req.Artifact,
		Ready: true, Layout: true, Verify: req.Verify, Binding: digest([]any{req.Device, req.Profile, req.Endpoint})}
	buf := make([]byte, cardChunk)
	for i := range regions {
		r := &regions[i]
		if emit != nil {
			if err := emit(Event{Event: "phase", Phase: "checking-image", Storage: disk.Storage, Partition: r.name}); err != nil {
				return nil, err
			}
		}
		hash := sha256.New()
		r.chunks = nil
		err := r.visit(buf, func(_ int64, chunk []byte) error {
			hash.Write(chunk)
			r.chunks = append(r.chunks, sha256.Sum256(chunk))
			return nil
		})
		if err != nil {
			return nil, err
		}
		sum := hex.EncodeToString(hash.Sum(nil))
		n := r.length()
		plan.Total += n
		plan.Writes = append(plan.Writes, Write{Storage: disk.Storage, Target: disk.Storage, Partition: r.name, Kind: r.kind,
			Offset: r.offset, Capacity: r.capacity, Size: n, WriteSize: n, SectorSize: cardSector, SHA256: sum, WriteSHA256: sum})
	}
	return plan, nil
}

func cardHashMatches(reply string, start, count int64, expected [32]byte) bool {
	want := fmt.Sprintf("DL_HASH %x %x %x", start, count, expected)
	return strings.TrimSpace(reply) == want
}

func transferCard(device Device, plan *cardPlan, regions []cardRegion, emit Emit, finalCheck func() error) (map[string]any, error) {
	disk := plan.Disk
	native, nativeOK := device.(nativeDevice)
	writer, writeOK := device.(nativeWriter)
	if !nativeOK || !writeOK || disk.key() == "" || !hexDigest.MatchString(disk.ID) || len(regions) == 0 {
		return nil, fmt.Errorf("missing removable media transport")
	}
	result := map[string]any{"write_result": "not-started", "verify_result": "not-started", "boot_result": "not-requested",
		"media_id": disk.ID, "target_storage": disk.Storage, "mode": plan.Mode,
		"board_serial": plan.Board, "target_generation": plan.Generation, "artifact_sha256": plan.Artifact.SHA256}
	fail := func(err error) (map[string]any, error) { return nil, &OutcomeError{Err: err, Result: result} }
	var done int64
	buf := make([]byte, cardChunk)
	for i := range regions {
		r := &regions[i]
		idx := 0
		err := r.visit(buf, func(off int64, chunk []byte) error {
			if idx >= len(r.chunks) || sha256.Sum256(chunk) != r.chunks[idx] {
				return fmt.Errorf("card content changed after preview")
			}
			idx++
			cmd := fmt.Sprintf("deckmedia write %s %s %x %x", disk.key(), disk.ID, off/cardSector, len(chunk)/cardSector)
			if err := device.Download(chunk, nil); err != nil {
				return err
			}
			// Reading the console can overwrite the download buffer. Send
			// the bounded write immediately, without any intervening command.
			result["write_result"] = "unknown-or-partial"
			if err := writer.NativeCommandQuiet(cmd); err != nil {
				return err
			}
			done += int64(len(chunk))
			return emit(Event{Event: "progress", Phase: "writing", Storage: disk.Storage, Partition: r.name, Done: done, Total: plan.Total})
		})
		if err != nil {
			return fail(err)
		}
	}
	if done != plan.Total {
		return fail(fmt.Errorf("incomplete card write"))
	}
	result["write_result"] = "completed"
	result["written_bytes"] = done
	// The source checks and the final identity check apply to every write.
	// Only issue media hash commands for a preview that opted in.
	if plan.Verify == "none" {
		result["verify_result"] = "not-requested"
		done = 0
	} else {
		result["verify_result"] = "failed"
		done = 0
		for _, r := range regions {
			if err := emit(Event{Event: "phase", Phase: "verifying", Storage: disk.Storage, Partition: r.name}); err != nil {
				return fail(err)
			}
			length := r.length()
			for i, want := range r.chunks {
				at := int64(i) * cardChunk
				n := min(int64(cardChunk), length-at)
				start, count := (r.offset+at)/cardSector, n/cardSector
				value, err := native.NativeCommand(fmt.Sprintf("deckmedia hash %s %s %x %x", disk.key(), disk.ID, start, count))
				if err != nil {
					return fail(err)
				}
				if !cardHashMatches(value, start, count, want) {
					return fail(fmt.Errorf("card readback mismatch: %s", r.name))
				}
				done += n
				if err = emit(Event{Event: "progress", Phase: "verifying", Storage: disk.Storage, Partition: r.name, Done: done, Total: plan.Total}); err != nil {
					return fail(err)
				}
			}
		}
		if done != plan.Total {
			return fail(fmt.Errorf("incomplete card readback"))
		}
	}
	if err := finalCheck(); err != nil {
		return fail(err)
	}
	if plan.Verify != "none" {
		result["verify_result"] = "verified"
	}
	result["ok"], result["verified_bytes"] = true, done
	return result, nil
}

// RunRemovable has no shell, restart, active-disk fallback, EC or NOR path.
// The station has already serialized access and owns the prepared workspace.
func RunRemovable(operation string, req RemovableRequest, device Device, emit Emit) (map[string]any, error) {
	if err := ValidateRequest(req.Request); err != nil {
		return nil, err
	}
	if req.BoardSerial == "" || req.TargetID == "" || req.TargetGeneration == "" || req.Device.VendorID != 0x361c || req.Device.USBAddress == 0 ||
		req.Profile.ID != "auto-spacemit-gpt-v1" || req.ResetAfter || req.Plan != nil || req.NORBaseline != nil || req.EC != nil ||
		req.RAMBoot != nil || req.BootMaterials != nil || req.DirectorySource != "" || req.PackageScope != "" || req.BootPriority != nil ||
		len(req.Selections) != 0 || req.StorageRead != nil || req.PreviousDevice != nil || req.IdentityOnly || req.SelectionUpdate {
		return nil, fmt.Errorf("card operations require one verified board and a fixed USB generation")
	}
	if operation != "media-inventory" && operation != "media-plan" && operation != "media-execute" {
		return nil, fmt.Errorf("unsupported card operation")
	}
	if emit == nil {
		emit = func(Event) error { return nil }
	}
	if err := emit(Event{Event: "phase", Phase: "reading-system-layout"}); err != nil {
		return nil, err
	}
	list, err := cardScan(req.Request, device)
	if err != nil {
		return nil, err
	}
	if operation == "media-inventory" {
		return map[string]any{"ok": true, "media": list, "board_serial": req.BoardSerial, "target_generation": req.TargetGeneration}, nil
	}
	if req.Verify == "" {
		req.Verify = "none"
	}
	if req.Artifact == nil || (req.Verify != "none" && req.Verify != "required" && req.Verify != "if-supported") || (req.Mode != cardBoot && req.Mode != cardProduction) ||
		(operation == "media-execute") != (req.CardPlan != nil) {
		return nil, fmt.Errorf("card writes require a complete package, explicit mode and valid verification policy")
	}
	disk, err := selectCard(req, list)
	if err != nil {
		return nil, err
	}
	prep, err := PrepareImage(req.Request, emit)
	if err != nil {
		return nil, err
	}
	regions, err := cardLayout(req.Request, disk, prep)
	if err != nil {
		return nil, fmt.Errorf("card image rejected: %w", err)
	}
	plan, err := sealCard(req, disk, regions, emit)
	if err != nil {
		return nil, err
	}
	if operation == "media-plan" {
		return map[string]any{"ok": true, "plan": plan, "requires_prepare": false}, nil
	}
	if req.TaskID == "" || req.TaskID != req.AttemptID || digest(plan) != digest(req.CardPlan) {
		return nil, fmt.Errorf("sealed card plan changed")
	}
	check := func() error {
		fresh, err := cardScan(req.Request, device)
		if err != nil {
			return err
		}
		d, e := selectCard(req, fresh)
		if e != nil || d != disk {
			return fmt.Errorf("selected removable medium missing or changed")
		}
		return nil
	}
	if err = check(); err != nil {
		return nil, err
	}
	return transferCard(device, plan, regions, emit, check)
}
