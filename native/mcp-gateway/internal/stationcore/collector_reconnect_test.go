//go:build decklab_registry_slice

package stationcore

import (
	"context"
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

// A silent reader can lose its USB registration between two polls even
// when devfs reuses the name and all three identity fields.
func TestMacSilentReaderWatch(t *testing.T) {
	p := stationuart.Port{Key: "slot", Device: "/dev/cu.usbserial-example", Identity: [3]uint64{1, 2, 3}}
	a := &attachment{port: p, started: epoch(), readFailedAt: time.Now(), callout: "180:171:7"}
	until := a.readFailedAt.Add(briefInterruption)
	found := []stationuart.Port{p}
	instance, calls := a.callout, 0
	s := &Station{callouts: func(ctx context.Context, ports []stationuart.Port) map[string]observedCallout {
		if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(until) || len(ports) != 1 || ports[0] != p {
			t.Fatal("changed the original deadline or queried an unrelated port")
		}
		calls++
		return map[string]observedCallout{p.Device: {instance: instance}}
	}}
	w := reconnectWatch{p.Key: a.watchAfterFailure("darwin")}
	for _, observed := range []string{a.callout, "", "181:172:9"} {
		instance = observed
		if w.changed(found, "darwin") {
			t.Fatal("unchanged device metadata caused an immediate reopen")
		}
		if w.replacedCallout(t.Context(), s, found) != (observed == "181:172:9") {
			t.Fatalf("incorrect wakeup for registration %q", observed)
		}
	}
	if len(w) != 0 || w.replacedCallout(t.Context(), s, found) || calls != 3 {
		t.Fatal("expected exactly one wakeup for the new registration")
	}
	for _, platform := range []string{"linux", "windows"} {
		if a.watchAfterFailure(platform).failedCallout != "" {
			t.Fatal("unexpected Mac registration watch on", platform)
		}
	}
	a.armedUntil = until
	if a.watchAfterFailure("darwin").failedCallout != "" {
		t.Fatal("watched the previous registration after a board switch")
	}
	a.armedUntil, a.callout = time.Time{}, ""
	w[p.Key] = a.watchAfterFailure("darwin")
	if w.replacedCallout(t.Context(), s, found) || calls != 3 {
		t.Fatal("missing original registration triggered an inventory query")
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

func TestMacReturnBeforeOccupancyCheck(t *testing.T) {
	p := stationuart.Port{Key: "slot", Device: "/dev/cu.fixture", Identity: [3]uint64{1, 2, 3}}
	lost := time.Now()
	d := detachedPort{lost: lost, identity: p.Identity, confirmed: &board{record: stationtask.BoardRecord{Serial: "BOARD-1", LastPath: p.Key}}}
	end := lost.Add(briefInterruption)
	checked := end.Add(100 * time.Millisecond)
	for _, tc := range []struct {
		offset time.Duration
		want   int64
	}{
		{-10 * time.Millisecond, 1990}, {0, 2000}, {time.Nanosecond, 0},
	} {
		// Only a continuously verified adapter can use the scan time. An
		// unverified BSD name on its own must still meet the old deadline.
		seen := end.Add(tc.offset)
		d.arrival = macArrival("", p, observedCallout{instance: "181:172:9"}, seen)
		if got := d.briefReconnect(checked).elapsedMS; got != tc.want ||
			d.canResume(p, checked, "darwin") != (tc.want > 0) {
			t.Errorf("offset %s: recovered after %d ms", tc.offset, got)
		}
		if d.canResume(p, seen.Add(briefInterruption+time.Nanosecond), "darwin") || d.canResume(p, seen.Add(-1), "darwin") {
			t.Fatal("stalled inspection or clock reversal retained identity")
		}
		d.arrival = macArrival("", p, observedCallout{}, seen)
		if d.canResume(p, checked, "darwin") {
			t.Fatal("unverified registration")
		}
	}
}

func TestMacLossPollBudget(t *testing.T) {
	now := time.Now()
	w := reconnectWatch{"slot": {missing: true, until: now.Add(briefInterruption)}}
	if w.pollInterval(now, "darwin") != 100*time.Millisecond {
		t.Fatal("unnecessary fast polling")
	}
	edge := now.Add(briefInterruption - 10*time.Millisecond)
	if got := w.pollInterval(edge.Add(-90*time.Millisecond), "darwin"); got != 5*time.Millisecond {
		t.Fatalf("unexpected late poll: %s", got)
	}
	if got := w.pollInterval(edge, "darwin"); got != time.Millisecond {
		t.Fatalf("short replug goes unobserved: %s", got)
	}
	for _, os := range []string{"windows", "linux"} {
		if w.pollInterval(edge, os) != 100*time.Millisecond {
			t.Fatal("unrelated platform changed")
		}
	}
	w["slot"] = watchedReader{until: now.Add(briefInterruption)}
	if w.pollInterval(edge, "darwin") != 100*time.Millisecond {
		t.Fatal("unchanged device triggered rapid inventory")
	}
}
