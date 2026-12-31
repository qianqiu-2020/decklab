//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

type view struct {
	a *attachment
	b *board
}

func (v view) key() string {
	if v.b != nil {
		return v.b.name()
	}
	if v.a != nil {
		return v.a.consoleKey()
	}
	return ""
}
func (v view) byPort() bool { return v.a != nil && v.a.portID != "" }
func (v view) portTarget() *stationtask.PortTarget {
	if !v.byPort() {
		return nil
	}
	return &stationtask.PortTarget{Path: v.a.port.Key, ID: v.a.portID}
}

// Wires can belong to a fixed laboratory position. Never use this key as
// evidence of board identity, a credential lookup or a grant.
func portControlKey(id string) string { return stationtask.PortControlPrefix + id }
func (v view) controlKey() string {
	if v.byPort() {
		return portControlKey(v.a.portID)
	}
	return v.serial()
}
func (v view) serial() string {
	if v.b != nil {
		return v.b.record.Serial
	}
	return ""
}
func (v view) connection() string {
	if v.a != nil {
		return v.a.id
	}
	if v.b != nil {
		for {
			if id := v.b.offline.Load(); id != nil {
				return *id
			}
			next := randomID()
			if v.b.offline.CompareAndSwap(nil, &next) {
				return next
			}
		}
	}
	return ""
}
func (v view) live() bool { return v.a != nil && !v.a.stopping.Load() }
func (s *Station) views() ([]view, map[string]priorConnection) {
	return s.directoryViews(false)
}
func (s *Station) directoryViews(includeFailed bool) ([]view, map[string]priorConnection) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows := make([]view, 0, len(s.ports)+len(s.boards))
	seen := map[string]bool{}
	for _, a := range s.ports {
		rows = append(rows, view{a, a.board})
		if a.board != nil {
			seen[a.serial()] = true
		}
	}
	for id, b := range s.boards {
		if !seen[id] {
			rows = append(rows, view{b: b})
		}
	}
	if includeFailed {
		for _, a := range s.failed {
			rows = append(rows, view{a: a})
		}
	}
	return rows, maps.Clone(s.prior.byPath)
}
func (s *Station) selectView(key, serial, connection string) (view, error) {
	if key == "" && serial == "" && connection == "" {
		return view{}, problem(400, "missing device")
	}
	rows, _ := s.views()
	var selected view
	for _, v := range rows {
		if key != "" && key != v.key() || serial != "" && serial != v.serial() || connection != "" && connection != v.connection() {
			continue
		}
		if selected.a != nil || selected.b != nil {
			return view{}, problem(409, "ambiguous device")
		}
		selected = v
	}
	if selected.b == nil && selected.a == nil {
		return view{}, problem(404, "device connection changed")
	}
	return selected, nil
}
func (s *Station) current(v view) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v.a == nil {
		for _, a := range s.ports {
			if a.board == v.b {
				return false
			}
		}
		return v.b != nil && s.boards[v.serial()] == v.b
	}
	return v.live() && s.ports[v.a.port.Key] == v.a && v.a.board == v.b
}

