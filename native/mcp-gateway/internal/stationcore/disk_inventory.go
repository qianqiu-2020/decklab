//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func (s *Station) loaderAvailable(family, mode string, usb2 bool) bool {
	m, e := stationflash.LoadMaterials(s.config.Loaders)
	return e == nil && m.Installed(family, mode, usb2)
}

// A disk operation stays attached to the accepted task across loader changes.
// The USB device, profile and generation only change after an observed handoff.
type diskAttempt struct {
	q                 stationtask.FlashPrepare
	profile, device   object
	workspace, prefix string
	storage           bool
	k1LoaderIdentity  object
	k1Disks           bool
	cardInventory     object
	k1Maintenance     bool
	k1Write           bool
	settled           chan error
	restoreTarget     view
	previousBoot      string
	issuedAt          float64
}

func (s *Station) startStorage(r request) (int, object, error) {
	m := r.data
	if !r.canFlash() {
		return 403, nil, problem(403, "USB storage inspection requires board maintainer access")
	}
	if r.actor == "web" && !r.owner && text(m, "serial") == "" {
		return 409, nil, problem(409, "USB storage inspection requires the previously verified board")
	}
	if !r.only("target_id", "target_generation", "removable", "inventory_only", "read_system", "temporary_snapshot", "binding_revision", "include_versions") || m["connection_id"] != nil || !requestPattern.MatchString(text(m, "request_id")) {
		return 400, nil, problem(400, "invalid USB storage request")
	}
	identity := object{"operation": "nor-workspace", "serial": m["serial"], "binding_revision": m["binding_revision"], "target_id": m["target_id"], "target_generation": m["target_generation"]}
	for _, k := range []string{"removable", "inventory_only", "read_system", "include_versions", "temporary_snapshot"} {
		if raw, ok := m[k]; ok {
			v, valid := raw.(bool)
			if !valid {
				return 400, nil, problem(400, k+" must be boolean")
			}
			if v {
				identity[k] = true
			}
		}
	}
	if m["removable"] == true && (text(m, "serial") == "" || m["inventory_only"] != true || m["read_system"] != true || m["include_versions"] == true || m["temporary_snapshot"] == true) {
		return 400, nil, problem(400, "请指定已核对的板号，只读取制卡介质清单，不要同时读取系统版本或备份。")
	}
	if m["inventory_only"] == true && m["read_system"] != true || m["include_versions"] == true && m["inventory_only"] != true {
		return 400, nil, problem(400, "disk inventory requires a system storage read")
	}
	q := stationtask.FlashPrepare{Action: "match", Actor: r.actor, RequestID: text(m, "request_id"), InputDigest: fingerprint(stationconfig.CompactASCII(identity)), IncludeVersions: m["include_versions"] == true, Removable: m["removable"] == true, Maintainer: r.flashMaintainer}
	if m["inventory_only"] != true {
		q.Action, q.BindingRevision = "execute-match", 1
	}
	old, e := s.registry.Prepare(r.ctx, q)
	if e != nil {
		return 0, nil, e
	}
	if old.TaskID != nil {
		return s.acceptedFlash(r, *old.TaskID)
	}
	a, e := s.newDiskAttempt(r, q)
	if e != nil {
		return 0, nil, e
	}
	if m["inventory_only"] != true {
		return a.openStorage(s, r)
	}
	if !a.liveK1() && !a.canReadNOR(s) {
		return 409, nil, problem(409, "disk inventory requires a detected K1 or K3 USB target and a compatible loader")
	}
	if m["removable"] == true {
		if !s.flashFeatures(r.ctx)["removable_media"] || (a.profile["chip_family"] == "k1" && !a.k1Write) {
			return 409, nil, problem(409, "当前加载器不支持制卡，请更新工位并重新进入下载模式。")
		}
		return a.launch(s, r, a.inventoryCards)
	}
	return a.launch(s, r, a.inventory)
}

