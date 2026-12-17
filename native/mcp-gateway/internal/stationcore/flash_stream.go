//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/strictjson"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// A built-in partition table can only replace a failed preflight against this
// USB generation. The registry also checks the archived offer at admission.
func (s *Station) streamRetry(r request, original string) (object, error) {
	d := r.data
	for _, k := range []string{"url", "sha256", "system_storage", "media", "reset_after", "verify_archive", "memory_budget"} {
		if _, has := d[k]; has {
			return nil, problem(400, "built-in layout retry uses the original image and target disk")
		}
	}
	reply, e := s.readJob(r, original)
	if e != nil {
		return nil, e
	}
	t := reply["task"].(*stationtask.TaskReceipt)
	data, err := strictjson.Decode(t.Flash)
	f, ok := data.(object)
	if err != nil || !ok {
		return nil, problem(409, "invalid stream receipt")
	}
	offer := child(f, "builtin_layout")
	bad := problem(409, "原极速刷机任务无法使用内置分区表，请重新检查镜像和刷机设备")
	if t.Actor != r.actor || t.State != "failed" || f["operation"] != "stream" || f["write_result"] != "not-started" || f["recovery_required"] == true || offer == nil || f["target_id"] != d["target_id"] || f["target_generation"] != d["target_generation"] {
		return nil, bad
	}
	sha := text(d, "builtin_layout_sha256")
	if sha == "" {
		sha = text(offer, "recommended_sha256")
	}
	choices, _ := offer["choices"].([]any)
	if sha == "" || !slices.ContainsFunc(choices, func(choice any) bool { c, _ := choice.(object); return c["archive_sha256"] == sha }) {
		return nil, problem(409, "请选择与原镜像匹配的内置分区表")
	}
	m := maps.Clone(d)
	m["url"], m["sha256"], m["system_storage"] = f["source_url"], sha, offer["system_disk"]
	for _, key := range []string{"media", "reset_after", "verify_archive", "memory_budget"} {
		if value, ok := f[key]; ok {
			m[key] = value
		}
	}
	return m, nil
}

type streamIntent struct {
	opts             stationtask.StreamOptions
	prepare          bool
	prepared, digest string
	zip              bool
}

func (s *Station) streamIntent(r request) (streamIntent, error) {
	m := r.data
	var out streamIntent
	bad := problem(400, "invalid fast flashing request")
	if !r.only("url", "sha256", "target_id", "target_generation", "system_storage", "media", "reset_after", "memory_budget", "verify_archive", "builtin_layout_from", "builtin_layout_sha256", "prepare_only", "prepared_stream_from", "binding_revision") || !requestPattern.MatchString(text(m, "request_id")) {
		return out, bad
	}
	for _, k := range []string{"connection_id", "kind"} {
		if _, set := m[k]; set {
			return out, bad
		}
	}
	for _, k := range []string{"prepare_only", "verify_archive", "reset_after"} {
		if v, ok := m[k]; ok {
			if _, b := v.(bool); !b {
				return out, bad
			}
		}
	}
	for _, k := range []string{"prepared_stream_from", "builtin_layout_from"} {
		if _, set := m[k]; set && !taskID.MatchString(text(m, k)) {
			return out, bad
		}
	}
	for _, k := range []string{"sha256", "system_storage", "builtin_layout_sha256"} {
		if v, ok := m[k]; ok {
			if _, b := v.(string); !b {
				return out, bad
			}
		}
	}
	original := text(m, "builtin_layout_from")
	out.prepare = m["prepare_only"] == true
	out.prepared = text(m, "prepared_stream_from")
	if out.prepare && out.prepared != "" || (out.prepare || out.prepared != "") && original != "" || original == "" && m["builtin_layout_sha256"] != nil {
		return out, bad
	}
	if original != "" {
		v, e := s.streamRetry(r, original)
		if e != nil {
			return out, e
		}
		m = v
	}
	source := text(m, "url")
	archive, ok := stationtask.StreamSource(source)
	if !ok {
		return out, problem(400, "fast flashing requires a tar or ZIP system package")
	}
	out.zip = strings.HasSuffix(archive, ".zip")
	if original != "" && out.zip {
		return out, problem(409, "ZIP 极速刷机从包内读取分区表，请使用原镜像链接重新提交")
	}
	media := []string{"system"}
	if input, ok := m["media"]; ok {
		raw, _ := json.Marshal(input)
		if json.Unmarshal(raw, &media) != nil || len(media) == 0 || len(media) > 2 {
			return out, bad
		}
		if slices.Equal(media, []string{"nor", "system"}) {
			slices.Reverse(media)
		}
		if !slices.Equal(media, []string{"nor"}) && !slices.Equal(media, []string{"system"}) && !slices.Equal(media, []string{"system", "nor"}) {
			return out, bad
		}
	}
	storage := text(m, "system_storage")
	if storage == "" || media[0] != "system" {
		storage = "auto"
	}
	limit := int64(1024 << 20)
	if len(media) == 2 && !out.zip {
		limit = 1280 << 20
	}
	budget, e := intField(m, "memory_budget", limit, 128<<20, 64<<30)
	if e != nil {
		return out, e
	}
	o := stationtask.StreamOptions{Source: source, Checksum: text(m, "sha256"), Storage: storage, Media: media, Reset: m["reset_after"] != false, Memory: budget, Verify: m["verify_archive"] == true, OriginalID: original}
	if !o.ValidFor("k3") && !o.ValidFor("k1") {
		return out, bad
	}
	// Preserve the exact legacy fingerprint, including omitted vs empty SHA.
	identity := object{"operation": "stream", "target_id": m["target_id"], "target_generation": m["target_generation"], "url": source, "sha256": m["sha256"], "system_storage": storage, "reset_after": o.Reset, "memory_budget": budget}
	if !slices.Equal(media, []string{"system"}) {
		identity["media"] = media
	}
	if o.Verify {
		identity["verify_archive"] = true
	}
	if original != "" {
		identity["builtin_layout_from"] = original
	}
	if out.prepare || out.prepared != "" {
		identity["serial"], identity["prepare_only"], identity["binding_revision"], identity["prepared_stream_from"] = m["serial"], out.prepare, m["binding_revision"], m["prepared_stream_from"]
	}
	out.digest = fingerprint(stationconfig.CompactASCII(identity))
	out.opts = o
	return out, nil
}

