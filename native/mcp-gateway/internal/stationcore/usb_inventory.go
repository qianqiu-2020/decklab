//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"maps"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

type wiringDiscovery struct {
	mu          sync.Mutex
	at          time.Time
	devices     map[string]stationusb.Instance
	connections map[string]string
	states      map[string]string
}

func (b *board) rememberedADB() string {
	if p := b.adbRecent.Load(); p != nil {
		return *p
	}
	return b.adbPath
}

var comUSBLocation = regexp.MustCompile(`^usb-([1-9][0-9]*-[1-9][0-9]*(?:\.[1-9][0-9]*)*)(?:[:.-]|$)`)

func serialUSBPath(dev, byPath string) string {
	if runtime.GOOS == "windows" {
		if match := comUSBLocation.FindStringSubmatch(byPath); match != nil {
			return match[1]
		}
		return ""
	}
	if runtime.GOOS != "linux" || !strings.HasPrefix(dev, "/dev/") {
		return ""
	}
	p, e := filepath.EvalSymlinks(filepath.Join("/sys/class/tty", filepath.Base(dev), "device"))
	if e != nil {
		return ""
	}
	for dir := p; filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		if path := filepath.Base(dir); stationusb.ValidPath(path) {
			return path
		}
	}
	return ""
}

func (s *Station) usbWiringSnapshot(v view, d object, p usbPresence) object {
	return s.usbWiringWithSnapshot(v, d, p, nil)
}
func (s *Station) usbWiringWithSnapshot(v view, d object, p usbPresence, snap *usbSnapshot) object {
	rows := object{}
	sn := v.serial()
	if dev := text(d, "dev"); dev != "" && v.live() {
		path := serialUSBPath(dev, text(d, "by_path"))
		if snap != nil {
			path = snap.serialPath(v.a)
		}
		row := object{"state": "identified", "current": true, "device": dev, "attachment": d["by_path"], "path": path}
		if sn == "" {
			row["state"] = "unidentified"
		}
		if _, speed := snap.inspect(path); speed > 0 {
			row["speed_mbps"] = speed
		}
		rows["serial"] = row
	}
	if sn == "" || v.b == nil {
		return rows
	}
	var adb object
	if v.live() {
		a := v.a.verifiedADB.Load()
		if a != nil && a.Serial == sn && stationusb.ValidPath(a.Port) && snap.matchADB(s.config.ADB, *a) {
			adb = object{"state": "verified", "path": a.Port, "current": true}
			if id, speed := snap.inspect(a.Port); id == a.Generation && speed > 0 {
				adb["speed_mbps"] = speed
			}
		}
	}
	if adb == nil {
		switch {
		case v.b.rememberedADB() != "":
			adb = object{"state": "last_verified", "path": v.b.rememberedADB(), "current": false}
		case s.adbPort(sn) != "":
			adb = object{"state": "registered", "path": s.adbPort(sn), "current": false}
		case v.live():
			adb = object{"state": "unverified", "current": false}
		}
	}
	if adb != nil {
		rows["adb"] = adb
	}
	flash := object{"state": "unknown", "current": false}
	switch {
	case p.Ambiguous:
		flash["state"] = "ambiguous"
	case p.Mode != "" || p.Path != "":
		flash["path"], flash["mode"], flash["seen"], flash["state"] = p.Path, p.Mode, p.Seen, "last_verified"
		if p.Connected && p.Verified && (!v.live() || p.Connection == "" || v.connection() == p.Connection) {
			flash["state"], flash["current"] = "verified", true
			if p.SpeedMbps > 0 {
				flash["speed_mbps"] = p.SpeedMbps
			}
		}
	case v.live():
		flash["state"] = "unverified"
	case adb == nil:
		return rows
	}
	rows["flash"] = flash
	return rows
}

