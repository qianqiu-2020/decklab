package stationupdate

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type managedStage struct{ *stagedChannel }

func (managedStage) Internal() bool { return true }

func TestPacmanUsesInstalledFormat(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "release-edition.txt"), []byte("community"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		platform, record string
		pacman, valid    bool
	}{
		{"linux", `{"profile":"complete","version":"1.2.3"}`, false, true},
		{"linux", `{"profile":"complete","version":"1.2.3","package_format":"pacman"}`, true, true},
		{"linux", `{"profile":"station","version":"1.2.3","package_format":"pacman"}`, false, false},
		{"linux", `{"profile":"complete","version":"1.2.3","package_format":"other"}`, false, false},
		{"windows", `{"profile":"complete","version":"1.2.3","package_format":"pacman"}`, false, false},
	} {
		if err := os.WriteFile(filepath.Join(root, "installation.json"), []byte(tc.record), 0644); err != nil {
			t.Fatal(err)
		}
		s := (&Service{Platform: tc.platform, Root: root, setupErr: errInstallation}).configure("amd64")
		if s.pacman != tc.pacman || (s.setupErr == nil) != tc.valid {
			t.Errorf("%s %s: pacman=%t, err=%v", tc.platform, tc.record, s.pacman, s.setupErr)
		}
	}
}

func TestPacmanInstall(t *testing.T) {
	for _, edition := range []string{"community", "internal"} {
		t.Run(edition, func(t *testing.T) {
			s, source, req, p := stageFixture(t, "linux")
			name := "decklab"
			s.pacman = true
			if edition == "internal" {
				name = "decklab-internal"
				s.internalEdition = true
				p.source = managedStage{source}
			}
			hooks := filepath.Join(s.Root, "share/libalpm/hooks")
			s.Root = filepath.Join(s.Root, "lib/decklab")
			if err := os.MkdirAll(hooks, 0755); err != nil {
				t.Fatal(err)
			}
			hook := filepath.Join(hooks, "90-decklab-idle.hook")
			var pkg, plan string
			var installs, checks, marks int
			current := s.Version
			s.run = func(_ context.Context, cmd string, args ...string) (string, error) {
				switch {
				case cmd == pacmanCommand && slices.Equal(args, []string{"-Q", name}):
					return name + " " + current + "-1", nil
				case cmd == "/usr/bin/bash" && len(args) == 5:
					if !slices.Equal(args, []string{archRecipe, filepath.Join(args[2], p.main.Name), args[2], req.version, edition}) {
						t.Fatalf("unexpected recipe %v", args)
					}
					if h, err := fileHash(args[1], p.main.Size); err != nil || h != p.main.SHA256 {
						t.Fatal("unverified package")
					}
					pkg = filepath.Join(args[2], name+"-"+req.version+"-1-x86_64.pkg.tar.zst")
					return "", nil
				case cmd == pacmanCommand && pkg != "" && slices.Equal(args, []string{"-Up", "--noconfirm", "--print-format", "%n %v %a", pkg}):
					if marks != 0 {
						t.Fatal("marked before preflight")
					}
					return plan, nil
				case cmd == pacmanCommand && pkg != "" && slices.Equal(args, []string{"-U", "--noconfirm", pkg}):
					if marks != 1 {
						t.Fatal("unrecorded upgrade")
					}
					installs++
					current = req.version
				case cmd == "/usr/bin/systemctl" && len(args) == 3 && args[0] == "is-active" && installs == 1:
					checks++
				default:
					t.Fatalf("unexpected command %s %v", cmd, args)
				}
				return "", nil
			}
			run := func() error { return s.installPacman(t.Context(), req, p, func() error { marks++; return nil }, true) }
			if err := run(); err != nil || pkg != "" || marks != 0 || source.downloads != 1 {
				t.Fatal("prepare", err)
			}
			req.prepare = false
			if err := run(); err == nil || pkg != "" {
				t.Fatal("missing guard accepted")
			}
			if err := os.WriteFile(hook, []byte("test"), 0644); err != nil {
				t.Fatal(err)
			}
			plan = name + " " + req.version + "-1 x86_64\nother 1.0-1 any"
			if err := run(); err == nil || marks != 0 || pkg == "" {
				t.Fatal("mixed transaction accepted")
			}
			plan = name + " " + req.version + "-1 x86_64"
			if err := run(); err != nil || source.downloads != 1 || installs != 1 || checks != 3 {
				t.Fatalf("install %v, downloads %d installs %d services %d", err, source.downloads, installs, checks)
			}
			if err := run(); err == nil || installs != 1 {
				t.Fatal("stale worker installed twice")
			}
		})
	}
}

func TestPacmanRejectsIncompatibleInput(t *testing.T) {
	for _, tc := range []string{"edition", "older", "component", "thin", "not-arch", "wrong-package", "wrong-platform", "tampered-cache"} {
		t.Run(tc, func(t *testing.T) {
			s, source, req, p := stageFixture(t, "linux")
			s.pacman = true
			run := func() error {
				return s.installPacman(t.Context(), req, p, func() error { t.Fatal("marked"); return nil }, true)
			}
			s.run = func(_ context.Context, cmd string, args ...string) (string, error) {
				if tc == "tampered-cache" && cmd == pacmanCommand && args[0] == "-Q" {
					return "decklab " + s.Version + "-1", nil
				}
				t.Fatal(cmd, args)
				return "", nil
			}
			want := 0
			switch tc {
			case "edition":
				s.internalEdition = true
			case "older":
				s.Version = req.version
			case "component":
				req.kind = "desktop"
			case "thin":
				s.thin = true
			case "not-arch":
				s.pacman = false
			case "wrong-package":
				p.main.Name = "other.deb"
			case "wrong-platform":
				s.Platform = "windows"
			case "tampered-cache":
				if err := run(); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(s.cache, blobPrefix+p.main.SHA256), []byte("bad"), 0600); err != nil {
					t.Fatal(err)
				}
				want = 1
			}
			req.prepare = false
			if err := run(); !errors.Is(err, errVersion) || source.downloads != want {
				t.Fatal(err, source.downloads)
			}
		})
	}
}

func TestPacmanGuard(t *testing.T) {
	s, _, _, _ := stageFixture(t, "linux")
	listener, err := net.Listen("unix", s.collector)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/local-update-lease" || r.Method != "GET" {
			t.Error(r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusLocked)
		_, _ = io.WriteString(w, `{"ok":false,"blocker":"active-tasks"}`)
	})}
	go server.Serve(listener)
	defer server.Close()
	for _, state := range []string{"active", "activating", "inactive", "failed"} {
		stopped := false
		s.run = func(_ context.Context, cmd string, args ...string) (string, error) {
			if cmd != "/usr/bin/systemctl" {
				t.Fatal(cmd)
			}
			switch args[0] {
			case "show":
				if args[1] == "decklab-collector.service" {
					return state, nil
				}
				return "0", nil
			case "stop":
				if !slices.Equal(args[1:], []string{"decklab.service", "decklab-agent-runner.service", "decklab-collector.service"}) {
					t.Fatal(args)
				}
				stopped = true
				return "", nil
			}
			t.Fatal(args)
			return "", nil
		}
		err := s.pacmanGuard(t.Context())
		want := state == "inactive" || state == "failed"
		if (err == nil) != want || stopped != want {
			t.Fatalf("%s: stop=%v err=%v", state, stopped, err)
		}
	}
}
