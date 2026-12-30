package stationupdate

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationrelease"
)

type stagedChannel struct{ downloads int }

func (c *stagedChannel) Internal() bool { return false }
func (c *stagedChannel) Download(_ context.Context, item artifact, w io.Writer) error {
	c.downloads++
	_, err := io.WriteString(w, item.Name)
	return err
}

func stageFixture(t *testing.T, platform string) (*Service, *stagedChannel, request, packages) {
	t.Helper()
	dir := t.TempDir()
	s := &Service{Root: dir, Platform: platform, Version: "1.2.3", temporary: t.TempDir(),
		cache: filepath.Join(dir, "verified"), statusPath: filepath.Join(dir, "receipt"), collector: filepath.Join(dir, "c.sock")}
	r := request{version: "1.2.4", prepare: true}
	item := filename(platform, "", r.version)
	source := &stagedChannel{}
	p := packages{source: source, main: artifact{Name: item, Size: int64(len(item)), SHA256: digest([]byte(item))}}
	return s, source, r, p
}

func TestUpdatePrepareAndCutover(t *testing.T) {
	t.Run("release", func(t *testing.T) { testCutover(t, false) })
	t.Run("local", func(t *testing.T) { testCutover(t, true) })
}

func testCutover(t *testing.T, localBuild bool) {
	const task = "0123456789abcdef01234567"
	s, source, req, p := stageFixture(t, "linux")
	if localBuild {
		s.localBase = s.Version
		s.Version += "+local.g12345678"
	}
	listener, err := net.Listen("unix", s.collector)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	released := make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/local-update-lease" || r.Method != "GET" {
			t.Error("unexpected collector request")
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusLocked)
			_, _ = io.WriteString(w, `{"ok":false,"blocker":"board-holds","blocking_task_id":"`+task+`","error":"private"}`)
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = buf.WriteString("HTTP/1.0 200 OK\r\nContent-Length: 11\r\n\r\n{\"ok\":true}")
		_ = buf.Flush()
		_, _ = buf.ReadByte()
		close(released)
	})}
	go server.Serve(listener)
	defer server.Close()
	var downloads, marks, installs int
	s.run = func(_ context.Context, cmd string, args ...string) (string, error) {
		switch cmd {
		case "/usr/bin/dpkg-query":
			return s.Version, nil
		case "/usr/bin/dpkg":
			if !slices.Equal(args, []string{"--compare-versions", req.version, "gt", s.Version}) {
				t.Fatal("unexpected install", args)
			}
		case "/usr/bin/dpkg-deb":
			if hash, e := fileHash(args[1], p.main.Size); e != nil || hash != p.main.SHA256 {
				t.Fatal("unverified input")
			}
			return map[string]string{"Package": "decklab", "Version": req.version, "Architecture": "amd64", "DeckLab-Edition": "community"}[args[2]], nil
		case "/usr/bin/apt-get":
			if !slices.Contains(args, "--no-remove") {
				t.Fatal("missing APT safety option")
			}
			switch {
			case slices.Contains(args, "--download-only"):
				if calls.Load() != int32(marks) || downloads != marks {
					t.Fatal("dependency download behind admission gate")
				}
				downloads++
			case !slices.Contains(args, "--no-download") && args[len(args)-2] == "install":
				methods := filepath.Join(filepath.Dir(args[len(args)-1]), "methods")
				entries, err := os.ReadDir(methods)
				if err != nil || len(entries) != 2 || !slices.Contains(args, "Dir::Bin::Methods="+methods+"/") {
					t.Fatal("cutover must allow APT to acquire only local files", args, err)
				}
				for _, name := range []string{"file", "copy"} {
					if dest, err := os.Readlink(filepath.Join(methods, name)); err != nil || dest != "/usr/lib/apt/methods/"+name {
						t.Fatal("unexpected APT method", dest, err)
					}
				}
				select {
				case <-released:
					t.Fatal("lease released too early")
				default:
				}
				if calls.Load() != 2 || marks != 2 {
					t.Fatal("cutover without exclusive permission")
				}
				installs++
			default:
				t.Fatal("network access during cutover")
			}
		case "/usr/bin/systemctl":
			if args[0] != "show" || calls.Load() != 2 {
				t.Fatal("unexpected service operation")
			}
			return "0", nil
		default:
			t.Fatal("unexpected process", cmd)
		}
		return "", nil
	}
	install := func() error {
		return s.installDeb(t.Context(), req, p, func() error {
			marks++
			return nil
		}, true)
	}
	if err = install(); err != nil || downloads != 1 || marks != 0 || calls.Load() != 0 || source.downloads != 1 {
		t.Fatal("preparation attempted to stop the station", err)
	}
	downloads = 0
	req.prepare = false
	err = install()
	var held *Blocker
	if !errors.As(err, &held) || held.TaskID != task || installs != 0 {
		t.Fatal("late blocker ignored", err)
	}
	if err = s.record(req, "failed", held); err != nil {
		t.Fatal(err)
	}
	local := child(s.Receipt(true), "update_install_failure")
	public := child(s.Receipt(false), "update_install_failure")
	if local["blocking_task_id"] != task || local["error"] == "private" || public["blocking_task_id"] != nil || public["error"] != nil {
		t.Fatal("unexpected blocker visibility")
	}
	if err = install(); err != nil || downloads != 2 || installs != 1 || source.downloads != 1 {
		t.Fatal("explicit retry failed to reuse the verified package", err)
	}
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("lease retained after installation")
	}
	if entries, err := os.ReadDir(s.temporary); err != nil || len(entries) != 0 {
		t.Fatal("temporary copy left behind")
	}
}

