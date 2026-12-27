//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

func TestBriefReconnectEndpointIdentity(t *testing.T) {
	now := time.Now()
	original := stationuart.Port{Key: "usb-2-1", Device: "COM7", Identity: [3]uint64{1, 2, 3}}
	b := &board{record: stationtask.BoardRecord{Serial: "BOARD-1", LastPath: original.Key}}
	d := detachedPort{identity: original.Identity, lost: now, until: now.Add(2 * time.Minute), confirmed: b}
	renumbered := original
	renumbered.Device = "COM9"
	changed := original
	changed.Identity[1]++
	wrong := original
	wrong.Key = "usb-2-2"
	unknown := original
	unknown.Identity = [3]uint64{}
	exact := now.Add(2 * time.Second)
	for _, tc := range []struct {
		platform string
		port     stationuart.Port
		want     bool
	}{
		{"windows", original, true}, {"windows", renumbered, true}, {"windows", changed, false}, {"windows", wrong, false},
		{"linux", original, false}, {"linux", changed, true},
		{"darwin", original, true}, {"darwin", changed, true}, {"darwin", wrong, false}, {"darwin", unknown, false},
	} {
		if d.canResume(tc.port, now, tc.platform) || d.canResume(tc.port, exact, tc.platform) != tc.want ||
			d.canResume(tc.port, exact.Add(time.Nanosecond), tc.platform) {
			t.Errorf("wrong endpoint or duration check: %+v", tc)
		}
	}
	hint := d
	hint.confirmed = nil
	if hint.canResume(original, exact, "darwin") {
		t.Fatal("a display hint must not restore a board")
	}
	unstable := original
	unstable.Key = "COM7"
	b.record.LastPath = unstable.Key
	if d.canResume(unstable, exact, "windows") {
		t.Fatal("COM number alone cannot establish a USB location")
	}
	watch := reconnectWatch{original.Key: {port: original}}
	if watch.changed([]stationuart.Port{original}, "windows") || !watch.changed(nil, "windows") ||
		watch.changed(nil, "windows") || !watch.changed([]stationuart.Port{original}, "windows") || len(watch) != 0 {
		t.Fatal("same COM return must wake discovery once per observed edge")
	}
	watch[original.Key] = watchedReader{port: original}
	if !watch.changed([]stationuart.Port{renumbered}, "windows") || len(watch) != 0 {
		t.Fatal("a new COM number should wake discovery")
	}
}

func TestMacReaderWatch(t *testing.T) {
	p := stationuart.Port{Key: "slot", Device: "/dev/cu.usbserial-example", Identity: [3]uint64{1, 2, 3}}
	a := &attachment{port: p, started: epoch(), readFailedAt: time.Now()}
	w := reconnectWatch{p.Key: a.watchAfterFailure("darwin")}
	// An immediate failure on an unchanged, silent driver must not spin.
	if w.changed([]stationuart.Port{p}, "darwin") || !w.changed(nil, "darwin") ||
		w.changed(nil, "darwin") || !w.changed([]stationuart.Port{p}, "darwin") || len(w) != 0 {
		t.Fatal("expected a single wakeup per missing and returning edge")
	}
	a.bytes.Add(1)
	for _, platform := range []string{"darwin", "linux", "windows"} {
		w[p.Key] = a.watchAfterFailure(platform)
		if w.changed([]stationuart.Port{p}, platform) != (platform == "darwin") || w.changed([]stationuart.Port{p}, platform) {
			t.Fatalf("%s: unexpected reopen on identical metadata", platform)
		}
	}
	a.bytes.Store(0)
	a.started -= 3
	w[p.Key] = a.watchAfterFailure("darwin")
	if !w.changed([]stationuart.Port{p}, "darwin") || len(w) != 0 {
		t.Fatal("a quiet working port can also reconnect between scans")
	}
}

func TestMacDiscoveryBeforeHangup(t *testing.T) {
	dir := t.TempDir()
	p := stationuart.Port{Key: "slot", Device: "/dev/cu.usbserial-example", Identity: [3]uint64{1, 2, 3}}
	b := &board{record: stationtask.BoardRecord{Serial: "BOARD-1", LastPath: p.Key}, info: object{"identity_status": "confirmed"}}
	queue := make(chan watchedReader, 1)
	a := &attachment{port: p, board: b, readerLost: queue}
	s := &Station{
		config: Options{Directory: dir}, ctx: t.Context(), registry: &stationtask.LocalRegistry{},
		ports: map[string]*attachment{p.Key: a}, boards: map[string]*board{b.record.Serial: b},
	}
	if len(s.missingCallouts([]stationuart.Port{p})) != 0 {
		t.Fatal("a port present before filtering must not reconnect")
	}
	path := filepath.Join(dir, p.Key)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if len(s.missingCallouts(nil)) != 0 {
		t.Fatal("an unexpected node is not a missing device")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.stopping.Store(true)
	if len(s.missingCallouts(nil)) != 0 {
		t.Fatal("manual stop must not reconnect")
	}
	a.stopping.Store(false)
	a.pause.request = &serialHandoff{}
	if len(s.missingCallouts(nil)) != 0 {
		t.Fatal("a paused reader must not reconnect")
	}
	a.pause.request = nil
	lost := s.missingCallouts(nil)[p.Key]
	if lost.IsZero() {
		t.Fatal("missing callout was not observed")
	}
	s.rememberReader(a, stationuart.Port{}, lost)
	select {
	case watch := <-queue:
		w := reconnectWatch{p.Key: watch}
		if watch.until != lost.Add(briefInterruption) || w.changed(nil, "darwin") ||
			!w.changed([]stationuart.Port{p}, "darwin") || len(w) != 0 {
			t.Fatal("return of the same node must wake discovery exactly once")
		}
	default:
		t.Fatal("would wait for the next periodic scan")
	}
	d := s.detached[p.Key]
	if d.confirmed != b || !d.canResume(p, lost.Add(time.Second), "darwin") {
		t.Fatal("scan-first disconnect did not preserve the original board")
	}
	a.readFailedAt = lost.Add(-3 * time.Second)
	s.rememberReader(a, stationuart.Port{}, lost)
	if s.detached[p.Key].canResume(p, lost, "darwin") {
		t.Fatal("later discovery must not extend the original deadline")
	}
}

func TestReconnectAcrossSuspend(t *testing.T) {
	short := 100 * time.Millisecond
	limit := adoptionSeconds * time.Second
	for _, tc := range []struct {
		active, wall, want time.Duration
	}{
		{short, short, short},
		{short, briefInterruption, briefInterruption},
		{short, briefInterruption + time.Nanosecond, briefInterruption + time.Nanosecond},
		{short, time.Hour, time.Hour},
		{time.Minute, short, time.Minute},
		{short, -time.Second, -1},
		{-time.Second, short, -1},
	} {
		if age := interruptionAge(tc.active, tc.wall); age != tc.want {
			t.Errorf("active=%s wall=%s: got %s, want %s", tc.active, tc.wall, age, tc.want)
		}
	}
	// An I/O retry of the original reader uses the longer adoption window.
	now := time.Now()
	r := readerRetry{board: &board{}, port: stationuart.Port{Key: "usb-1"}, lost: now}
	if !r.matches(r.port, now.Add(short)) || r.matches(r.port, now.Add(-short)) ||
		!r.matches(r.port, now.Add(limit-time.Nanosecond)) || r.matches(r.port, now.Add(limit)) {
		t.Fatal("reader retry extended or shortened its recovery window")
	}
}
