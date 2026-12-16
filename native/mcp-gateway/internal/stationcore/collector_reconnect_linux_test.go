//go:build decklab_registry_slice

package stationcore

import (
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
