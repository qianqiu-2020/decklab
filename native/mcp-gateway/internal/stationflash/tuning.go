package stationflash

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
)

// TuningStore serializes updates to the collector's bounded calibration file.
// Its keys describe USB links. They never establish the identity of a board.
type TuningStore struct{ mu sync.Mutex }

func usbPort(d Document) string {
	b, _ := json.Marshal(d["port_path"])
	var path []int
	if json.Unmarshal(b, &path) != nil || len(path) == 0 {
		return ""
	}
	for _, p := range path {
		if p < 0 || p > 255 {
			return ""
		}
	}
	return PhysicalPort(d)
}
func UseUSB2(d Document, speed, ports string) bool {
	if speed == "usb2" {
		return true
	}
	port := strings.ReplaceAll(usbPort(d), "-", ".")
	if port != "" {
		for item := range strings.SplitSeq(ports, ",") {
			if strings.TrimSpace(item) == port {
				return true
			}
		}
	}
	return false
}

func rate(v any) float64 {
	var x float64
	switch t := v.(type) {
	case json.Number:
		n, e := t.Float64()
		if e != nil {
			return -1
		}
		x = n
	case float64:
		x = t
	case int:
		x = float64(t)
	case int64:
		x = float64(t)
	default:
		return -1
	}
	if x < 0 || x > 1e11 || math.IsNaN(x) || math.IsInf(x, 0) {
		return -1
	}
	return x
}

// NormalizeTuning keeps compatible throughput measurements made by older
// clients without forwarding retired transfer options to the executor.
func NormalizeTuning(t Document) Document {
	codec := str(t, "codec")
	if strings.EqualFold(codec, "dlz") || strings.EqualFold(codec, "dlz1") {
		codec = "gzip"
	}
	if codec != "gzip" && codec != "raw" || rate(t["usb_bps"]) <= 0 {
		return nil
	}
	out := Document{"codec": codec}
	for k, v := range t {
		switch k {
		case "codec", "dlz_bps", "zstd_level":
			continue
		case "background":
			if _, ok := v.(bool); !ok {
				return nil
			}
			continue
		case "usb_bps", "gzip_bps", "write_bps":
			if rate(v) < 0 {
				return nil
			}
		case "run_bytes", "gzip_level":
			switch n := v.(type) {
			case json.Number:
				if _, e := n.Int64(); e != nil {
					return nil
				}
			case int, int64:
			default:
				return nil
			}
		default:
			return nil
		}
		out[k] = v
	}
	return out
}

func normalizeEntry(d Document) bool {
	old := sub(d, "tuning")
	t := NormalizeTuning(old)
	if t == nil || str(d, "key") == "" {
		return false
	}
	d["tuning"] = t
	m := sub(d, "measured")
	for _, k := range []string{"zstd_level", "dlz_bps", "background"} {
		delete(m, k)
	}
	if old["codec"] != t["codec"] || old["background"] == true {
		d["predicted"], d["codecs"] = Document{}, []any{}
	} else {
		codecs, _ := d["codecs"].([]any)
		keep := []any{}
		for _, v := range codecs {
			if c, ok := v.(Document); ok && (c["name"] == "gzip" || c["name"] == "raw") {
				keep = append(keep, c)
			}
		}
		d["codecs"] = keep
	}
	return true
}

func loadTuning(root string) []Document {
	d, _ := ReadReceipt(root, "tuning.json", 4<<20)
	entries, _ := d["entries"].([]any)
	var out []Document
	for _, row := range entries {
		if v, ok := row.(Document); ok && str(v, "key") != "" {
			out = append(out, v)
		}
	}
	return out
}

func tuningFor(entries []Document, key string) Document {
	var exact, other Document
	for _, d := range entries {
		if d["chip_family"] != "k3" || !normalizeEntry(d) {
			continue
		}
		if d["key"] == key {
			exact = d
		} else if other == nil || rate(d["measured_at"]) > rate(other["measured_at"]) {
			other = d
		}
	}
	if exact != nil {
		exact["scope"] = "port"
		return exact
	}
	if other != nil {
		other["scope"] = "chip"
	}
	return other
}

func (s *TuningStore) Find(root string, d Document) Document {
	port := usbPort(d)
	if port == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return tuningFor(loadTuning(root), "k3@"+port)
}
func (s *TuningStore) update(root, key string, entry Document) (Document, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := []Document{}
	for _, prev := range loadTuning(root) {
		if prev["key"] != key {
			entries = append(entries, prev)
		}
	}
	if entry != nil {
		entries = append(entries, entry)
	}
	if len(entries) > 64 {
		entries = entries[len(entries)-64:]
	}
	raw, err := json.Marshal(Document{"version": 1, "entries": entries})
	if err != nil || len(raw) > 4<<20 {
		return nil, invalidStorage("invalid calibration data")
	}
	config := tuningFor(entries, key)
	receipt, e := json.Marshal(Document{"ok": true, "configuration": config})
	if e != nil || len(receipt) > 16<<10 {
		return nil, invalidStorage("calibration exceeds receipt size limit")
	}
	if e = os.MkdirAll(root, 0700); e != nil {
		return nil, e
	}
	if e = stationowner.ReplacePrivate(filepath.Join(root, "tuning.json"), raw, nil); e != nil {
		return nil, e
	}
	return config, nil
}

func (s *TuningStore) Forget(root string, d Document) (Document, error) {
	port := usbPort(d)
	if port == "" {
		return nil, invalidIntent("missing calibration USB port")
	}
	return s.update(root, "k3@"+port, nil)
}
func CalibrationDisk(d string) bool { return d == "auto" || physicalDisk.MatchString(d) }
func (s *TuningStore) Record(root string, d Document, serial, storage string, write bool, result Document) (Document, error) {
	port := usbPort(d)
	identity := sub(result, "identity")
	observed := str(identity, "eeprom-serial")
	if observed == "" {
		observed = str(identity, "serialno")
	}
	disk := str(result, "system_disk")
	prediction := sub(result, "predicted")
	measured := sub(result, "measured")
	if measured == nil {
		measured = Document{}
	}
	key := "k3@" + port
	entry := Document{"key": key, "chip_family": "k3", "port": port, "board_serial": observed, "measured_at": time.Now().Unix(), "system_disk": disk, "measured": measured, "codecs": result["codecs"], "predicted": prediction, "tuning": result["tuning"]}
	if port == "" || serial == "" || observed != serial || result["ok"] != true || !physicalDisk.MatchString(disk) || storage != "auto" && storage != disk ||
		!normalizeEntry(entry) || sub(entry, "predicted")["write_measured"] != write || write && rate(sub(entry, "tuning")["write_bps"]) <= 0 {
		return nil, invalidStorage("calibration did not confirm the selected board, disk and measurements")
	}
	return s.update(root, key, entry)
}
