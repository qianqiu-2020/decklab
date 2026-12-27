//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
)

func TestCollectorHandoffSlowWriter(t *testing.T) {
	for _, scenario := range []string{"unchanged", "replaced", "expired", "interrupted"} {
		t.Run(scenario, func(t *testing.T) {
			opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
			var ports []testPort
			for _, key := range []string{"first", "second", "third", "fourth"} {
				ports = append(ports, virtualPort(t, opts.Directory, key))
			}
			records := prepareStation(t, opts, ports...)
			s := newTestStation(t, opts)
			original, err := os.ReadFile(s.config.Handoff)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "expired" {
				s.prior.until = uptime() + 1
			}
			db, err := openFixtureRegistry(s)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			// Hold SQLite's write lock until the first Attach is slow enough to
			// suspend other writes. Its own transaction still has time to complete.
			blocker, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback()
			scanned := make(chan error, 1)
			ctx := t.Context()
			go func() { scanned <- s.Scan(ctx) }()
			until := time.Now().Add(6 * time.Second)
			for !s.registry.Degraded() && time.Now().Before(until) {
				select {
				case err := <-scanned:
					t.Fatal("scan did not wait for the writer", err)
				case <-time.After(10 * time.Millisecond):
				}
			}
			if !s.registry.Degraded() || s.registry.Lost() {
				t.Fatal("expected a slow, live registry")
			}
			// Other writes are still blocked. A different adapter at the
			// same path must not inherit this identity while Attach is waiting.
			if _, err := s.registry.OpenPort(t.Context(), "other", randomID()); !errors.Is(err, stationtask.ErrRegistryLost) {
				t.Fatal("admitted a second writer", err)
			}
			switch scenario {
			case "interrupted":
				s.registry.Fence()
			case "replaced":
				if err := os.Remove(filepath.Join(opts.Directory, "first")); err != nil {
					t.Fatal(err)
				}
				virtualPort(t, opts.Directory, "first")
			}
			if err := blocker.Rollback(); err != nil {
				t.Fatal(err)
			}
			err = <-scanned
			if scenario == "interrupted" {
				if !errors.Is(err, errHandoff) || !s.registry.Lost() {
					t.Fatal("failed startup could serve clients", err)
				}
				if err := s.Close(); err != nil && !errors.Is(err, stationtask.ErrRegistryLost) {
					t.Fatal(err)
				}
				if got, err := os.ReadFile(s.config.Handoff); err != nil || !bytes.Equal(got, original) {
					t.Fatal("lost or refreshed the original handoff on failed restart", err)
				}
				s = newTestStation(t, opts)
			} else if err != nil && scenario != "replaced" {
				t.Fatal(err)
			}
			if err := s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, record := range records {
				want := record.Serial
				if scenario == "expired" || scenario == "replaced" && record.Key == "first" {
					want = ""
				}
				a := s.ports[record.Key]
				if a == nil || a.serial() != want {
					t.Errorf("wrong board on %s, want %q, timings %+v", record.Key, want, s.registry.SlowOperations())
				}
			}
		})
	}
}

