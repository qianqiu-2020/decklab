//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationlink"
	"decklab/mcp-gateway/internal/stationtask"
)

// Probing is scoped to the caller and bounded both per station and per
// refresh. A regular /devices poll only consumes the last observations.
func (s *Station) refreshLinks(r request, source string) {
	lm := s.links
	ctx, cancel := context.WithTimeout(r.ctx, 65*time.Second)
	defer cancel()
	var wait sync.WaitGroup
	for _, id := range lm.ids() {
		if field := text(r.data, "channel"); field != "" && id != field {
			continue
		}
		spec, _ := lm.channel(id)
		last := lm.last(spec)
		if source == "devices" && (spec.Display != "device" || spec.Binding == "manual" && !spec.PortMode && spec.Serial == "") {
			continue
		}
		if source != "list" && time.Since(last.at) < 5*time.Second {
			continue
		}
		if !r.managesLinks() && !spec.AllowAgent {
			continue
		}
		if spec.Binding != "auto" && !r.permitsLink(spec, lm.reference(spec, last)) {
			continue
		}
		wait.Go(func() { lm.observe(ctx, spec) })
	}
	wait.Wait()
}

func (s *Station) listLinks(r request) (object, error) {
	lm := s.links
	s.refreshLinks(r, "list")
	leases, e := s.registry.LinkLeases(r.ctx)
	if e != nil {
		return nil, e
	}
	list := []object{}
	hints := linkHints{}
	known := map[string]bool{}
	visible := map[string]bool{}
	for _, id := range lm.ids() {
		spec, _ := lm.channel(id)
		if r.permitsLink(spec, lm.reference(spec, lm.last(spec))) {
			visible[id] = true
		}
	}
	for _, id := range lm.ids() {
		if !visible[id] || (text(r.data, "channel") != "" && id != text(r.data, "channel")) {
			continue
		}
		spec, _ := lm.channel(id)
		row := s.describeLink(r, spec, leases, true, hints)
		if row == nil {
			continue
		}
		// A conflict can point at a channel outside the caller's scope.
		if !r.managesLinks() {
			names := []string{}
			for _, name := range spec.Conflicts {
				if _, ext := lm.specs[name]; !ext || visible[name] {
					names = append(names, name)
				}
			}
			row["conflicts"] = names
		}
		list = append(list, row)
		known[spec.Resource] = true
	}
	if r.managesLinks() && text(r.data, "serial") == "" && text(r.data, "channel") == "" && text(r.data, "connection_id") == "" {
		// A driver may have been removed between an interrupted session and
		// restart. An operator still needs a way to identify and clear that hold.
		orphaned := map[string]object{}
		for _, l := range leases {
			if l.State != "recovery" || known[l.Resource] {
				continue
			}
			row := orphaned[l.Resource]
			if row == nil {
				// Keep a removed resource distinct even if the administrator has
				// since reused this channel's name for a different probe.
				rev := stationconfig.Digest([]string{"recovery", l.Resource})
				row = object{"id": "recovery/" + rev[:24], "label": l.Channel + " · " + l.Resource, "type": "unavailable", "protocol": "—", "display": "station", "binding": "standalone",
					"mode": l.Mode, "board_policy": l.BoardPolicy, "conflicts": l.Conflicts, "state": "recovery", "actions": []object{}, "sessions": []object{}, "revision": rev}
				orphaned[l.Resource] = row
				list = append(list, row)
			}
			row["sessions"] = append(row["sessions"].([]object), object{"session_id": l.ID, "state": l.State, "actor": l.Actor, "expires": l.Expires, "own": false})
		}
	}
	s.checkLinkHints(r.ctx, hints)
	result := object{"channels": list, "can_manage": r.managesLinks()}
	if lm.disabled && r.managesLinks() {
		if len(list) == 0 {
			return nil, problem(503, "扩展通路配置无效，请检查清单权限和驱动程序")
		}
		result["warning"] = "扩展通路配置无效，请检查清单权限和驱动程序"
	}
	return result, nil
}

type linkHints map[string]linkHint

type linkHint struct {
	lease stationtask.LinkLease
	row   object
}