func (s *Station) newDiskAttempt(r request, q stationtask.FlashPrepare) (*diskAttempt, error) {
	row, e := s.submittedFlash(r)
	if e != nil {
		return nil, e
	}
	q.Serial = serialOf(row)
	if q.Serial == "" {
		return nil, problem(409, "USB storage inspection requires the previously verified board")
	}
	if q.Action != "calibrate-match" && q.Action != "stream-match" && r.data["binding_revision"] != json.Number("1") {
		return nil, problem(409, "flash binding changed; refresh capabilities")
	}
	if q.Proof, e = r.proof(); e != nil {
		return nil, e
	}
	doc, e := usbDoc(row)
	if e != nil {
		return nil, e
	}
	p, d := child(doc, "profile"), child(doc, "device")
	if s.config.Flash == nil || doc["supported"] != true || d["usb_address"] == nil || !stationflash.ValidProfile(p) || p["id"] != "auto-spacemit-gpt-v1" && q.Action != "preview-match" && q.Action != "execute-match" {
		return nil, problem(409, "USB operation requires a supported SpacemiT target")
	}
	selected, e := stationtask.ObserveUSB(doc)
	if e != nil {
		return nil, e
	}
	q.Selector = selected.Selector
	q.TaskID, q.ClientID, q.TargetID, q.Generation = randomID(), r.client, row.ID, row.Generation
	a := &diskAttempt{q: q, profile: p, device: d, cardInventory: child(doc, "removable_media"), k1Maintenance: k1MaintenanceLoader(doc)}
	if p["chip_family"] == "k1" && (q.Action == "match" || q.Action == "preview-match" || q.Action == "stream-match") {
		flags := s.flashFeatures(r.ctx)
		a.k1Disks = k1DiskListSupported(doc, flags)
		a.k1Write = k1DiskWriteSupported(doc, flags)
		if a.k1Maintenance && q.Action != "match" {
			a.k1LoaderIdentity = child(doc, "identity")
		}
	}
	return a, nil
}

func k1DiskListSupported(doc object, flags map[string]bool) bool {
	return flags["k1_disk_inventory"] && (doc["mode"] == "bootrom" || k1MaintenanceLoader(doc))
}

func k1DiskWriteSupported(doc object, flags map[string]bool) bool {
	return flags["k1_disk_write"] && k1DiskListSupported(doc, flags) && (doc["mode"] == "bootrom" ||
		child(doc, "identity")["version-bootloader"] == stationflash.K1DiskVersion)
}

// Older maintenance loaders can list devices but only write named partitions.
func k1MaintenanceLoader(doc object) bool {
	return child(doc, "profile")["chip_family"] == "k1" &&
		strings.HasSuffix(text(child(doc, "identity"), "version-bootloader"), "-decklab-k1-nor")
}

func (a *diskAttempt) canReadNOR(s *Station) bool {
	if len(child(a.profile, "bootrom_identity")) != 0 {
		return s.loaderAvailable(text(a.profile, "chip_family"), "nor", false)
	}
	return a.profile["chip_family"] == "k3" && a.profile["ram_loader_protocol"] == stationflash.K3RAM
}

// A running K1 U-Boot needs no handoff. The maintenance build can also
// enumerate disks independently of the active GPT returned by discovery.
func (a *diskAttempt) liveK1() bool {
	return a.profile["chip_family"] == "k1" && len(child(a.profile, "bootrom_identity")) == 0 &&
		text(a.profile, "ram_loader_protocol") == ""
}

func (a *diskAttempt) launch(s *Station, r request, run func(*job) error) (int, object, error) {
	j := &job{s: s, r: r, kind: text(r.data, "kind"), run: run, settled: a.settled}
	if a.storage {
		ws := &storageWorkspace{j: j, w: &writeAttempt{diskAttempt: a}, selected: make(chan struct{})}
		j.run = ws.run
		j.stageUpload = ws.upload
		j.selection = ws
	}
	j.accept = func(j *job, cap stationtask.WorkerCapacity) (stationtask.Accepted, error) {
		if e := s.checkBoardInput(r, a.q.Serial); e != nil {
			return stationtask.Accepted{}, e
		}
		q := a.q
		q.WorkerCapacity = &cap
		q.Action = a.prefix + "accept"
		if a.storage {
			q.Action += "-workspace"
		}
		return flashAccepted(s.registry.Prepare(r.ctx, q))
	}
	return j.launchFlash(a.q.TaskID, a.q.Serial)
}
func (a *diskAttempt) record(action string) stationtask.FlashPrepare {
	if a.storage && (action == "handoff" || action == "loader-observation") {
		action = "workspace-" + action
	}
	return stationtask.FlashPrepare{Action: a.prefix + action, TaskID: a.q.TaskID, Actor: a.q.Actor, Generation: a.q.Generation, Proof: a.q.Proof}
}
func (a *diskAttempt) persist(j *job, q stationtask.FlashPrepare) error {
	_, e := j.s.registry.Prepare(j.ctx, q)
	return e
}
func (a *diskAttempt) issue(j *job) error {
	return a.issueWithInventory(j, nil)
}
func (a *diskAttempt) issueWithInventory(j *job, inventory json.RawMessage) error {
	if e := j.flashCheck(); e != nil {
		return e
	}
	if e := j.s.checkBoardInput(j.r, a.q.Serial); e != nil {
		return e
	}
	if a.prefix == "execute-" || a.prefix == "stream-" {
		// Remember the *original* serial attachment before the USB reset.
		// A reattached or reassigned port must never inherit a key.
		a.restoreTarget, _ = j.s.selectView("", a.q.Serial, "")
		a.issuedAt = epoch()
		if v := a.restoreTarget; v.live() {
			if known := v.a.verifiedADB.Load(); known != nil && known.Serial == v.serial() {
				a.previousBoot = known.BootID
			}
		}
	}
	q := a.record("issue")
	q.Inventory = inventory
	return a.persist(j, q)
}
func (a *diskAttempt) check(j *job) error {
	if e := j.flashCheck(); e != nil {
		return e
	}
	return a.persist(j, a.record("check"))
}
func (a *diskAttempt) events(j *job) stationflash.EventSink {
	return func(d object) error {
		q := a.record("event")
		raw, e := flashDocument(stationflash.Public(d), 8192)
		if e != nil {
			return e
		}
		q.Event = raw
		return a.persist(j, q)
	}
}
func (a *diskAttempt) binding() object {
	return flashBinding(a.q.TargetID, a.q.Generation, a.q.Serial, a.device, a.profile)
}