func TestLocalInstallRequiresUnchangedPackage(t *testing.T) {
	s, source, req, p := stageFixture(t, "linux")
	s.localBase, s.Version = s.Version, s.Version+"+local.g12345678"
	s.run = func(_ context.Context, cmd string, args ...string) (string, error) {
		if cmd != "/usr/bin/dpkg-query" {
			t.Fatal("unexpected call after a version change", cmd)
		}
		return s.localBase + "+local.g87654321", nil
	}
	if err := s.installDeb(t.Context(), req, p, nil, true); !errors.Is(err, errVersion) || source.downloads != 0 {
		t.Fatal("package identity changed", err, source.downloads)
	}
	req.prepare = false
	if err := s.record(req, "installed", nil); err != nil {
		t.Fatal(err)
	}
	if m := child(s.Receipt(true), "update_install_status"); m["previous_version"] != "1.2.3" {
		t.Fatal(m)
	}
}

func TestUpdatePrepareCacheAndWindowsSetup(t *testing.T) {
	s, source, r, p := stageFixture(t, "windows")
	for range 2 {
		if err := s.prepareWindows(t.Context(), r, p); err != nil {
			t.Fatal(err)
		}
	}
	if source.downloads != 1 || len(s.Receipt(true)) != 0 {
		t.Fatal("preparation ran Setup or downloaded twice")
	}
	cached := filepath.Join(s.cache, blobPrefix+p.main.SHA256)
	manual := filepath.Join(s.cache, "previous-release.exe")
	setupFile(t, manual, "manual rollback")
	setupFile(t, cached, "changed")
	if err := s.prepareWindows(t.Context(), r, p); !errors.Is(err, errVersion) {
		t.Fatal("unverified installer accepted", err)
	}
	s.prunePrepared(nil)
	if !regular(cached) || !regular(manual) {
		t.Fatal("changed file or rollback removed")
	}
	if err := os.Remove(cached); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(manual, cached); err != nil {
		t.Fatal(err)
	}
	if err := s.prepareWindows(t.Context(), r, p); err == nil {
		t.Fatal("redirected cache accepted")
	}
	s.prunePrepared(nil)
	if !regular(manual) {
		t.Fatal("redirection changed the rollback")
	}
	if err := os.Remove(cached); err != nil {
		t.Fatal(err)
	}
	if err := s.prepareWindows(t.Context(), r, p); err != nil {
		t.Fatal(err)
	}
	s.prunePrepared(nil)
	if regular(cached) || !regular(manual) {
		t.Fatal("did not retire only the verified blob")
	}
	if files, err := os.ReadDir(s.temporary); err != nil || len(files) != 0 {
		t.Fatal("temporary installer survived")
	}
}

func TestUpdateStagedMigrationRechecksRemovals(t *testing.T) {
	s, _, _, _ := stageFixture(t, "linux")
	var plans, downloads int
	s.run = func(_ context.Context, cmd string, args ...string) (string, error) {
		if cmd != "/usr/bin/apt-get" || !slices.Contains(args, "--no-purge") {
			t.Fatal("unexpected migration command")
		}
		if slices.Contains(args, "-s") {
			plans++
			if plans == 1 {
				return "Remv decklab-station", nil
			}
			return "Remv decklab-station\nRemv unrelated", nil
		}
		if !slices.Contains(args, "--download-only") {
			t.Fatal("changed migration plan reached package installation")
		}
		downloads++
		return "", nil
	}
	if err := s.aptDeb(t.Context(), "fixture.deb", true, "--download-only"); err != nil {
		t.Fatal(err)
	}
	if err := s.installCachedDeb(t.Context(), filepath.Join(t.TempDir(), "fixture.deb"), true); err == nil || plans != 2 || downloads != 1 {
		t.Fatal("missing migration recheck")
	}
}