// No input lock is held while querying the registry. The display snapshot
// conveys no permission and cannot be used as proof when opening a link.
func (s *Station) checkLinkHints(ctx context.Context, hints linkHints) {
	candidates := make([]stationtask.LinkLease, 0, len(hints))
	for _, hint := range hints {
		release, err := s.guardLinkAcquisition(ctx, hint.lease)
		if err != nil {
			hint.row["state"] = linkAdmissionState(err)
			continue
		}
		release()
		candidates = append(candidates, hint.lease)
	}
	if len(candidates) == 0 {
		return
	}
	blocked, err := s.registry.LinkAvailability(ctx, candidates)
	for _, l := range candidates {
		if err != nil {
			hints[l.Channel].row["state"] = "configured"
		} else if reason := blocked[l.Channel]; reason != nil {
			hints[l.Channel].row["state"] = linkAdmissionState(reason)
		}
	}
}

func linkAdmissionState(err error) string {
	var q *stationtask.QueueFailure
	if errors.As(err, &q) && q.Status == 423 {
		return "busy"
	}
	return "changed"
}

func (s *Station) describeLink(r request, spec stationlink.Spec, leases []stationtask.LinkLease, active bool, hints linkHints) object {
	lm := s.links
	o := lm.last(spec)
	l, v, err := s.linkLease(r, spec, o)
	if !r.permitsLink(spec, l.Serial) {
		return nil
	}
	if sn := text(r.data, "serial"); sn != "" && sn != l.Serial {
		return nil
	}
	if conn := text(r.data, "connection_id"); conn != "" && conn != l.ConnectionID {
		return nil
	}
	state := o.state()
	if err != nil {
		if l.Serial == "" {
			state = "unbound"
		} else {
			state = "changed"
		}
	}
	row := object{"id": spec.ID, "label": spec.Label, "type": spec.Type, "protocol": spec.Protocol,
		"mode": spec.Mode, "board_policy": spec.BoardPolicy, "conflicts": append([]string{}, spec.Conflicts...),
		"binding": spec.Binding, "display": spec.Display}
	if spec.PortMode {
		row["management_mode"] = "port"
	} else if l.Serial != "" {
		row["management_mode"] = "board"
		row["serial"] = l.Serial
	}
	if v.key() != "" {
		row["device"] = v.key()
	}
	if l.ConnectionID != "" {
		row["connection_id"] = l.ConnectionID
	}
	if o.instance != "" && o.err == nil {
		row["usb_path"] = o.identity.USBPath
	}
	if active {
		row["actions"], row["revision"] = spec.Actions, spec.Revision
		if r.managesLinks() {
			row["allow_agent"] = spec.AllowAgent
		}
		if l.Generation != "" {
			row["generation"] = l.Generation
		}
	}
	sessions := []object{}
	for _, held := range leases {
		if held.Resource != spec.Resource {
			if state == "available" && (slices.Contains(held.Conflicts, spec.ID) || slices.Contains(spec.Conflicts, held.Channel)) {
				state = "busy"
			}
			continue
		}
		if held.State == "recovery" {
			state = "recovery"
		} else if state != "recovery" {
			if held.Serial != l.Serial || held.ConnectionID != l.ConnectionID || l.Generation != "" && held.Generation != l.Generation {
				state = "changed"
			} else if spec.Mode == "exclusive" {
				state = "busy"
			}
		}
		if !r.managesLinks() && (held.Serial != l.Serial || !r.permitsLink(spec, held.Serial)) {
			continue
		}
		lm.mu.Lock()
		a := lm.sessions[held.ID]
		lm.mu.Unlock()
		own := a != nil && a.caller == r.linkCaller() && held.Channel == spec.ID
		item := object{"actor": held.Actor, "expires": held.Expires, "state": held.State, "own": own}
		if !own && !r.managesLinks() {
			item["actor"] = "other"
		}
		if active && (own || r.managesLinks()) {
			item["session_id"] = held.ID
		}
		sessions = append(sessions, item)
	}
	row["sessions"], row["state"] = sessions, state
	if state == "available" {
		hints[spec.ID] = linkHint{lease: l, row: row}
	}
	return row
}

