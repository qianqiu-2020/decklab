//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"golang.org/x/sys/unix"
)

func readerFixture(t *testing.T) (*Station, testPort) {
	t.Helper()
	profiles, err := parseProfiles(defaultProfile(DefaultSettings()), []byte(`{
		"profiles":{"console":{"serial":{"baud":9600,"parity":"O","stop_bits":2}},
		            "slot":{"serial":{"baud":19200}}},
		"boards":{"BOARD-1":"console"},"ports":{"slot":"slot"}}`))
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Base: t.TempDir(), Directory: t.TempDir(), Profiles: profiles}
	p := virtualPort(t, opts.Directory, "slot")
	prepareStation(t, opts, p)
	return newTestStation(t, opts), p
}

func assertReader(t *testing.T, s *Station, p testPort, serial string) *attachment {
	t.Helper()
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	a := s.ports[p.port.Key]
	if a == nil || a.serial() != serial || a.settings != s.localProfile(serial, p.port.Key).line || a.profile.Load().line != a.settings {
		t.Fatal("unexpected connection or pending line settings")
	}
	term, err := unix.IoctlGetTermios(p.fd, unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	// PTYs can strip PARENB. The input parity check still exposes the
	// parity request made to the kernel.
	expected := uint32(unix.B19200)
	if serial != "" {
		expected = unix.B9600 | unix.CSTOPB
	}
	if term.Cflag&(unix.CBAUD|unix.CSTOPB) != expected || (term.Iflag&unix.INPCK != 0) != (serial != "") {
		t.Fatalf("wrong line at open: flags=%x input=%x", term.Cflag, term.Iflag)
	}
	return a
}

func TestCollectorHandoffProfile(t *testing.T) {
	for _, state := range []string{"confirmed", "expired", "conflict", "unknown", "replaced"} {
		t.Run(state, func(t *testing.T) {
			s, p := readerFixture(t)
			prior := s.prior.byPath["slot"]
			prior.Banner = &banner{Family: "bianbu", Observed: 10}
			s.prior.byPath["slot"] = prior
			want := ""
			switch state {
			case "confirmed":
				want = "BOARD-1"
			case "expired":
				s.prior.until = -1
			case "conflict":
				if _, err := s.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "mark-conflict", Serial: "BOARD-1"}); err != nil {
					t.Fatal(err)
				}
			case "unknown":
				clear(s.prior.byPath["slot"].Identity)
			case "replaced":
				if err := os.Remove(filepath.Join(s.config.Directory, "slot")); err != nil {
					t.Fatal(err)
				}
				p = virtualPort(t, s.config.Directory, "slot")
			}
			a := assertReader(t, s, p, want)
			if got := a.banners.last.Load(); want != "" && got != prior.Banner || want == "" && got != nil {
				t.Fatal("unexpected OS observation after handoff")
			}
			p.feed(t, "first\r\n")
			awaitBytes(t, a, "first\r\n")
		})
	}
}

type failedReader struct {
	stationuart.GuardedCOMPort
	closed bool
}

func (*failedReader) Read([]byte) (int, error) { return 0, unix.EIO }
func (r *failedReader) Close() error           { r.closed = true; return nil }

// Inject EIO through Line.Read without manipulating live file descriptors.
func failReader(t *testing.T, s *Station, old *attachment) *attachment {
	t.Helper()
	old.halt()
	<-old.done
	if !old.readFailedAt.IsZero() {
		t.Fatal("explicit stop treated as read failure")
	}
	r := &failedReader{}
	a := &attachment{device: stationuart.DemoLine(r), port: old.port, id: old.id, board: old.board,
		screen: s.terminal.Screen("serial", 80, 24, s.config.Scrollback), stream: newWindow(s.config.Scrollback),
		stop: make(chan struct{}), done: make(chan struct{})}
	s.mu.Lock()
	s.ports[old.port.Key] = a
	s.mu.Unlock()
	a.receive()
	if a.readFailedAt.IsZero() || !r.closed {
		t.Fatal("read failure did not retire reader")
	}
	return a
}