func TestUpdateFailedBatchKeepsEarlierCache(t *testing.T) {
	s, _, _, p := stageFixture(t, "linux")
	dir := t.TempDir()
	setupFile(t, filepath.Join(dir, p.main.Name), p.main.Name)
	if err := s.savePrepared(dir, []artifact{p.main}); err != nil {
		t.Fatal(err)
	}
	var next []artifact
	for _, component := range []string{"station", "desktop"} {
		name := filename("linux", component, "1.2.5")
		next = append(next, artifact{Name: name, Size: int64(len(name)), SHA256: digest([]byte(name))})
		setupFile(t, filepath.Join(dir, name), name)
	}
	setupFile(t, filepath.Join(dir, next[1].Name), "truncated")
	if err := s.savePrepared(dir, next); !errors.Is(err, errVersion) {
		t.Fatal("partial preparation accepted", err)
	}
	files, err := os.ReadDir(s.cache)
	if err != nil || len(files) != 1 || files[0].Name() != blobPrefix+p.main.SHA256 {
		t.Fatal("failed preparation changed the earlier cache", files, err)
	}
}

func TestUpdatePrepareProtocolAndInterruption(t *testing.T) {
	s, _, r, _ := stageFixture(t, "linux")
	if v, e := parse(r.line()); e != nil || r != v || r.line() != "prepare 1.2.4" {
		t.Fatal("wrong preparation command", v, e)
	}
	for _, line := range []string{"prepare latest", "prepare 1.2.4 ", "prepare desktop 1.2.4", "prepare 1.2.4\n1.2.4"} {
		if _, err := parse(line); err == nil {
			t.Fatal("invalid command accepted", line)
		}
	}
	for _, state := range []string{"preparing", "prepared"} {
		if err := s.record(r, state, nil); err != nil || s.interrupted() != nil {
			t.Fatal("could not check preparation receipt", err)
		}
		m := s.Receipt(true)
		if state == "prepared" && child(m, "update_install_status")["state"] != state ||
			state == "preparing" && child(m, "update_install_failure")["error"] != errInterrupted.Error() {
			t.Fatal(m)
		}
	}
}

func TestUpdatePrepareLostWorkerReply(t *testing.T) {
	s, _, req, _ := stageFixture(t, "linux")
	s.socket = filepath.Join(t.TempDir(), "u.sock")
	listener, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	seen := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		seen <- line
	}()
	if err := s.submitLinux(t.Context(), req); !errors.Is(err, ErrUnconfirmed) {
		t.Fatal("lost reply reported as failure or success", err)
	}
	if command := <-seen; command != "prepare 1.2.4\n" {
		t.Fatal("missing explicit preparation mode", command)
	}
}

func TestUpdatePrepareReceiptAndReleaseChange(t *testing.T) {
	s, _, r, p := stageFixture(t, "windows")
	const base = "/repository/public/test"
	var changed atomic.Bool
	var downloads atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch q.URL.Path {
		case base + "/latest.json":
			version := r.version
			if changed.Load() {
				version = "1.2.5"
			}
			item := object{"name": p.main.Name, "size": p.main.Size, "sha256": p.main.SHA256}
			_ = json.NewEncoder(w).Encode(object{"schema": 1, "edition": "internal", "version": version, "packages": object{"windows": item}})
		case base + "/v" + r.version + "/" + p.main.Name:
			downloads.Add(1)
			_, _ = io.WriteString(w, p.main.Name)
		default:
			t.Error("unexpected channel request")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	setupFile(t, filepath.Join(s.Root, "release-edition.txt"), "internal")
	setupFile(t, filepath.Join(s.Root, "update-nexus-ca.pem"), string(cert))
	if err := write(filepath.Join(s.Root, "update-channel.json"), object{"nexus_base": server.URL + base, "nexus_ca": true}); err != nil {
		t.Fatal(err)
	}
	var err error
	if s.channel, err = stationrelease.Open(s.Root, s.Version); err != nil {
		t.Fatal(err)
	}
	for _, local := range []bool{false, true} {
		offer, err := s.Check(t.Context(), local)
		if err != nil || (offer["local_prepare"] == true) != local || offer["local_install"] != local {
			t.Fatal("incorrect local action scope", err)
		}
	}
	ack := func() {
		if child(s.Receipt(true), "update_install_status")["state"] != "preparing" {
			t.Fatal("acknowledged before the preparation receipt")
		}
	}
	if err := s.install(t.Context(), r, ack); err != nil {
		t.Fatal(err)
	}
	if m := child(s.Receipt(true), "update_install_status"); m["state"] != "prepared" || m["version"] != r.version || len(m) != 3 {
		t.Fatal("wrong receipt or leaked cache metadata", m)
	}
	changed.Store(true)
	if err := s.install(t.Context(), request{version: r.version}, func() {}); !errors.Is(err, errVersion) {
		t.Fatal("stale prepared version reached setup", err)
	}
	if downloads.Load() != 1 || child(s.Receipt(true), "update_install_failure")["version"] != r.version {
		t.Fatal("lost original failure or downloaded an unrequested version")
	}
}