func (s *Station) addDeviceLinks(r request, reply object) {
	if r.managesLinks() {
		reply["extension_channels_enabled"] = true
		s.refreshDeviceLinks()
	}
	held, e := s.registry.LinkLeases(r.ctx)
	if e != nil {
		return
	}
	rows, _ := reply["devices"].([]object)
	// A hidden channel still affects availability. Never reveal the name of
	// the probe, the session id or an internal managed-port key this way.
	if len(held) != 0 {
		refs := map[string]string{}
		views, _ := s.views()
		for _, v := range views {
			if v.live() && v.byPort() {
				refs[v.connection()] = v.controlKey()
			}
		}
		for _, d := range rows {
			ref := text(d, "serial")
			if d["management_mode"] == "port" {
				ref = refs[text(d, "connection_id")]
			}
			if ref == "" {
				continue
			}
			var blocks []string
			for _, path := range []string{"board", "serial", "adb", "ssh", "desktop", "flash", "control"} {
				for _, l := range held {
					if l.Serial == ref && (path == "board" && l.BoardPolicy == "respect" || path != "board" && l.Blocks(path)) {
						blocks = append(blocks, path)
						break
					}
				}
			}
			if len(blocks) > 0 {
				d["extension_blocks"] = blocks
			}
		}
	}
	if !r.managesLinks() {
		return
	}
	hints := linkHints{}
	for _, id := range s.links.ids() {
		spec, _ := s.links.channel(id)
		if spec.Display != "device" {
			continue
		}
		row := s.describeLink(r, spec, held, false, hints)
		if row == nil || text(row, "device") == "" {
			continue
		}
		for _, d := range rows {
			if d["key"] != row["device"] || d["management_mode"] != row["management_mode"] ||
				text(d, "serial") != text(row, "serial") || d["alive"] == true && text(d, "connection_id") != text(row, "connection_id") {
				continue
			}
			channels, _ := d["extension_channels"].([]object)
			d["extension_channels"] = append(channels, row)
			if path := text(row, "usb_path"); path != "" && row["state"] != "changed" {
				if wires, _ := d["usb_wiring"].(object); wires != nil {
					wires["channel:"+id] = object{"path": path, "state": "observed", "current": false, "label": spec.Label, "protocol": spec.Protocol}
				}
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.ctx, 250*time.Millisecond)
	defer cancel()
	s.checkLinkHints(ctx, hints)
}

// The first device view discovers attached probes without delaying built-in
// channels. Subsequent page refreshes share the observations. Open and every
// operation verify the live device separately.
func (s *Station) refreshDeviceLinks() {
	lm := s.links
	lm.mu.Lock()
	if lm.stopping || lm.scanning || time.Since(lm.scanned) < 30*time.Second {
		lm.mu.Unlock()
		return
	}
	lm.scanning = true
	lm.requests.Go(func() {
		defer func() {
			lm.mu.Lock()
			lm.scanning, lm.scanned = false, time.Now()
			lm.mu.Unlock()
		}()
		s.refreshLinks(request{ctx: s.ctx, owner: true, actor: "web"}, "devices")
	})
	lm.mu.Unlock()
}

// This is display metadata, not permission to actuate the USB endpoint.
// Attach to a live bus node only if the observed enumeration still matches.
func (s *Station) addTopologyLinks(ctx context.Context, data object) {
	if data["available"] != true || !s.links.begin() {
		return
	}
	defer s.links.requests.Done()
	// Never stall the topology of built-in devices behind an unhealthy plugin.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s.refreshLinks(request{ctx: ctx, owner: true, actor: "web"}, "usb-topology")
	nodes := map[string]object{}
	var visit func(object)
	visit = func(node object) {
		if path := text(node, "path"); path != "" {
			nodes[path] = node
		}
		children, _ := node["children"].([]object)
		for _, child := range children {
			visit(child)
		}
	}
	buses, _ := data["buses"].([]object)
	for _, bus := range buses {
		visit(bus)
	}
	for _, id := range s.links.ids() {
		spec, _ := s.links.channel(id)
		o := s.links.last(spec)
		n := nodes[o.identity.USBPath]
		if n == nil || o.err != nil || o.instance == "" || n["instance"] != o.instance || time.Since(o.at) > 10*time.Second {
			continue
		}
		binding := object{"kind": "channel", "channel": id, "label": spec.Label, "protocol": spec.Protocol, "state": "identified", "key": ""}
		if ref := s.links.reference(spec, o); ref != "" && spec.Display == "device" {
			if v, e := s.linkDevice(ref); e == nil {
				binding["key"], binding["serial"], binding["device"] = v.key(), v.serial(), v.key()
				if v.byPort() {
					binding["management_mode"] = "port"
					binding["connection_id"] = v.connection()
				}
			}
		}
		prev, _ := n["bindings"].([]object)
		n["bindings"] = append(prev, binding)
	}
}