func TestCollectorReadFailure(t *testing.T) {
	for _, state := range []string{"same", "busy", "expired", "conflict", "uncertain", "replaced", "absent", "stop"} {
		t.Run(state, func(t *testing.T) {
			s, p := readerFixture(t)
			old := assertReader(t, s, p, "BOARD-1")
			if state == "stop" {
				old.halt()
				<-old.done
			} else {
				old = failReader(t, s, old)
			}
			hint := &banner{Family: "debian", Observed: 20}
			old.banners.last.Store(hint)
			want := ""
			switch state {
			case "same":
				want = "BOARD-1"
			case "busy":
				fd, err := unix.Open(p.port.Device, unix.O_WRONLY|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
				if err != nil {
					t.Fatal(err)
				}
				if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
					unix.Close(fd)
					t.Fatal(err)
				}
				err = s.Scan(t.Context())
				unix.Close(fd)
				if err == nil || s.failed["slot"] == nil || s.ports["slot"] != nil {
					t.Fatal("busy line bypassed backoff")
				}
				s.failed["slot"].retryAt = time.Time{}
				want = "BOARD-1"
			case "expired":
				old.readFailedAt = time.Now().Add(-(adoptionSeconds + 1) * time.Second)
			case "conflict":
				if _, err := s.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "mark-conflict", Serial: "BOARD-1"}); err != nil {
					t.Fatal(err)
				}
			case "uncertain":
				old.lastIdentity.Store(&identityFailure{serial: "BOARD-1"})
			case "replaced", "absent":
				path := filepath.Join(s.config.Directory, "slot")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if state == "replaced" {
					p = virtualPort(t, s.config.Directory, "slot")
					want = "BOARD-1"
					hint = nil // A new UART has not presented a login banner.
				} else {
					if err := s.Scan(t.Context()); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(p.port.Device, path); err != nil {
						t.Fatal(err)
					}
				}
			}
			next := assertReader(t, s, p, want)
			if got := next.banners.last.Load(); want != "" && got != hint || want == "" && got != nil {
				t.Fatal("unexpected OS observation after reader replacement")
			}
			if next.id == old.id || s.current(view{old, old.board}) || len(s.retries) != 0 {
				t.Fatal("stale reader or authority retained")
			}
			p.feed(t, "next\r\n")
			awaitBytes(t, next, "next\r\n")
		})
	}
}