func (s *Station) candidate(v view, rows []view, history map[string]priorConnection) object {
	a := v.a
	if !v.live() || v.b != nil || a.port.Key == "" || time.Now().Before(a.armedUntil) ||
		a.controllerReady() || a.inspecting.Load() || a.operation.Load() != nil || !s.current(v) {
		return nil
	}
	// A candidate is a display hint only. Skip it during input, probing
	// and task admission without ever waiting for a writer or the registry.
	if !a.write.TryLock() {
		return nil
	}
	a.write.Unlock()
	if !s.jobs.mu.TryLock() {
		return nil
	}
	for _, j := range s.jobs.active {
		if j.kind == "identify" && j.admission.ConnectionID == a.id {
			s.jobs.mu.Unlock()
			return nil
		}
	}
	s.jobs.mu.Unlock()
	var candidates []object
	for _, r := range rows {
		if r.a != nil || r.b == nil {
			continue
		}
		board := r.b.record
		source, seen := "", 0.0
		if previous, ok := history[v.a.port.Key]; ok && previous.Serial == board.Serial {
			source, seen = "handoff", s.prior.created
		}
		if board.LastPath == v.a.port.Key && (source == "" || board.LastSeen > seen) {
			source, seen = "last-path", board.LastSeen
		}
		if source != "" {
			hint := object{"serial": board.Serial, "label": r.b.name(), "hostname": text(r.b.info, "hostname"), "source": source, "observed_at": seen}
			if board.Serial == a.brief.previousSerial && board.LastPath == a.port.Key && text(r.b.info, "identity_status") == "confirmed" &&
				a.lastIdentity.Load() == nil && a.conflict.Load() == nil && !s.degrading() {
				hint["reconnect_ms"] = a.brief.elapsedMS
			}
			candidates = append(candidates, hint)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	slices.SortFunc(candidates, func(i, j object) int {
		// A known immediate predecessor takes priority over older path history.
		if (i["reconnect_ms"] != nil) != (j["reconnect_ms"] != nil) {
			if i["reconnect_ms"] != nil {
				return -1
			}
			return 1
		}
		x, y := i["observed_at"].(float64), j["observed_at"].(float64)
		if x > y {
			return -1
		}
		if y > x {
			return 1
		}
		return strings.Compare(text(i, "serial"), text(j, "serial"))
	})
	candidates[0]["ambiguous"], candidates[0]["others"] = len(candidates) > 1, candidates[1:]
	if a.reconnected {
		candidates[0]["reconnected"] = true
	}
	return candidates[0]
}

var transientCOM = regexp.MustCompile(`(?i)^COM[1-9][0-9]{0,7}$`)

func (s *Station) degrading() bool {
	return s.ctx.Err() != nil || s.degraded.Load() || s.registry.Degraded()
}

// A quiet terminal or desktop can outlive its opening task and hold no
// input lease. Only the owner can request activity. Exclude commands,
// target addresses, file names, frames and session handles.
func (s *Station) describeSessionActivity(ctx context.Context, rows []object) {
	views, _ := s.views()
	active := make(map[string]bool)
	byConnection := make(map[string]view)
	counts := make(map[string]map[string]int)
	for _, v := range views {
		if v.a == nil || v.b == nil {
			continue
		}
		byConnection[v.connection()] = v
		used := make(map[string]int)
		counts[v.connection()] = used
		set := &v.a.shells
		set.mu.Lock()
		for _, h := range set.active {
			if h.kind == "ssh" || h.kind == "adb" {
				used[h.kind]++
			}
		}
		inUse := set.pending > 0 || len(set.active) > 0
		set.mu.Unlock()
		if inUse || v.a.transfer.Load() != nil {
			active[v.serial()] = true
		}
	}
	// A missing task_busy means the collector could not verify this board.
	// Keep the existing operation and session indicators independent.
	tasks, err := s.registry.BoardTaskActivity(ctx)
	transfers := s.jobs.transferActivity()
	for _, row := range rows {
		if sn := text(row, "serial"); sn != "" {
			desktop := s.desktops.get(sn)
			row["session_active"] = active[sn] || desktop != nil
			// The effective input owner can mask a separate serial keyboard.
			// Report the two independently, only for this attachment. Counts
			// do not expose another terminal's command, title, IP or handle.
			conn := text(row, "connection_id")
			if v, ok := byConnection[conn]; ok && v.serial() == sn && s.current(v) && !s.degrading() && row["registry_degraded"] != true {
				keyboard := v.a.input.owner()
				if desktop != nil && desktop.connection == conn {
					counts[conn]["desktop"] = 1
					row["desktop_activity"] = desktop.activity()
				}
				if transfer := v.a.transfer.Load(); transfer != nil {
					counts[conn]["transfer"] = 1
					row["transfer_activity"] = object{"channel": "serial", "actor": transfer.actor, "client_id": transfer.client}
				} else if summary := transfers[conn]; summary != nil {
					row["transfer_activity"] = summary
				}
				row["session_counts"] = counts[conn]
				row["serial_input_owner"] = keyboard
			}
			if activity, known := tasks[sn]; err == nil && known && !s.degrading() && row["registry_degraded"] != true {
				row["task_busy"] = activity.Busy
				if activity.Busy {
					row["task_activity"] = object{"exclusive": activity.Exclusive, "recovery": activity.Recovery, "paths": activity.Paths}
				}
			}
		}
	}
}

func (s *Station) inventory(ctx context.Context, owner, restricted bool) object {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	rows, history := s.directoryViews(!restricted)
	aliases := s.portAliases()
	devices := make([]object, 0, len(rows))
	degraded := s.degrading()
	var presence map[string]usbPresence
	var usb *usbSnapshot
	var owners map[string]stationtask.LeaseReply
	var logins map[string]stationtask.DisplayLogin
	// Check all input owners before optional link metadata can consume the
	// directory deadline. Missing lease evidence must still fail closed.
	if !degraded && len(rows) > 0 {
		read, stop := context.WithTimeout(ctx, 500*time.Millisecond)
		var err error
		owners, err = s.registry.DisplayLeases(read, "")
		stop()
		degraded = err != nil
	}
	if !degraded && !restricted {
		// A missing serial driver may leave the entire directory empty.
		usb = s.directoryUSB(ctx)
	}
	if !degraded && !restricted && len(rows) > 0 {
		// Login suggestions do not grant access. Withhold them on a read
		// failure without revoking an unrelated live serial console.
		logins, _ = s.registry.DisplayLogins(ctx)
		presence = s.flashPresence(ctx, usb)
	}
	for _, v := range rows {
		var inputOwner any
		var channels map[string][]*stationtask.LeaseOwner
		if !degraded && v.b != nil {
			status := owners[v.serial()]
			inputOwner = visibleOwner(status, v, true)
			channels = status.ChannelOwners
		}
		ssh := object{}
		if logins != nil && !v.byPort() && (v.live() || owner && v.b != nil) {
			ssh = s.sshMetadataFrom(v, logins[v.serial()])
			if owner && v.b != nil && v.live() && !s.config.simulated {
				ssh["key_management"] = true
			}
		}
		r := s.snapshotWithSSH(v, owner, restricted, ssh)
		if v.b != nil {
			r["input_owner"] = inputOwner
			if len(channels) > 0 {
				r["channel_owners"] = channels
			}
		}
		if !restricted && !v.byPort() {
			s.applyUSBSnapshot(v, r, presence[v.serial()], usb)
			if owner && !degraded {
				s.describeRuntime(v, r, presence[v.serial()])
			}
		}
		if (v.b != nil || v.byPort()) && !restricted {
			actor := "agent"
			if owner {
				actor = "web"
			}
			if routes := s.boardControls(v.controlKey(), actor); len(routes) > 0 {
				links := r["links"].(stationuart.BoardLinks)
				ev := stationuart.LinkEvidence{ControlRoutes: map[string][]string{}}
				for _, route := range routes {
					ev.ControlActions = append(ev.ControlActions, route.action)
					ev.ControlProviders = append(ev.ControlProviders, route.provider)
					ev.ControlRoutes[route.action] = route.providers()
				}
				links.Control = stationuart.Links(ev).Control
				r["links"] = links
			}
			s.managementLinks(v, r)
		}
		if !degraded && v.live() {
			v.a.addWiringHint(r)
		}
		if owner && !restricted && v.a != nil && v.b == nil && !v.byPort() && v.live() {
			if hint := s.candidate(v, rows, history); hint != nil {
				r["port_candidate"] = hint
			}
		}
		path := text(r, "by_path")
		if path == "" {
			path = text(r, "last_path")
		}
		r["port_alias"], r["port_addressable"] = aliases[path], path != "" && (v.byPort() || !transientCOM.MatchString(path))
		if v.byPort() && aliases[path] != "" {
			r["label"] = aliases[path]
		}
		devices = append(devices, r)
	}
	degraded = degraded || s.degrading()
	if degraded {
		for _, d := range devices {
			demoteProof(d)
			delete(child(d, "serial_health"), "wiring_hint")
			delete(child(d, "serial_health"), "wiring_off")
			delete(d, "runtime_observation")
			d["registry_degraded"], d["input_owner"], d["operation"] = true, nil, nil
			delete(d, "channel_owners")
			l := d["links"].(stationuart.BoardLinks)
			l.Serial.Capabilities = []string{}
			for _, p := range []*stationuart.Link{l.Adb, l.Ssh, l.Fastboot, l.Control} {
				if p != nil {
					p.Capabilities = []string{}
				}
			}
			d["links"] = l
		}
	}
	slices.SortFunc(devices, func(i, j object) int { return strings.Compare(text(i, "key"), text(j, "key")) })
	warnings := []object{}
	if usb != nil && !restricted {
		warnings = append(warnings, usb.warnings...)
	} else if list := s.serialWarnings.Load(); !restricted && list != nil {
		warnings = *list
	}
	return object{"devices": devices, "registry_degraded": degraded, "by_path": s.config.Directory, "storage": s.storage(), "usb_serial_warnings": warnings, "server_time": epoch()}
}
func (s *Station) snapshot(v view, restricted bool) object {
	return s.snapshotWithSSH(v, false, restricted, object{})
}

// A port can go offline while the directory waits for login metadata.
// Project availability and metadata visibility from the same observation.
func (s *Station) snapshotWithSSH(v view, owner, restricted bool, ssh object) object {
	live := v.live()
	if restricted || !live && !owner {
		ssh = object{}
	}
	a, b := v.a, v.b
	state, serial, key, conn := "offline", v.serial(), v.key(), v.connection()
	info := object{}
	label, path, dev, lastPath, lastDev, attachmentLabel := "", "", "", "", "", ""
	var seen float64
	if b != nil {
		record := b.lastRecord()
		label, lastPath, lastDev, seen, info = key, record.LastPath, record.LastDev, record.LastSeen, v.sshInfo()
		if s.serialHidden(lastPath) || s.serialHidden(lastDev) {
			lastPath, lastDev = "", ""
		}
	}
	settings := s.config.Default
	recent := []snippet{}
	var count int64
	var rx, health, started float64
	lastLine, log, logError := "", "", ""
	var input any
	if a != nil {
		if live {
			state = "online"
			path, dev = a.port.Key, a.port.Device
		}
		settings = a.settings
		rx, health, started = float64(a.lastRX.Load())/1e9, float64(a.health.Load())/1e9, a.started
		count = a.bytes.Load()
		status := a.log.snapshot()
		recent, log, logError = status.Recent, status.File, status.Error
		if len(recent) > 0 {
			lastLine = clipped(recent[len(recent)-1].Text, 160)
		}
		if b == nil {
			state, lastPath, lastDev, seen, attachmentLabel = "pending", a.port.Key, a.port.Device, rx, a.attachmentName()
			label = attachmentLabel
			if label == "" {
				label = key
			}
		}
		if metadata := a.metadata.Load(); b == nil && metadata != nil {
			info = *metadata
		}
		input = a.input.owner()
	}
	location := path
	if location == "" {
		location = lastPath
	}
	evidence := stationuart.LinkEvidence{SerialOnly: restricted, UartAlive: live, UartKnown: location != "", UartLocation: location}
	if !restricted && v.b != nil {
		evidence.SshAddress = sshAddress(info) != ""
		evidence.SshService = info["sshd"] == "active" || info["sshd"] == "running"
		evidence.SshSaved = ssh["saved"] == true
		if port := s.adbPort(v.serial()); port != "" {
			evidence.AdbState, evidence.AdbLocation = "registered", port
		} else if v.b.rememberedADB() != "" {
			evidence.AdbState, evidence.AdbLocation = "last_verified", v.b.rememberedADB()
		}
		if live {
			for _, h := range a.shells.all() {
				if h.v.serial() != v.serial() || !h.alive() {
					continue
				}
				if h.kind == "ssh" {
					evidence.SshActive = true
				}
				if h.kind == "adb" {
					evidence.AdbState, evidence.AdbLocation = "verified", h.address
				}
			}
		}
	}
	links := stationuart.Links(evidence)
	p := s.localProfile(serial, location)
	if a != nil && a.profile.Load() != nil {
		p = *a.profile.Load()
	}
	op := a.status()
	var controller any = ""
	if b == nil && a.controllerReady() {
		state, label = "online", s.controllerLabel(a)
		controller = object{"provider": espProvider, "slots": []int{0, 1, 2, 3}, "power_slots": []int{0}, "controller_identity": a.controller.identity}
	}
	reported, note := text(info, "reported_serial"), ""
	if a != nil {
		if f := a.lastIdentity.Load(); f != nil {
			reported, note = f.serial, f.reason
		}
	}
	failCount := 0
	probes := int64(0)
	rescueNote := ""
	if a != nil {
		probes, failCount = a.probes.Load(), a.failCount
		if failCount > 0 {
			path, dev = a.port.Key, a.port.Device
		}
		if p := a.rescueNote.Load(); p != nil {
			rescueNote = *p
		}
	}
	mode := "board"
	if v.byPort() {
		mode, p.probe = "port", "manual"
		label = attachmentLabel
		if label == "" {
			label = a.port.Device
		}
		if live {
			state = "online"
		}
	}
	row := object{
		"management_mode": mode,
		"operation":       op, "input_owner": input, "profile": p.name, "probe_mode": p.probe, "ssh_settings": ssh, "serial_settings": settings, "settings_pending": a != nil && p.line != settings,
		"key": key, "serial": serial, "connection_id": conn, "dev": dev, "by_path": path, "last_dev": lastDev, "last_path": lastPath, "last_seen": seen,
		"state": state, "controller": controller, "label": label, "attachment_label": attachmentLabel, "hostname": text(info, "hostname"), "alive": live,
		"bytes": count, "last_rx": rx, "last_health_check": health, "capture_started": started, "serial_health": a.serialHealth(), "capture_events": v.captureEvents(),
		"capture_paused": a.capturePaused(), "last_line": lastLine, "recent_output": recent, "system_usage": s.usageSnapshot(v, restricted), "log": log, "log_error": logError,
		"probes": probes, "fail_count": failCount, "rescue_note": rescueNote, "busy": op != nil, "identity_error": note, "reported_serial": reported, "needs_provisioning": !v.byPort() && !a.controllerReady() && (serial == "" || info["needs_provisioning"] == true), "info": info,
		"links": links, "usb_wiring": object{}, "flash_mode_current": "", "flash_target": nil,
	}
	if live && !restricted {
		row["archive_keys"] = a.archiveKeys()
	}
	if live || failCount > 0 {
		a.addSerialConflict(row, owner && !restricted)
	}
	return row
}

func (a *attachment) addSerialConflict(row object, owner bool) {
	if c := a.conflict.Load(); c != nil {
		warning := object{"kind": c.Kind}
		if owner && c.PID > 0 {
			warning["pid"] = c.PID
			warning["process"] = c.Process
		}
		row["serial_conflict"] = warning
	}
}