func TestCollectorCrashCheckpoint(t *testing.T) {
	for _, kind := range []string{"unchanged", "switch", "retired", "replaced", "other-connection", "conflict", "expired", "other-boot", "bad-handoff", "invalid", "normal-stop", "retry", "retry-retired", "retry-expired", "retry-missing"} {
		t.Run(kind, func(t *testing.T) {
			opts, p := prepareAPIStation(t, false, 0)
			opts.Checkpoint = filepath.Join(t.TempDir(), "observed")
			f := openAPIStation(t, opts, p)
			f.v.feed(t, "private screen\r\n")
			awaitBytes(t, f.a, "private screen\r\n")
			if err := f.s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			raw, err := stationowner.ReadPrivate(opts.Checkpoint, 4096)
			var r restartRecord
			if err != nil || json.Unmarshal(raw, &r) != nil || len(r.Connections) != 1 {
				t.Fatal("missing private observation", err)
			}
			c := r.Connections[0]
			if c.Previous != f.a.id || c.Banner != nil || c.Screen != nil || c.Geometry != nil {
				t.Fatal("expected only the attachment identity")
			}
			switch kind {
			case "switch":
				f.call(t, "switch-mode", f.switchBody(), 200)
			case "retired":
				db, err := openFixtureRegistry(f.s)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.Exec("INSERT INTO events(ts,serial,actor,action,detail) VALUES(1,'BOARD-1','web','serial-attachment-retired',?)", f.a.id)
				if e := db.Close(); err != nil || e != nil {
					t.Fatal(err, e)
				}
			case "conflict":
				if _, err := f.s.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "mark-conflict", Serial: c.Serial}); err != nil {
					t.Fatal(err)
				}
			}
			f.server.Close()
			if err := f.s.close(kind == "normal-stop"); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "normal-stop":
				if _, err := os.Lstat(opts.Checkpoint); !os.IsNotExist(err) {
					t.Fatal("clean handoff retained a crash observation")
				}
			case "replaced":
				if err := os.Remove(filepath.Join(opts.Directory, p.port.Key)); err != nil {
					t.Fatal(err)
				}
				virtualPort(t, opts.Directory, p.port.Key)
			case "bad-handoff":
				if err := os.WriteFile(f.s.config.Handoff, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "invalid", "expired", "other-boot", "other-connection":
				if kind == "expired" {
					*r.Created -= adoptionSeconds + 1
				} else if kind == "other-boot" {
					r.Boot = "other"
				} else if kind == "other-connection" {
					r.Connections[0].Previous = randomID()
				}
				raw, _ = json.Marshal(r)
				if kind == "invalid" {
					raw = raw[:len(raw)/2]
				}
				if err := os.WriteFile(opts.Checkpoint, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			s := newTestStation(t, opts)
			switch kind {
			case "retry", "retry-retired", "retry-expired", "retry-missing":
				db, err := openFixtureRegistry(s)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if _, err := db.Exec(`CREATE TRIGGER fail_attach BEFORE INSERT ON connection_identities
					BEGIN SELECT RAISE(ABORT, 'fixture rollback'); END`); err != nil {
					t.Fatal(err)
				}
				if err := s.Scan(t.Context()); err == nil || s.registry.Lost() || len(s.ports) != 0 {
					t.Fatal("expected a rolled-back attachment on a live registry", err)
				}
				if _, err := db.Exec("DROP TRIGGER fail_attach"); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "retry-retired":
					if _, err := db.Exec("INSERT INTO events(ts,serial,actor,action,detail) VALUES(1,?,'web','serial-attachment-retired',?)", c.Serial, c.Previous); err != nil {
						t.Fatal(err)
					}
				case "retry-expired":
					s.prior.until = 0
				case "retry-missing":
					key := filepath.Join(opts.Directory, p.port.Key)
					if err := os.Remove(key); err != nil {
						t.Fatal(err)
					}
					if err := s.Scan(t.Context()); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(p.port.Device, key); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := ""
			if kind == "unchanged" || kind == "normal-stop" || kind == "retry" {
				want = c.Serial
			}
			a := s.ports[p.port.Key]
			if a == nil || a.id == c.Previous || a.serial() != want {
				t.Fatal("unexpected attachment after restart")
			}
			if want == "" {
				if _, err := os.Lstat(opts.Checkpoint); !os.IsNotExist(err) {
					t.Fatal("retained a rejected observation")
				}
			}
		})
	}
}

func TestCollectorStartupRollback(t *testing.T) {
	opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
	var ports []testPort
	for i := range 4 {
		ports = append(ports, virtualPort(t, opts.Directory, fmt.Sprintf("uart-%d", i)))
	}
	records := prepareStation(t, opts, ports...)
	path := filepath.Join(opts.Base, "collector-handoff.json")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []string{"listener", "discovery", "cancel"} {
		attempt := opts
		if failure == "discovery" {
			attempt.Directory = path // regular file instead of a directory
		}
		s := newTestStation(t, attempt)
		if other, err := Open(t.Context(), opts); !errors.Is(err, stationowner.ErrBusy) {
			if other != nil {
				other.Close()
			}
			t.Fatal("ownership lost before first scan", err)
		}
		switch failure {
		case "listener":
			// The Linux service closes immediately if it cannot bind.
		case "discovery":
			if err := s.Scan(t.Context()); err == nil {
				t.Fatal("expected failed discovery")
			}
		case "cancel":
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := s.Scan(ctx); err == nil {
				t.Fatal("expected interrupted scan")
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
			t.Fatal(failure, "changed the previous collector's evidence", err)
		}
	}
	next := newTestStation(t, opts)
	for range 2 {
		if err := next.Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("handoff not consumed at first scan", err)
		}
		for _, r := range records {
			if a := next.ports[r.Key]; a == nil || a.serial() != r.Serial {
				t.Fatal("lost board after failed startup", r.Key)
			}
		}
	}
}

func TestCollectorStartupReplacedHandoff(t *testing.T) {
	opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
	records := prepareStation(t, opts, virtualPort(t, opts.Directory, "slot"))
	s := newTestStation(t, opts)
	path := s.config.Handoff
	records[0].Serial = "replacement"
	if err := saveHandoff(path, records); err != nil {
		t.Fatal(err)
	}
	replacement, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// macOS has no Linux abstract socket namespace. Use a short path in a private directory.
	t.Chdir(t.TempDir())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: "collector.sock"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := s.Serve(ctx, listener, cancel); !errors.Is(err, errHandoff) || len(s.ports) != 0 {
		t.Fatal("replacement must stop startup before opening readers", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, replacement) {
		t.Fatal("modified the replacement handoff", err)
	}
}
