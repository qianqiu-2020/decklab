//go:build decklab_registry_slice

package stationcore

import (
	"maps"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func (r request) flashIntentDigest(kind string) string {
	fields := maps.Clone(r.data)
	for _, k := range []string{"request_id", "client_id", "key", "actor", "execution_lease"} {
		delete(fields, k)
	}
	return fingerprint(stationconfig.CompactASCII(object{"kind": kind, "input": fields}))
}
func (s *Station) startPreview(r request) (int, object, error) {
	if !r.canFlash() {
		return 403, nil, problem(403, "预览普通刷机需要目标板卡的维护者授权或工位主访问身份。")
	}
	d := r.data
	if !r.only("artifact_id", "target_id", "target_generation", "mode", "binding_revision", "selections", "verify", "target_storage", "media_id", "firmware_table", "firmware_artifact_id", "loader_source", "reset_after", "skip_ec") || d["connection_id"] != nil || d["kind"] != nil || !requestPattern.MatchString(text(d, "request_id")) {
		return 400, nil, problem(400, "invalid flash preview request")
	}
	if text(d, "target_id") == "" {
		return 409, nil, problem(409, "普通刷机预览需要当前 USB 目标编号与连接代次。")
	}
	q := stationtask.FlashPrepare{Action: "preview-match", Actor: r.actor, RequestID: text(d, "request_id"), InputDigest: r.flashIntentDigest("flash-preview"), Maintainer: r.flashMaintainer, BindingRevision: 1}
	existing, e := s.registry.Prepare(r.ctx, q)
	if e != nil {
		return 0, nil, e
	}
	if existing.TaskID != nil {
		return s.acceptedFlash(r, *existing.TaskID)
	}
	a, e := s.newDiskAttempt(r, q)
	if e != nil {
		return 0, nil, e
	}
	if r.actor != "web" {
		a.q.ClientID = ""
	}
	in, e := stationflash.Intent(d)
	if e != nil {
		return 400, nil, problem(400, e.Error())
	}
	if in["mode"] == "partitions" && len(in["selections"].([]any)) == 0 {
		return 409, nil, problem(409, "select at least one target partition")
	}
	if stationflash.CardMode(text(in, "mode")) {
		if e = a.checkCardChoice(s, r, in); e != nil {
			return 409, nil, e
		}
		// Recovery must distinguish a submitted card preview even while
		// the worker is still opening the archive.
		a.q.Details, e = flashDocument(in, 4096)
		if e != nil {
			return 400, nil, e
		}
	} else if id := text(in, "target_storage"); a.profile["chip_family"] == "k1" && stationflash.IsPhysicalDisk(id) &&
		(!a.k1Write || !stationflash.IsK1Disk(id) || in["mode"] != "full" || in["loader_source"] == "image") {
		return 409, nil, problem(409, "K1 指定物理盘需要内置选盘加载器和整包刷写，请重新进入下载模式并读取磁盘列表。")
	}
	a.prefix = "preview-"
	return a.launch(s, r, func(j *job) error {
		end, e := a.preview(j, in)
		return a.finish(j, end, e)
	})
}
func (a *diskAttempt) preview(j *job, intent object) (end stationtask.FlashPrepare, err error) {
	end = a.record("finish")
	sources, e := a.previewSources(j, intent)
	defer sources.close()
	defer sources.timing.finish(&err)
	if e != nil {
		return end, e
	}
	p := imagePlan{a: a, j: j, sources: sources}
	requested := text(intent, "target_storage")
	auto := requested == "auto"
	bootROM := len(child(a.profile, "bootrom_identity")) > 0
	k1Disk := !stationflash.CardMode(text(intent, "mode")) && a.k1Write && (stationflash.IsK1Disk(requested) || auto && !bootROM)
	if auto || bootROM {
		intent = maps.Clone(intent)
	}
	if auto {
		// Auto is a request to this station, not an executor disk ID.
		delete(intent, "target_storage")
	}
	if bootROM && k1Disk {
		// Use the same pinned temporary loader as disk inventory. A package's
		// own loader may only be able to address the active partition names.
		if e = a.prepareInventory(j); e != nil {
			return end, e
		}
		p.issued = true
		if e = a.publishLoader(j, stationflash.K1NOR); e != nil {
			return end, e
		}
		end = a.record("finish")
		delete(intent, "loader_source")
	} else if bootROM {
		result, e := p.plan(intent)
		if e != nil {
			return end, e
		}
		if !p.issued || result["requires_prepare"] != true || child(result, "plan")["ready"] != false || child(result, "execution_profile") == nil {
			return end, problem(409, "image did not provide a checked RAM loader")
		}
		if e = p.phase("preparing-loader"); e != nil {
			return end, e
		}
		if e = a.check(j); e != nil {
			return end, e
		}
		a.profile = child(result, "execution_profile")
		// A bundle prepares its firmware profile, which has no OS target.
		// Check the loader and board here, then inspect the selected disk
		// against the live profile after the USB handoff.
		protocol := ""
		if a.profile["chip_family"] == "k3" {
			managed := a.profile["ram_loader_protocol"] == stationflash.K3RAM
			if auto && !managed {
				return end, problem(409, "自动选盘需要 K3 临时加载器")
			}
			if managed && (auto || intent["mode"] == "full" && stationflash.IsPhysicalDisk(text(intent, "target_storage"))) {
				protocol = stationflash.K3RAM
			}
		}
		if e = a.loadRAM(j, protocol != ""); e != nil {
			return end, e
		}
		if e = a.publishLoader(j, protocol); e != nil {
			return end, e
		}
		// A changed USB generation gets a new inspection against the live
		// profile, never a patched BootROM plan.
		end = a.record("finish")
		delete(intent, "loader_source")
	}
	var selection object
	if k1Disk {
		if !p.issued {
			if e = a.issue(j); e != nil {
				return end, e
			}
			p.issued = true
		}
		inventory, err := a.k1WriteInventory(j)
		if err != nil {
			return end, err
		}
		disk, err := stationflash.K1SystemDisk(inventory, requested)
		if err != nil {
			return end, err
		}
		intent["target_storage"] = disk
		selection = object{"source": "single", "storage": disk}
	} else if auto {
		selection, e = p.selectSystemDisk(intent)
		if e != nil {
			return end, e
		}
	}
	result, e := p.plan(intent)
	if e != nil {
		return end, e
	}
	if bootROM {
		result["execution_device"] = a.device
	}
	plan := child(result, "plan")
	// The Web picker may already have resolved K3's boot preference to a
	// physical ID. Require the same proof as a station-resolved selection.
	k3Disk := a.profile["chip_family"] == "k3" && intent["mode"] == "full" && stationflash.IsPhysicalDisk(requested)
	if auto || k1Disk || k3Disk {
		match := plan["target_storage"] == intent["target_storage"] && plan["physical_storage"] == intent["target_storage"]
		if selection["source"] == "loader" {
			match = (plan["target_storage"] == nil || plan["target_storage"] == "" || plan["target_storage"] == "active") &&
				(plan["physical_storage"] == nil || plan["physical_storage"] == "" || plan["physical_storage"] == "active")
		}
		if !match {
			return end, &stationflash.Failure{Status: 409, Code: "target-changed", Message: "preview did not confirm the selected system disk"}
		}
	}
	writes, _ := plan["writes"].([]any)
	if !p.issued || len(writes) == 0 || result["requires_prepare"] == true || plan["ready"] == false {
		return end, problem(409, "selected loader did not provide a ready write preview")
	}
	if e = a.check(j); e != nil {
		return end, e
	}
	if e = p.phase("sealing-preview"); e != nil {
		return end, e
	}
	binding := a.binding()
	record, e := stationflash.PlanRecord(a.q.Actor, binding, stationflash.BindingDigest(binding, []string{j.s.config.FlashProgram}), intent, result, nil)
	if e != nil {
		return end, e
	}
	if auto {
		record["storage_selection"] = selection
	}
	end.PlanDocument = stationconfig.CompactASCII(record)
	if len(end.PlanDocument) > 1<<20 {
		return a.record("finish"), problem(413, "flash metadata too large")
	}
	end.PlanID = randomID()
	preview := stationflash.Preview(record, end.PlanID, fingerprint(end.PlanDocument))
	inspection := child(record, "inspection")
	if inspection == nil {
		inspection = object{}
	}
	end.Result, e = flashDocument(object{"ok": true, "plan": preview, "inspection": stationflash.Public(inspection), "requires_prepare": false, "pending_checks": preview["pending_checks"]}, 256<<10)
	if e != nil {
		return a.record("finish"), e
	}
	return end, nil
}

type imagePlan struct {
	a           *diskAttempt
	j           *job
	sources     imageSources
	issued      bool
	norPayloads bool
}

func (p *imagePlan) phase(phase string) error {
	return p.sources.timing.wrap(p.a.events(p.j))(object{"event": "phase", "phase": phase})
}

func (p *imagePlan) selectSystemDisk(intent object) (object, error) {
	a, j := p.a, p.j
	if a.profile["chip_family"] == "k1" {
		// K1 addresses the active medium through its own loader.
		return object{"source": "loader", "storage": "active"}, nil
	}
	if a.profile["chip_family"] != "k3" || a.profile["ram_loader_protocol"] != stationflash.K3RAM {
		return nil, problem(409, "自动选盘需要 K3 临时加载器")
	}
	if !p.issued {
		if err := a.issue(j); err != nil {
			return nil, err
		}
		p.issued = true
	}
	if err := a.check(j); err != nil {
		return nil, err
	}
	inventory, err := a.inventoryAtLoader(j)
	if err != nil {
		return nil, err
	}
	disk, source, err := stationflash.AutoSystemDisk(inventory)
	if err != nil {
		return nil, err
	}
	intent["target_storage"] = disk
	return object{"source": source, "storage": disk}, nil
}

func (p *imagePlan) plan(intent object) (object, error) {
	id := text(intent, "artifact_id")
	firmware, table := text(intent, "firmware_artifact_id"), text(intent, "firmware_table")
	if firmware == "" && table == "" {
		return p.component(intent, id, "")
	}
	if firmware == "" {
		firmware = id
	}
	first := maps.Clone(intent)
	delete(first, "target_storage")
	fw, e := p.component(first, firmware, table)
	if e != nil {
		return nil, e
	}
	scope := ""
	if table != "" {
		scope = "system"
	}
	system, e := p.component(intent, id, scope)
	if e != nil {
		return nil, e
	}
	return stationflash.Bundle(p.a.profile, p.sources.artifacts[id], fw, system)
}

func (p *imagePlan) component(intent object, id, scope string) (object, error) {
	a, j := p.a, p.j
	check := func() error { return a.check(j) }
	if e := check(); e != nil {
		return nil, e
	}
	b := a.binding()
	source, prep := p.sources.artifacts[id], p.sources.catalog[id]
	workspace := j.s.imageDir(text(source, "sha256"))
	base := j.s.flashRoot()
	dirs := []string{}
	selections := []any{}
	for _, raw := range intent["selections"].([]any) {
		entry := raw.(object)
		src := p.sources.artifacts[text(entry, "artifact_id")]
		dir := j.s.imageDir(text(src, "sha256"))
		if dir != workspace && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
		selections = append(selections, object{"storage": entry["storage"], "partition": entry["partition"], "artifact": src})
	}
	b["artifact"], b["selections"], b["workspace"] = source, selections, workspace
	b["mode"], b["verify"] = intent["mode"], intent["verify"]
	if target := text(intent, "target_storage"); target != "" {
		b["target_storage"] = target
	}
	if stationflash.CardMode(text(intent, "mode")) {
		return p.cardComponent(intent, b)
	}
	stationflash.SetCatalogue(b, prep, intent, scope)
	if p.norPayloads {
		b["profile"] = stationflash.NORSelectionProfile(a.profile)
	}
	var bundle object
	loader := text(intent, "loader_source")
	if !a.storage && len(child(a.profile, "bootrom_identity")) > 0 {
		catalogue, _ := prep["catalogue"].([]any)
		archive := len(catalogue) > 0 || slices.ContainsFunc([]string{".tar.gz", ".tgz", ".tar", ".zip", ".directory"}, func(s string) bool { return strings.HasSuffix(strings.ToLower(text(source, "name")), s) })
		if loader == "image" && !archive {
			return nil, problem(409, "此镜像不含刷机加载器，请选择内置加载器")
		}
		family := text(a.profile, "chip_family")
		if loader == "builtin" || loader == "" && (j.s.loaderAvailable(family, "flash", false) || !archive && intent["mode"] == "partitions") {
			mat, e := stationflash.LoadMaterials(j.s.config.Loaders)
			if e != nil {
				return nil, e
			}
			train := j.s.training.Find(base, a.device, mat.FSBLDigest())
			bundle, e = mat.Stage(j.ctx, base, workspace, family, "flash", a.usb2(j.s), train)
			if e != nil {
				return nil, e
			}
			b["boot_materials"] = bundle
		}
	} else if loader != "" {
		return nil, problem(409, "设备已运行刷机环境；如需更换加载器，请重新进入 BootROM 下载模式")
	}
	image, e := j.flashCall("image-plan", b, time.Hour, check, p.sources.timing.wrap(a.events(j)))
	if e != nil {
		return nil, e
	}
	for _, reader := range p.sources.readers {
		if err := reader.CheckSource(); err != nil {
			return nil, err
		}
	}
	initial := child(image, "plan")
	if initial == nil {
		return nil, problem(502, "flashing executor returned an invalid image plan")
	}
	candidates := image["payload_candidates"]
	if candidates == nil {
		candidates = []any{}
	}
	if _, ok := candidates.([]any); !ok {
		return nil, problem(502, "invalid image plan candidates")
	}
	b["plan"], b["payload_candidates"] = initial, candidates
	prepared := child(image, "execution_profile")
	if p.norPayloads {
		if image["execution_profile"] != nil && stationconfig.CompactASCII(prepared) != stationconfig.CompactASCII(b["profile"]) {
			return nil, problem(409, "NOR selection profile changed")
		}
		prepared = child(b, "profile")
	}
	if a.storage && a.profile["ram_loader_protocol"] == stationflash.K1NOR {
		// K1 keeps the trusted FSBL and FIT in the loader workspace, not in
		// the uploaded image. A returned profile may only echo that binding.
		if image["execution_profile"] != nil && stationconfig.CompactASCII(prepared) != stationconfig.CompactASCII(a.profile) {
			return nil, problem(409, "K1 NOR workspace loader changed")
		}
		prepared = nil
	} else if p.norPayloads || image["execution_profile"] != nil {
		if e = stationflash.CheckExecutionProfile(j.ctx, base, workspace, a.profile, prepared, bundle); e != nil {
			return nil, e
		}
		b["profile"] = prepared
	}
	// An older executor may have returned no preparation catalogue. Check
	// the actual profile before running check-plan without an OS disk.
	if id == text(intent, "firmware_artifact_id") || scope != "" && scope == text(intent, "firmware_table") {
		if e = stationflash.CheckFirmwareProfile(child(b, "profile")); e != nil {
			return nil, e
		}
	}
	if !p.issued {
		if e = a.issue(j); e != nil {
			return nil, e
		}
		p.issued = true
	}
	if e = p.phase("checking-layout"); e != nil {
		return nil, e
	}
	result, e := j.flashCall("check-plan", b, time.Hour, check, p.sources.timing.wrap(a.events(j)))
	if e != nil {
		return nil, e
	}
	if e = stationflash.CheckScope(intent, child(result, "plan")); e != nil {
		return nil, e
	}
	result["workspace"], result["source_workspaces"] = workspace, dirs
	delete(result, "execution_device")
	delete(result, "execution_profile")
	if prepared != nil {
		result["execution_profile"] = prepared
	}
	if e = p.phase("reading-payload-metadata"); e != nil {
		return nil, e
	}
	result["payload_metadata"], e = stationflash.PayloadMetadata(j.ctx, base, append([]string{workspace}, dirs...), result, p.sources.sealed)
	return result, e
}
