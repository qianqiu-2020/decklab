//go:build arm64

package stationupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationowner"
)

func TestMacSubmit(t *testing.T) {
	// There is no activeMac in the Web process.
	h := newMacHarness(t)
	if err := h.prepare(); err != nil {
		t.Fatal(err)
	}
	current := macCopy{Slot: filepath.Base(h.root), Hash: digest([]byte("test bundle")), Version: "1.0.0"}
	if err := h.save(macState{Current: current}); err != nil {
		t.Fatal(err)
	}
	s := &Service{
		Platform: "darwin", Root: h.root, Base: h.base, Version: current.Version,
		macParent: os.Getppid, statusPath: filepath.Join(h.dir, "status.json"), cache: h.dir,
	}
	row := object{"pid": os.Getppid(), "agent_pid": os.Getpid() + 100, "sha256": current.Hash, "url": macFakeURL}
	if err := write(h.instance(), row); err != nil {
		t.Fatal(err)
	}
	s.MacSubmit = func(context.Context, string, bool) error { t.Fatal("forwarded stale request"); return nil }
	if s.Available() || !errors.Is(s.Prepare(t.Context(), "1.0.1"), ErrUnavailable) {
		t.Fatal("stale instance after supervisor exit")
	}
	lock, err := stationowner.AcquireFile(filepath.Join(h.dir, "running.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	s.MacSubmit = nil
	if s.Available() {
		t.Fatal("unmanaged Web")
	}
	for _, want := range []error{nil, ErrBusy, ErrUnavailable, ErrUnconfirmed} {
		calls := 0
		s.MacSubmit = func(ctx context.Context, version string, prepare bool) error {
			calls++
			if ctx != t.Context() || version != "1.0.1" || prepare != (calls == 1) {
				t.Fatal("invalid forwarding", version, prepare)
			}
			return want
		}
		if err := s.Prepare(t.Context(), "1.0.1"); !errors.Is(err, want) {
			t.Fatal("prepare", err)
		}
		if err := s.Request(t.Context(), "", "1.0.1"); !errors.Is(err, want) {
			t.Fatal("install", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if s.Request(ctx, "", "1.0.1") == nil || s.Request(t.Context(), "desktop", "1.0.1") == nil ||
			s.Prepare(t.Context(), "invalid") == nil || calls != 2 {
			t.Fatal("invalid, cancelled or repeated request", calls)
		}
	}
	s.macParent = os.Getpid
	if s.Available() {
		t.Fatal("unrelated supervisor")
	}
	s.macParent = os.Getppid
	s.Version = "1.0.1"
	if s.Available() {
		t.Fatal("unrelated version")
	}
	s.Version = "1.0.0"
	if !s.Available() {
		t.Fatal("managed Web unavailable")
	}
	row["sha256"] = digest([]byte("another bundle"))
	if err := write(h.instance(), row); err != nil {
		t.Fatal(err)
	}
	if s.Available() {
		t.Fatal("unrelated bundle")
	}
	row["sha256"] = current.Hash
	delete(row, "agent_pid")
	if err := write(h.instance(), row); err != nil {
		t.Fatal(err)
	}
	if s.Available() {
		t.Fatal("legacy combined process cannot supervise a Web worker")
	}
	row["agent_pid"] = os.Getpid() + 101
	if err := write(h.instance(), row); err != nil {
		t.Fatal(err)
	}
	s.setupErr = errOfflineMac
	if s.Available() {
		t.Fatal("offline bundle advertised online updates")
	}
}

func TestMacWorkers(t *testing.T) {
	h := newMacHarness(t)
	first := macFixture(t, "1.0.0", nil)
	second := macFixture(t, "1.0.1", nil)
	pid := os.Getpid() + 100
	h.agentPID.Store(int64(pid))
	h.commandOK(true, first, "install")
	status := h.expect("1.0.0", true)
	live, err := h.live(get(status, "manifest_sha256"))
	if err != nil || macAgentID(live) != pid {
		t.Fatal("wrong worker", live, err)
	}
	MacAgentPID(0)
	if got := h.statusRow(); got["running"] != nil || got["url"] != nil {
		t.Fatal("unconfirmed worker", got)
	}
	for _, args := range [][]string{{"service", "start"}, {"service", "stop"}, {"install"}, {"uninstall", "--yes"}} {
		if _, err := h.call(second, "", args...); !errors.Is(err, ErrUnconfirmed) {
			t.Fatal("changed service during Agent restart", args, err)
		}
	}
	if h.starts != 1 || h.stops != 0 || h.leases.Load() != 0 || New(h.root, h.base, "").AgentBlocked() {
		t.Fatal("worker loss triggered a restart or blocked the replacement")
	}
	MacAgentPID(pid + 1)
	if _, err := h.call(h.root, "", "service", "stop"); err == nil || h.stops != 0 {
		t.Fatal("accepted the previous Agent's idle reply")
	}
	h.agentPID.Store(int64(pid + 1))
	h.commandOK(true, second, "install")
	current := h.expect("1.0.1", true)
	// Worker recovery must not run finish or emit an installation receipt a second time.
	MacAgentPID(0)
	MacAgentPID(int(h.agentPID.Add(1)))
	recovered := h.expect("1.0.1", true)
	if recovered["previous_manifest_sha256"] != status["manifest_sha256"] ||
		child(current, "update_install_status")["updated"] != child(recovered, "update_install_status")["updated"] {
		t.Fatal("replayed a completed switch", recovered)
	}
	h.commandOK(false, h.root, "service", "stop")
	// A surviving worker can still own its socket after the supervisor exits.
	orphan, err := stationowner.AcquireFile(filepath.Join(h.base, "agent.sock.lock"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.call(h.root, "", "service", "start")
	orphan.Close()
	if !errors.Is(err, errMacRunning) || h.starts != 2 {
		t.Fatal("started a duplicate Agent", err)
	}
}

func TestMacWebReadyBeforeAgent(t *testing.T) {
	h := newMacHarness(t)
	h.commandOK(true, macFixture(t, "1.0.0", nil), "install")
	h.commandOK(false, h.root, "service", "stop")
	var stale func(string, string)
	err := h.run(t.Context(), func(ctx context.Context, ready func(string, string)) error {
		stale = ready
		MacAgentPID(0)
		ready(macFakeURL, filepath.Join(h.base, "decklab.sock"))
		if h.statusRow()["running"] != nil {
			t.Error("Web alone declared service ready")
		}
		MacAgentPID(os.Getpid() + 100)
		ready("", "")
		MacAgentPID(os.Getpid() + 101)
		if h.statusRow()["running"] != nil {
			t.Error("replacement Agent advertised a lost Web listener")
		}
		const replacement = "http://127.0.0.1:8899/"
		ready(replacement, filepath.Join(h.base, "live.sock"))
		if got := h.statusRow(); got["running"] != true || got["url"] != replacement {
			t.Error("new Web URL not published", got)
		}
		if row := readObject(h.instance(), 4096); row["collector"] != filepath.Join(h.base, "live.sock") {
			t.Error("published saved rather than active collector")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	stale(macFakeURL, "")
	MacAgentPID(0)
	if _, err := os.Stat(h.instance()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("late worker notification after shutdown", err)
	}
}

func TestMacLaunchState(t *testing.T) {
	h := newMacHarness(t)
	h.commandOK(true, macFixture(t, "1.0.0", nil), "install")
	h.commandOK(false, h.root, "service", "stop")
	for _, unknown := range []error{os.ErrPermission, os.ErrNotExist, context.DeadlineExceeded,
		&os.PathError{Op: "exec", Path: "missing", Err: os.ErrNotExist}} {
		h.launch = func(_ context.Context, args ...string) error {
			if args[0] != "print" {
				t.Fatal("mutated unknown service", args)
			}
			return unknown
		}
		for _, action := range []string{"start", "stop"} {
			if _, err := h.call(h.root, "", "service", action); !errors.Is(err, ErrUnconfirmed) {
				t.Fatal(action, err)
			}
		}
	}
	// A KeepAlive job may be present while there is no running process.
	polls, stops := 0, 0
	h.launch = func(_ context.Context, args ...string) error {
		switch args[0] {
		case "print":
			polls++
			if polls == 3 {
				return h.noJob
			}
		case "bootout":
			stops++
		default:
			t.Fatal("unexpected launch", args)
		}
		return nil
	}
	h.commandOK(false, h.root, "service", "stop")
	if polls != 3 || stops != 1 {
		t.Fatal("did not confirm job removal", polls, stops)
	}
	h.launch = func(_ context.Context, args ...string) error {
		if args[0] == "bootout" {
			stops++
		} else if stops > 1 {
			return os.ErrPermission
		}
		return nil
	}
	if _, err := h.call(h.root, "", "service", "stop"); !errors.Is(err, ErrUnconfirmed) || stops != 2 {
		t.Fatal("lost confirmation of job removal", stops, err)
	}
}