func (a *diskAttempt) finish(j *job, end stationtask.FlashPrepare, err error) error {
	db := j.s.registry
	if db.Lost() {
		return stationtask.ErrRegistryLost
	}
	end.Cleanup = confirmedCleanup(err)
	if err != nil {
		end.Error = flashFailure(err)
		end.Cancelled = errors.Is(err, context.Canceled) || end.Error == "task cancelled"
		var failed *stationflash.Failure
		if end.Action == "preview-finish" && errors.As(err, &failed) {
			end.FailureCode = failed.Code
		}
		if !end.Cleanup {
			end.Workspace = a.workspace
		}
	}
	ctx := context.WithoutCancel(j.ctx)
	_, e := db.Prepare(ctx, end)
	var bad *stationtask.QueueFailure
	if err == nil && errors.As(e, &bad) && (bad.Status == 400 || bad.Status == 413) {
		err = e
		end.Inventory, end.Result, end.Observation = nil, nil, nil
		end.Error = "USB operation returned an invalid receipt"
		_, e = db.Prepare(ctx, end)
	}
	if e != nil {
		db.Fence()
		return stationtask.ErrRegistryLost
	}
	if end.Cleanup && a.workspace != "" {
		j.s.cleanupFlash(a.workspace)
	}
	return err
}
func (a *diskAttempt) inventory(j *job) error {
	original := a.q.Generation
	if err := a.prepareInventory(j); err != nil {
		return a.finish(j, a.record("finish"), err)
	}
	q := a.record("finish")
	var result object
	var err error
	if a.profile["chip_family"] == "k1" {
		result, q.Observation, err = a.k1Inventory(j)
	} else {
		result, err = a.inventoryAtLoader(j)
		if err == nil && q.Generation != original {
			_, q.Observation, err = a.observeLoader(j, stationflash.K3RAM)
		}
	}
	// Publish a newly observed loader and its inventory in one transaction.
	if err == nil {
		q.Inventory, err = flashDocument(result, 65536)
	}
	return a.finish(j, q, err)
}

func (a *diskAttempt) prepareInventory(j *job) error {
	if e := a.issue(j); e != nil {
		return e
	}
	if a.liveK1() {
		return a.check(j)
	}
	if e := a.makeLoader(j, "nor"); e != nil {
		return e
	}
	if len(child(a.profile, "bootrom_identity")) != 0 {
		if e := a.check(j); e != nil {
			return e
		}
		if e := a.prepareLoader(j); e != nil {
			return e
		}
	}
	return a.check(j)
}