// The regular K1 image loader lacks the maintenance loader's RAM readback.
func k1NamedLoader(profile object) bool {
	return profile["chip_family"] == "k1" && strings.HasSuffix(text(child(profile, "identity"), "version-bootloader"), "-decklab-k1-flash")
}

func streamNOR(flags map[string]bool, k1Disk bool) bool {
	return flags["stream_flash_v2"] && (!k1Disk || flags["k1_stream_nor"])
}

func (s *Station) startStream(r request) (int, object, error) {
	if !r.canFlash() {
		return 403, nil, problem(403, "URL flash requires a board maintainer grant")
	}
	in, e := s.streamIntent(r)
	if e != nil {
		return 0, nil, e
	}
	prefix := "stream-"
	if in.prepare {
		prefix = "preview-"
	}
	q := stationtask.FlashPrepare{Action: prefix + "match", Actor: r.actor, RequestID: text(r.data, "request_id"), InputDigest: in.digest, Maintainer: r.flashMaintainer, BindingRevision: 1}
	old, e := s.registry.Prepare(r.ctx, q)
	if e != nil {
		return 0, nil, e
	}
	if old.TaskID != nil {
		return s.acceptedFlash(r, *old.TaskID)
	}
	if in.prepare {
		q.StreamOptions = &in.opts
	}
	a, e := s.newDiskAttempt(r, q)
	if e != nil {
		return 0, nil, e
	}
	if r.actor != "web" {
		a.q.ClientID = ""
	}
	a.prefix = prefix
	chip := text(a.profile, "chip_family")
	if a.profile["id"] != "auto-spacemit-gpt-v1" || chip != "k1" && chip != "k3" {
		return 409, nil, problem(409, "fast flashing requires a detected K1/K3 USB target")
	}
	o := in.opts
	if !o.ValidFor(chip) {
		return 400, nil, problem(400, "invalid disk or layout for the selected chip")
	}
	bootROM := len(child(a.profile, "bootrom_identity")) != 0
	canPrepare := bootROM && (chip == "k3" || a.k1Disks) && a.canReadNOR(s)
	flags := s.flashFeatures(r.ctx)
	nor := slices.Contains(o.Media, "nor")
	if a.k1Write && nor && !streamNOR(flags, true) {
		return 409, nil, problem(409, "当前执行器不支持在 K1 选盘时从 URL 写入 NOR，请使用普通刷机。")
	}
	if a.k1Write && o.Storage != "auto" && !o.ActiveSystemOnly() && !stationflash.IsK1Disk(o.Storage) {
		return 409, nil, problem(409, "请从 K1 磁盘列表中选择已核实容量的系统盘。")
	}
	if !a.k1Write && (a.k1Maintenance || k1NamedLoader(a.profile) || chip == "k1" && canPrepare) && !o.ActiveSystemOnly() {
		return 409, nil, problem(409, "当前 K1 查盘加载器仅支持按分区名刷写活动系统盘，无法指定物理磁盘或通过 URL 写入 NOR。请重新进入 BootROM，使用普通刷机并核对写入范围。")
	}
	if chip == "k1" && in.prepared != "" && (!a.k1Maintenance || !a.k1Disks || a.k1LoaderIdentity == nil) {
		return 409, nil, problem(409, "K1 查盘加载器已变化，请重新进入下载模式并准备刷机。")
	}
	if !flags["stream_flash_v2"] && (in.zip || o.OriginalID != "" || o.Verify || nor || chip == "k1" && !a.k1Write && !o.ActiveSystemOnly()) {
		return 409, nil, problem(409, "当前执行器的 URL 刷机不支持所选选项，请使用普通刷机")
	}
	if in.prepare {
		if !canPrepare {
			return 409, nil, problem(409, "当前 BootROM 无可用的 URL 刷机临时加载器")
		}
		return a.launch(s, r, a.prepareStream)
	}
	if bootROM {
		if canPrepare {
			return 409, object{"code": "stream-prepare-required", "target_id": a.q.TargetID, "target_generation": a.q.Generation},
				problem(409, "BootROM requires prepare_stream_flash first. Review its new loader generation before confirming.")
		}
		return 409, nil, problem(409, "URL flash requires a verified local USB loader. Check flash_capabilities for this target.")
	}
	a.q.Details, e = flashDocument(struct {
		stationtask.StreamOptions
		Prepared string `json:"prepared_stream_from,omitempty"`
	}{o, in.prepared}, 16<<10)
	if e != nil {
		return 0, nil, e
	}
	payload := object{"version": 1, "device": a.device, "chip_family": chip, "source_url": o.Source, "system_storage": o.Storage, "memory_budget": o.Memory, "reset_after": o.Reset}
	if a.k1Write && nor {
		payload["board_serial"] = a.q.Serial
	}
	if !slices.Equal(o.Media, []string{"system"}) {
		payload["media"] = o.Media
	}
	if r.actor != "web" {
		payload["restrict_source"] = true
	} else {
		sources, err := stationimage.Sources(s.config.ImageBrowse, s.config.ImageDownload)
		if err != nil {
			return 400, nil, problem(400, "invalid organization image source")
		}
		if sources["internal"].Contains(o.Source) {
			payload["insecure_source"] = true
		}
	}
	if o.Checksum != "" {
		payload["archive_sha256"] = o.Checksum
	}
	if o.Verify {
		payload["verify_archive"] = true
	}
	if o.OriginalID != "" {
		payload["use_builtin_layout"] = true
	}
	inspectSystem := slices.Contains(o.Media, "system") && (a.k1Write || chip == "k1" && in.prepared != "" || chip == "k3" && a.canReadNOR(s))
	return a.launch(s, r, func(j *job) error { return a.stream(j, payload, inspectSystem) })
}