// Without an observed read failure there is no measured interruption.
// The previous path by itself remains a display hint only.
func TestPendingPortReconnectHint(t *testing.T) {
	for _, state := range []string{"replacement", "missing-scan", "same-instance", "cold-start", "reader-restart"} {
		t.Run(state, func(t *testing.T) {
			s, p := readerFixture(t)
			path := filepath.Join(s.config.Directory, p.port.Key)
			var old *attachment
			if state != "cold-start" {
				old = assertReader(t, s, p, "BOARD-1")
			}
			if state == "reader-restart" {
				old.halt()
				<-old.done
			} else {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if state == "missing-scan" || state == "same-instance" {
					if err := s.Scan(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				if state == "same-instance" {
					if err := os.Symlink(p.port.Device, path); err != nil {
						t.Fatal(err)
					}
				} else {
					p = virtualPort(t, s.config.Directory, p.port.Key)
				}
			}
			a := assertReader(t, s, p, "")
			if a.watch != nil || old != nil && (old.id == a.id || s.current(view{old, old.board})) {
				t.Fatal("old authority or an automatic probe on the new port")
			}
			row := func(owner, restricted bool) object {
				t.Helper()
				for _, r := range s.inventory(t.Context(), owner, restricted)["devices"].([]object) {
					if r["connection_id"] == a.id {
						return r
					}
				}
				t.Fatal("missing attachment")
				return nil
			}
			want := state == "replacement" || state == "missing-scan"
			for _, data := range []string{"", "idle login: "} {
				if data != "" {
					p.feed(t, data)
					awaitBytes(t, a, data)
				}
				r := row(true, false)
				c := child(r, "port_candidate")
				if c["serial"] != "BOARD-1" || (c["reconnected"] == true) != want || r["serial"] != "" ||
					r["state"] != "pending" || r["bytes"] != int64(len(data)) {
					t.Fatalf("pending hint = %v, serial=%v, state=%v bytes=%v (%T)", c, r["serial"], r["state"], r["bytes"], r["bytes"])
				}
				if row(false, false)["port_candidate"] != nil || row(true, true)["port_candidate"] != nil {
					t.Fatal("port history outside owner scope")
				}
			}
			var b [1]byte
			if _, err := unix.Read(p.fd, b[:]); err != unix.EAGAIN {
				t.Fatalf("unexpected serial input: %v", err)
			}
		})
	}
}

func TestDetachedPortLifetime(t *testing.T) {
	now := time.Now()
	d := detachedPort{identity: [3]uint64{2, 3, 4}, until: now.Add(2 * time.Minute)}
	next := stationuart.Port{Identity: [3]uint64{2, 5, 4}}
	if !d.replacedBy(next, now) || d.replacedBy(next, d.until) || d.replacedBy(next, d.until.Add(time.Minute)) ||
		d.replacedBy(stationuart.Port{}, now) || d.replacedBy(stationuart.Port{Identity: d.identity}, now) ||
		(detachedPort{until: d.until}).replacedBy(next, now) {
		t.Fatal("only a new endpoint with both fingerprints inside the window is eligible")
	}
}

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
	exact := now.Add(2 * time.Second)
	for _, tc := range []struct {
		windows bool
		port    stationuart.Port
		want    bool
	}{{true, original, true}, {true, renumbered, true}, {true, changed, false}, {true, wrong, false},
		{false, original, false}, {false, changed, true}} {
		if d.canResume(tc.port, exact, tc.windows) != tc.want ||
			d.canResume(tc.port, exact.Add(time.Nanosecond), tc.windows) {
			t.Errorf("wrong endpoint or duration check: %+v", tc)
		}
	}
	unstable := original
	unstable.Key = "COM7"
	b.record.LastPath = unstable.Key
	if d.canResume(unstable, exact, true) {
		t.Fatal("COM number alone cannot establish a USB location")
	}
	watch := reconnectWatch{original.Key: {port: original}}
	if watch.changed([]stationuart.Port{original}, true) || !watch.changed(nil, true) ||
		watch.changed(nil, true) || !watch.changed([]stationuart.Port{original}, true) || len(watch) != 0 {
		t.Fatal("same COM return must wake discovery once per observed edge")
	}
	watch[original.Key] = watchedReader{port: original}
	if !watch.changed([]stationuart.Port{renumbered}, true) || len(watch) != 0 {
		t.Fatal("a new COM number should wake discovery")
	}
}

func TestBriefReconnectFailedOpen(t *testing.T) {
	s, p := readerFixture(t)
	old := failReader(t, s, assertReader(t, s, p, "BOARD-1"))
	if err := os.Remove(filepath.Join(s.config.Directory, "slot")); err != nil {
		t.Fatal(err)
	}
	p = virtualPort(t, s.config.Directory, "slot")
	fd, err := unix.Open(p.port.Device, unix.O_WRONLY|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err = s.Scan(t.Context()); err == nil || s.failed["slot"] == nil || s.detached["slot"].confirmed != nil {
		t.Fatal("a failed open must invalidate the brief reconnect")
	}
	if err = unix.Flock(fd, unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	s.failed["slot"].retryAt = time.Time{}
	next := assertReader(t, s, p, "")
	if next.id == old.id || next.board != nil {
		t.Fatal("a later attempt followed a failed reopen")
	}
}

func TestBriefReconnection(t *testing.T) {
	now := time.Now()
	d := detachedPort{lost: now, previousSerial: "BOARD-1"}
	if d.briefReconnect(now).elapsedMS != 0 || d.briefReconnect(now.Add(-time.Second)).elapsedMS != 0 ||
		d.briefReconnect(now.Add(2*time.Second)).elapsedMS != 2000 ||
		d.briefReconnect(now.Add(2*time.Second+time.Nanosecond)) != (briefReconnect{}) {
		t.Fatal("must check the full duration before rounding to milliseconds")
	}
	for _, state := range []string{"quick", "missing", "twice", "late", "conflict", "unverified", "manual-stop", "duplicate", "pending-twice", "other-path", "armed"} {
		t.Run(state, func(t *testing.T) {
			s, p := readerFixture(t)
			old := assertReader(t, s, p, "BOARD-1")
			rounds := 1
			if state == "twice" || state == "pending-twice" {
				rounds++
			}
			for round := range rounds {
				old.halt()
				<-old.done
				// Deterministic clock for the observed interruption, not the last received byte.
				old.readFailedAt = time.Now().Add(-400 * time.Millisecond)
				switch state {
				case "late":
					old.readFailedAt = time.Now().Add(-2100 * time.Millisecond)
				case "manual-stop":
					old.readFailedAt = time.Time{}
				case "unverified":
					old.lastIdentity.Store(&identityFailure{serial: "BOARD-1"})
				case "conflict":
					old.conflict.Store(&stationuart.Conflict{Kind: "reader"})
				case "armed":
					old.armedUntil = time.Now().Add(time.Minute)
				case "pending-twice":
					if round == 0 {
						old.readFailedAt = time.Now().Add(-3 * time.Second)
					}
				case "other-path":
					old.board.record.LastPath = "elsewhere"
				case "duplicate":
					if _, err := s.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "mark-conflict", Serial: "BOARD-1"}); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Remove(filepath.Join(s.config.Directory, "slot")); err != nil {
					t.Fatal(err)
				}
				if state == "missing" {
					if err := s.Scan(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				p = virtualPort(t, s.config.Directory, "slot")
				quick := state == "quick" || state == "missing" || state == "twice"
				want := ""
				if quick {
					want = "BOARD-1"
				}
				next := assertReader(t, s, p, want)
				if next.watch != nil || next.id == old.id || s.current(view{old, old.board}) || next.bytes.Load() != 0 {
					t.Fatal("short gap carried over a reader or probe")
				}
				if _, err := s.selectView(old.key(), old.serial(), old.id); err == nil {
					t.Fatal("old connection still accepted")
				}
				gap := next.brief.elapsedMS
				if quick && (next.board != old.board || next.log.directory != old.board.archive || gap < 400 || gap > 2000) {
					t.Fatalf("did not resume original archive after %d ms", gap)
				}
				if quick {
					row, err := s.registry.Directory(t.Context(), stationtask.DirectoryRequest{Action: "lookup", Serial: &want})
					if err != nil || row.Record == nil || row.Record.Board == nil || row.Record.Board.LastDev != p.port.Device {
						t.Fatalf("restored port number was not persisted: %v", err)
					}
				}
				for _, scope := range []struct{ owner, restricted bool }{{true, false}, {false, false}, {true, true}} {
					rows := s.inventory(t.Context(), scope.owner, scope.restricted)["devices"].([]object)
					if quick && (len(rows) != 1 || rows[0]["state"] != "online" || rows[0]["serial"] != want || rows[0]["connection_id"] != next.id) {
						t.Fatal("board did not return as a single online device")
					}
					for _, row := range rows {
						if (quick || !scope.owner || scope.restricted) && row["port_candidate"] != nil {
							t.Fatal("reconnection leaked board history")
						}
					}
				}
				events := view{a: next}.captureEvents()
				if len(events) != 1 || events[0].Event != "serial-capture-started" {
					t.Fatal(events)
				}
				data, _ := json.Marshal(events[0])
				var detail object
				if err := json.Unmarshal(data, &detail); err != nil || quick && detail["reconnect_ms"] != float64(gap) ||
					(state == "late" || state == "manual-stop") && detail["reconnect_ms"] != nil {
					t.Fatalf("wrong capture event %s", data)
				}
				old = next
			}
		})
	}
}

func TestReaderHangupWakesDiscovery(t *testing.T) {
	s, p := readerFixture(t)
	old := assertReader(t, s, p, "BOARD-1")
	// Allocate before hangup so devpts cannot recycle the exact same inode and minor.
	next := virtualPort(t, t.TempDir(), "slot")
	// Keep the original fd reserved for the fixture cleanup and hang up the master.
	placeholder, err := unix.Open("/dev/null", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(placeholder)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != context.Canceled {
			t.Errorf("collector: %v", err)
		}
	}()
	if err := unix.Dup3(placeholder, p.fd, unix.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	select {
	case <-old.done:
	case <-time.After(time.Second):
		t.Fatal("reader did not see hangup")
	}
	if err := os.Remove(filepath.Join(s.config.Directory, "slot")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(380 * time.Millisecond)
	if err := os.Symlink(next.port.Device, filepath.Join(s.config.Directory, "slot")); err != nil {
		t.Fatal(err)
	}
	for until := time.Now().Add(1400 * time.Millisecond); time.Now().Before(until); {
		for _, row := range s.inventory(t.Context(), true, false)["devices"].([]object) {
			if row["dev"] == next.port.Device && row["state"] == "online" && row["serial"] == "BOARD-1" && row["connection_id"] != old.id {
				v, err := s.selectView("", "BOARD-1", text(row, "connection_id"))
				if err != nil || v.a.brief.elapsedMS < 380 || v.a.brief.elapsedMS > 2000 || v.a.brief.disconnectedAt == 0 {
					t.Fatalf("missing measured interruption: %v", err)
				}
				var b [1]byte
				if _, err := unix.Read(next.fd, b[:]); err != unix.EAGAIN {
					t.Fatalf("unexpected serial input: %v", err)
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("short interruption missed between normal directory scans")
}