// The maintenance loader probes the EEPROM without reading a system image.
// Other loaders report the current GPT. Never reuse a cached layout.
func (a *diskAttempt) k1Inventory(j *job) (object, json.RawMessage, error) {
	if e := a.events(j)(object{"event": "progress", "phase": "reading-system-layout", "done": 0, "total": 0}); e != nil {
		return nil, nil, e
	}
	row, e := j.s.getFlash(j.ctx, a.q.TargetID, &a.q.Generation)
	if e != nil {
		return nil, nil, e
	}
	facts, e := j.s.inspectUSB(j.ctx, row, probeExpectation{})
	if e != nil {
		return nil, nil, e
	}
	p, id := child(facts.doc, "profile"), child(facts.doc, "identity")
	if facts.strong != a.q.Serial || facts.doc["mode"] != "loader" || facts.doc["supported"] != true ||
		facts.doc["chip"] != "k1" || p["id"] != "auto-spacemit-gpt-v1" || p["chip_family"] != "k1" || len(child(p, "bootrom_identity")) != 0 {
		return nil, nil, problem(409, "K1 disk inspection did not confirm the original board and loader")
	}
	if a.k1Disks && id["eeprom-serial"] != a.q.Serial {
		return nil, nil, problem(409, "K1 disk inventory requires a fresh matching EEPROM serial")
	}
	if a.k1Write && id["version-bootloader"] != stationflash.K1DiskVersion {
		return nil, nil, problem(409, "K1 选盘加载器已变化，请重新进入下载模式。")
	}
	var observation json.RawMessage
	if proof := a.k1LoaderIdentity; proof != nil {
		version := text(id, "version-bootloader")
		if version == "" || version != proof["version-bootloader"] || proof["eeprom-serial"] != facts.strong ||
			id["version-IC"] != proof["version-IC"] {
			return nil, nil, problem(409, "K1 maintenance loader changed during disk inspection")
		}
		if !a.k1Disks {
			// An active-GPT-only executor can report just Fastboot serialno.
			id["eeprom-serial"] = proof["eeprom-serial"]
		}
		loader := maps.Clone(facts.doc)
		delete(loader, "inspection")
		observation, e = flashDocument(loader, 64<<10)
		if e != nil {
			return nil, nil, e
		}
	}
	var inventory object
	if a.k1Disks {
		inventory, e = a.k1PhysicalDisks(j, facts)
	} else {
		inventory, e = stationflash.K1Inventory(child(facts.doc, "inspection"))
	}
	if e != nil {
		return nil, nil, e
	}
	if e := a.check(j); e != nil {
		return nil, nil, e
	}
	return inventory, observation, nil
}

func (a *diskAttempt) k1PhysicalDisks(j *job, facts probeFacts) (object, error) {
	if err := a.check(j); err != nil {
		return nil, err
	}
	id := child(facts.doc, "identity")
	if !k1DiskListSupported(facts.doc, j.s.flashFeatures(j.ctx)) || id["serialno"] != a.q.Serial {
		return nil, problem(409, "K1 disk list requires the same verified maintenance loader")
	}
	// Bind the fixed console queries to this enumeration. Do not substitute
	// an active GPT if the physical probe fails or returns no disks.
	p := maps.Clone(child(facts.doc, "profile"))
	p["identity"] = object{"serialno": a.q.Serial, "version-IC": id["version-IC"], "version-bootloader": id["version-bootloader"]}
	req := flashBinding(a.q.TargetID, a.q.Generation, a.q.Serial, child(facts.doc, "device"), p)
	req["mode"] = "partitions"
	raw, err := j.flashCall("storage-inventory", req, time.Minute, j.flashCheck, a.events(j))
	if err != nil {
		return nil, err
	}
	return stationflash.K1PhysicalInventory(raw)
}

func (a *diskAttempt) inventoryAtLoader(j *job) (object, error) {
	request := a.binding()
	request["mode"] = "partitions"
	event := a.events(j)
	if e := event(object{"event": "progress", "phase": "reading-system-layout", "done": 0, "total": 0}); e != nil {
		return nil, e
	}
	next := time.Now().Add(500 * time.Millisecond)
	check := func() error {
		if time.Now().Before(next) {
			return j.flashCheck()
		}
		next = time.Now().Add(500 * time.Millisecond)
		return a.check(j)
	}
	raw, e := j.flashCall("storage-inventory", request, time.Minute, check, event)
	if e != nil {
		return nil, e
	}
	var fetch stationflash.ReadExtent
	if a.q.IncludeVersions {
		fetch = func(q object) (object, error) {
			m := maps.Clone(request)
			m["storage_read"] = q
			return j.flashCall("storage-metadata", m, time.Minute, check, nil)
		}
	}
	out, e := stationflash.Inventory(raw, fetch, event)
	if e != nil {
		return nil, e
	}
	out["boot_priority_editable"] = out["boot_priority_editable"] == true && a.profile["ram_loader_protocol"] == stationflash.K3RAM
	return out, a.check(j)
}

func (a *diskAttempt) owner() stationartifact.Owner {
	o := stationartifact.Owner{Actor: a.q.Actor}
	if o.Actor != "web" {
		o.Serial = &a.q.Serial
	}
	return o
}