func (a *diskAttempt) prepareStream(j *job) error {
	err := a.startStreamLoader(j)
	end := a.record("finish")
	o := a.q.StreamOptions
	if err == nil && slices.Contains(o.Media, "system") {
		var selected string
		if a.k1Disks {
			selected = "active"
			end.Inventory, err = a.k1WriteInventory(j)
			if err == nil && a.k1Write {
				selected, err = stationflash.K1SystemDisk(end.Inventory, o.Storage)
			}
		} else {
			selected, err = a.streamStorage(j, o.Storage)
		}
		if err == nil {
			end.Result, err = json.Marshal(selected)
		}
	}
	return a.finish(j, end, err)
}

func (a *diskAttempt) startStreamLoader(j *job) error {
	if e := a.issue(j); e != nil {
		return e
	}
	if e := a.makeLoader(j, "nor"); e != nil {
		return e
	}
	if e := a.events(j)(object{"event": "phase", "phase": "preparing-loader"}); e != nil {
		return e
	}
	if e := a.check(j); e != nil {
		return e
	}
	if e := a.prepareLoader(j); e != nil {
		return e
	}
	if a.k1Disks {
		if !slices.Contains(a.q.StreamOptions.Media, "system") {
			// Firmware-only preparation verifies the loader and board, even
			// when there is no system disk to enumerate.
			return a.publishLoader(j, stationflash.K1NOR)
		}
		// k1Inventory performs the fresh identity check and disk discovery
		// together. Publish that observation, not an earlier USB snapshot.
		return nil
	}
	return a.publishLoader(j, stationflash.K3RAM)
}

func (a *diskAttempt) k1WriteInventory(j *job) (json.RawMessage, error) {
	inventory, observation, err := a.k1Inventory(j)
	if err != nil {
		return nil, err
	}
	disks, _ := inventory["storages"].([]object)
	if inventory["inventory_scope"] != "physical" || len(disks) == 0 {
		return nil, problem(409, "K1 未检测到系统盘，请检查存储设备后重新准备。")
	}
	raw, err := flashDocument(inventory, 64<<10)
	if err != nil {
		return nil, err
	}
	if a.q.StreamOptions != nil {
		q := a.record("loader-observation")
		q.Observation = observation
		return raw, a.persist(j, q)
	}
	return raw, nil
}