func (s *Station) applyUSB(v view, d object, p usbPresence) {
	s.applyUSBSnapshot(v, d, p, nil)
}
func (s *Station) applyUSBSnapshot(v view, d object, p usbPresence, snap *usbSnapshot) {
	d["flash_mode_current"] = ""
	delete(d, "serial_evidence")
	w := s.usbWiringWithSnapshot(v, d, p, snap)
	d["usb_wiring"] = w
	adb, flash := child(w, "adb"), child(w, "flash")
	d["flash_connected"], d["flash_mode"], d["flash_last_seen"] = p.Connected, p.Mode, p.Seen
	if flash["current"] == true {
		d["flash_mode_current"] = p.Mode
	}
	if p.Evidence != nil && v.serial() != "" {
		d["serial_evidence"] = p.Evidence
		if flash["current"] != true {
			demoteProof(d)
		}
	}
	l := d["links"].(stationuart.BoardLinks)
	ev := stationuart.LinkEvidence{AdbState: text(adb, "state"), AdbLocation: text(adb, "path"), FlashState: text(flash, "state"), FlashLocation: text(flash, "path"), FlashAvailable: s.config.Flash != nil, IdentityError: text(d, "identity_error") != ""}
	projected := stationuart.Links(ev)
	if l.Adb == nil || l.Adb.State != "connected" || adb["current"] == true {
		l.Adb = projected.Adb
	}
	l.Fastboot = projected.Fastboot
	d["links"] = l
}

func demoteProof(d object) {
	if p := child(d, "serial_evidence"); p["verified"] == true {
		prior := object{"serial": p["serial"], "verified": false, "source": "board-binding", "attachment_proof": "none"}
		if source := text(p, "source"); source != "" && source != "none" && source != "board-binding" {
			prior["previous_source"] = source
		}
		d["serial_evidence"] = prior
	}
}

func (s *Station) discoverADB(ctx context.Context, rows []view, devices map[string]stationusb.Instance) map[string]string {
	return s.discoverADBWith(ctx, rows, devices, nil)
}
func (s *Station) discoverADBWith(ctx context.Context, rows []view, devices map[string]stationusb.Instance, batch *usageBatch) map[string]string {
	if len(devices) == 0 || !s.config.ADB.Ready() || s.degrading() {
		return nil
	}
	current, initial := map[string]string{}, map[string]*stationadb.Device{}
	for _, v := range rows {
		if v.live() && v.b != nil {
			current[v.serial()] = v.connection()
			initial[v.serial()] = v.a.verifiedADB.Load()
		}
	}
	if len(current) == 0 {
		return nil
	}
	c := &s.discovery
	c.mu.Lock()
	defer c.mu.Unlock()
	if batch == nil && time.Since(c.at) < 2*time.Second && maps.Equal(devices, c.devices) && maps.Equal(current, c.connections) {
		return c.states
	}
	states, found := batch.client(s.config.ADB).Topology(ctx, devices)
	if ctx.Err() != nil {
		return states
	}
	seen := map[string][]stationadb.Device{}
	for _, d := range found {
		seen[d.Serial] = append(seen[d.Serial], d)
	}
	for _, v := range rows {
		sn := v.serial()
		if !v.live() || sn == "" || v.connection() != current[sn] || !s.current(v) {
			continue
		}
		matches, previous := seen[sn], initial[sn]
		if len(matches) != 1 {
			if previous != nil {
				if _, observed := found[previous.Port]; observed || len(matches) > 1 {
					v.a.verifiedADB.CompareAndSwap(previous, nil)
				}
			}
			continue
		}
		d := matches[0]
		check, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "lookup", Serial: &sn})
		if e != nil || check.Record == nil || check.Record.Board == nil || check.Record.DetectedAt != nil || !s.current(v) || !s.config.ADB.Verify(d) {
			continue
		}
		if !v.a.verifiedADB.CompareAndSwap(previous, &d) {
			continue
		}
		batch.accept(v, d)
		if v.b.rememberedADB() == d.Port {
			continue
		}
		// A binding may hold the station mutex while it waits for the journal.
		// Never block behind that binding from inside its transaction.
		valid := func() bool {
			if !s.mu.TryRLock() {
				return false
			}
			defer s.mu.RUnlock()
			// On macOS Verify takes a fresh IORegistry snapshot. It was
			// already taken before publishing this exact pointer. Never launch
			// a process while holding the journal and station locks. Only a
			// historical search hint is recorded here.
			return v.live() && s.ports[v.a.port.Key] == v.a && v.a.board == v.b && v.a.verifiedADB.Load() == &d && (runtime.GOOS == "darwin" || s.config.ADB.Verify(d))
		}
		if _, e := s.registry.Bind(ctx, stationtask.IdentityRequest{Action: "record-adb-path", Serial: sn, Path: d.Port}, valid); e == nil {
			v.b.adbRecent.Store(&d.Port)
		}
	}
	c.states, c.devices, c.connections, c.at = states, devices, current, time.Now()
	return states
}
