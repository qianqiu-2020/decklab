//go:build arm64

package stationupdate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Start with a loopback TLS channel. Going through Request/Prepare exercises
// the same detached worker used by an owner in the local Web application.
func TestMacOnline(t *testing.T) {
	h := newMacHarness(t)
	const (
		base    = "/repository/test/releases"
		name    = "decklab-1.0.1-macos-arm64-complete.zip"
		version = "1.0.1"
	)
	var bytes []byte
	var downloads atomic.Int64
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case base + "/latest.json":
			json.NewEncoder(w).Encode(object{"schema": 1, "edition": "internal", "version": version, "packages": object{"darwin": object{
				"name": name, "size": len(bytes), "sha256": digest(bytes),
			}}})
		case base + "/v" + version + "/" + name:
			downloads.Add(1)
			select {
			case <-release:
				w.Write(bytes)
			case <-r.Context().Done():
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	channel := func(root string) { macTestChannel(t, root, server.URL+base, server.Certificate().Raw) }
	first := macTeamFixture(t, "1.0.0", channel)
	second := macTeamFixture(t, version, channel)
	bytes = macZip(t, second)
	portable := New(first, h.base, "")
	if portable.Available() {
		t.Fatal("portable installer available")
	}
	h.agentPID.Store(int64(os.Getpid() + 100))
	h.commandOK(true, first, "install")
	s := New(h.root, h.base, "")
	if !s.Available() || portable.Available() {
		t.Fatal("managed update unavailable or crossed roots")
	}
	if _, err := s.Check(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if err := s.Request(t.Context(), "desktop", version); !errors.Is(err, errComponent) {
		t.Fatal("desktop install", err)
	}
	await := func(state string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			receipt := s.Receipt(true)
			result := get(child(receipt, "update_install_status"), "state")
			if child(receipt, "update_install_failure") != nil {
				result = "failed"
			}
			if result == state {
				lock, err := h.lock()
				if err == nil {
					lock.Close()
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("expected", state, "got", receipt)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	// A managed Web child only relays the request. Its context may go
	// away immediately after the supervisor accepts the operation.
	web := New(h.root, h.base, "")
	web.macParent = os.Getpid // The fixture runs both roles in this process.
	web.MacSubmit = func(ctx context.Context, v string, prepare bool) error {
		if prepare {
			return s.Prepare(ctx, v)
		}
		return s.Request(ctx, "", v)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := web.Prepare(ctx, version); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel() // Lost browser response. The accepted operation must continue.
	if got := child(s.Receipt(true), "update_install_status")["state"]; got != "preparing" {
		t.Fatal("lost request", got)
	}
	if err := web.Request(t.Context(), "", version); !errors.Is(err, errBusy) {
		t.Fatal("duplicate accepted", err)
	}
	close(release)
	await("prepared")
	path := filepath.Join(s.cache, blobPrefix+digest(bytes))
	if downloads.Load() != 1 || h.stops != 0 || h.leases.Load() != 0 {
		t.Fatal("preparation cut over", downloads.Load())
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Request(t.Context(), "", version); err != nil {
		t.Fatal(err)
	}
	await("failed")
	if h.leases.Load() != 0 {
		t.Fatal("changed cache requested a stop")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	prepareCtx, finish := context.WithTimeout(t.Context(), 6*time.Second)
	defer finish()
	addr, open, err := h.command(prepareCtx, h.root, []string{"update", "--prepare", version}, strings.NewReader(""), &output)
	want := `"$HOME/Applications/DeckLab Station/decklab" update ` + version
	if err != nil || addr != "" || open || !strings.HasSuffix(strings.TrimSpace(output.String()), "\n"+want) {
		t.Fatalf("prepare update %q, open %v, instructions %q: %v", addr, open, output.String(), err)
	}
	// Concurrent Web turns must block both a CLI switch and an accepted
	// background install before either can request a lease or stop Web.
	left, err := web.HoldWebCaseTurn()
	if err != nil || left == nil {
		t.Fatal("first Web turn", err)
	}
	right, err := web.HoldWebCaseTurn()
	if err != nil || right == nil || s.AgentBlocked() {
		t.Fatal("second Web turn", err)
	}
	if _, err = h.call(second, "", "install"); !errors.Is(err, errBusy) {
		t.Fatal("installed over Web turns", err)
	}
	left()
	if err = web.Request(t.Context(), "", version); err != nil {
		t.Fatal(err)
	}
	await("failed")
	if h.leases.Load() != 0 || h.stops != 0 || s.AgentBlocked() {
		t.Fatal("interrupted remaining turn", h.leases.Load(), h.stops)
	}
	h.expect("1.0.0", true)
	right()
	h.agentBusy.Store(true)
	if err := s.Request(t.Context(), "", version); err != nil {
		t.Fatal(err)
	}
	await("failed")
	h.expect("1.0.0", true)
	h.agentBusy.Store(false)
	h.loseAgent.Store(true)
	if err := web.Request(t.Context(), "", version); err != nil {
		t.Fatal(err)
	}
	await("failed")
	if s.Available() || web.Available() || s.AgentBlocked() || h.statusRow()["running"] != nil {
		t.Fatal("worker loss must freeze updates without leaving a stale installation")
	}
	if err := web.Request(t.Context(), "", version); !errors.Is(err, ErrUnavailable) {
		t.Fatal("accepted update without a worker", err)
	}
	offer := func(want bool) {
		t.Helper()
		info, err := web.Check(t.Context(), web.Available())
		if err != nil || info["available"] != true || info["local_install"] != want || (info["local_prepare"] == true) != want {
			t.Fatal("unexpected update controls", info, err)
		}
	}
	offer(false)
	MacAgentPID(int(h.agentPID.Add(1)))
	offer(true)
	if err := web.Request(t.Context(), "", version); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.done:
		if h.runErr != nil {
			t.Fatal(h.runErr)
		}
		h.cancel = nil
	case <-time.After(5 * time.Second):
		t.Fatal("did not return after self-update", s.Receipt(true))
	}
	if s.Available() || web.Available() {
		t.Fatal("old process can still install")
	}
	state := h.expect("1.0.0", false)
	if state["pending_version"] != version || child(state, "update_install_status")["state"] != "installing" {
		t.Fatal(state)
	}
	if _, err := h.call(h.root, "", "update", version); !errors.Is(err, errMacPending) {
		t.Fatal("double apply", err)
	}
	// launchd's KeepAlive would start the new process after the old one exits.
	h.commandOK(true, h.root, "service", "start")
	current := h.expect(version, true)
	receipt := child(current, "update_install_status")
	if receipt["state"] != "installed" || receipt["previous_version"] != "1.0.0" || downloads.Load() != 2 {
		t.Fatal(receipt, downloads.Load())
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("stale cache file", err)
	}
	h.commandOK(false, h.root, "uninstall", "--yes")
}
