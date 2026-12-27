//go:build decklab_registry_slice && (linux || darwin)

package stationweb

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationvisual"
)

func TestMacSettingsKeepRunningAgentOnRefusal(t *testing.T) {
	for _, mode := range []string{"shared", "peer"} {
		t.Run(mode, func(t *testing.T) { checkMacAgentRefusal(t, mode == "peer") })
	}
}

func macAgentSettings(t *testing.T, peer bool) (*Server, *Server, *stationsettings.Plan) {
	t.Helper()
	// Leave room for the Unix socket name under macOS TMPDIR.
	base, err := os.MkdirTemp("", "ah-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if err := os.WriteFile(filepath.Join(base, "index.html"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	local := new(LocalAgent)
	o := AgentOptions{Base: base, Root: base}
	if peer {
		o.Socket = filepath.Join(base, "a.sock")
		local = NewPeerAgent(o.Socket)
	}
	configure := func(cfg *Config) {
		cfg.LocalAgent = local
		cfg.Settings = stationsettings.New(base, "web")
		if err := ConfigureAgent(cfg, o); err != nil {
			t.Fatal(err)
		}
	}
	web := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/settings-health" {
			t.Error("unexpected collector request", r.URL.Path)
		}
		reply(w, 200, object{"restarting": false, "revision": "next"})
	}, configure)
	t.Cleanup(web.CloseAgent)
	if peer {
		local = new(LocalAgent)
		startPrivateAgentWith(t, web, o, local)
	} else {
		local.server = fixture(t, nil, configure)
		local.server.cfg.Agent.worker = true
		t.Cleanup(local.server.CloseAgent)
	}
	env := map[string]string{"BASE": base, "STATIC": base, "SOCKET": filepath.Join(base, "next.sock"), "HANDOFF": filepath.Join(base, "file")}
	plan := &stationsettings.Plan{Collector: true, Revision: "next", Active: map[string]string{"BASE": base, "SOCKET": filepath.Join(base, "prior.sock")}, Environment: env, Phase: func(string) {}}
	return web, local.server, plan
}

func waitMacAgentIdle(t *testing.T, worker *Server) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !worker.agentIdle() {
		if time.Now().After(deadline) {
			t.Fatal("worker did not reopen admission")
		}
		time.Sleep(time.Millisecond)
	}
}

func checkMacAgentRefusal(t *testing.T, peer bool) {
	web, worker, plan := macAgentSettings(t, peer)
	local := web.cfg.LocalAgent
	for _, active := range []*Server{web, worker} {
		active.agentRequests.RLock()
		err := web.prepareSettings(t.Context(), plan)
		active.agentRequests.RUnlock()
		var failure *stationsettings.Failure
		if !errors.As(err, &failure) || failure.Status != 423 || failure.Blocker != "active-api" || local.Restarting() {
			t.Fatal("configuration must not interrupt an active request", err)
		}
	}
	// The admission hold starts before the collector is asked to restart.
	// Refusal or a lost reply must release it without repeating the request.
	for _, lost := range []bool{false, true} {
		posted := 0
		original := web.cfg.Backend.transport
		web.cfg.Backend.transport = backendFn(func(r *http.Request) (*http.Response, error) {
			if r.Method != "POST" {
				return original.RoundTrip(r)
			}
			posted++
			if !local.Restarting() || worker.agentIdle() {
				t.Fatal("admission reopened too early")
			}
			for _, path := range []string{"/api/device-agent", "/api/visual-case-run"} {
				w := httptest.NewRecorder()
				worker.agentPrivate(w, request(path, "{}"))
				if w.Code != 423 {
					t.Fatal("Agent admitted a new request during activation", w.Code)
				}
				call(t, web, bearer(request(path, "{}"), "test password only"), 423)
			}
			if lost {
				return nil, errors.New("fixture disconnect")
			}
			w := httptest.NewRecorder()
			reply(w, 423, object{"blocker": "active-tasks"})
			return w.Result(), nil
		})
		err := web.prepareSettings(t.Context(), plan)
		web.cfg.Backend.transport = original
		var failure *stationsettings.Failure
		if !errors.As(err, &failure) || failure.Unknown != lost || posted != 1 || local.Restarting() {
			t.Fatal("refusal did not restore the current Agent", err, posted)
		}
		waitMacAgentIdle(t, worker)
	}
}

func TestMacSettingsHoldThroughCollectorSwitch(t *testing.T) {
	web, worker, plan := macAgentSettings(t, true)
	plan.Environment["BASE"] = t.TempDir()
	plan.Environment["SOCKET"] = plan.Active["SOCKET"]
	local := web.cfg.LocalAgent
	original := web.cfg.Backend.transport
	posted := 0
	web.cfg.Backend.transport = backendFn(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" {
			return original.RoundTrip(r)
		}
		posted++
		w := httptest.NewRecorder()
		reply(w, 202, object{"ok": true, "state": "restarting"})
		return w.Result(), nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	err := web.prepareSettings(ctx, plan)
	cancel() // End of the browser request must not reopen either server.
	if err != nil || plan.Wait == nil || posted != 1 {
		t.Fatal("collector did not accept the switch", err, posted)
	}
	if err = plan.Wait(); err != nil || !local.Restarting() || !worker.cfg.LocalAgent.Restarting() {
		t.Fatal("activation released admission before Web exit", err)
	}
	if local.hold(web) || NewPeerAgent(web.cfg.Agent.Socket).hold(web) || worker.agentIdle() {
		t.Fatal("duplicate hold replaced or released the first hold")
	}
	// The peer must also reopen if Web disappears without a release RPC.
	local.peer.close()
	waitMacAgentIdle(t, worker)
}

func TestMacSettingsHoldDetachedVisual(t *testing.T) {
	web, worker, plan := macAgentSettings(t, true)
	data := []byte(`{"gui_checks":[{"id":"UI","title":"Read","steps":"Observe","assertion":"Visible","session":"desktop","desktop":"observe"}]}`)
	if e := os.WriteFile(filepath.Join(worker.cfg.Agent.Base, "visual-cases.json"), data, 0600); e != nil {
		t.Fatal(e)
	}
	service := worker.visualService()
	catalogue, err := service.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	started, done := make(chan struct{}), make(chan struct{})
	defer func() { close(done); waitMacAgentIdle(t, worker) }()
	board := object{"key": "demo", "serial": "BOARD", "connection_id": "current"}
	run := object{"revision": catalogue["revision"], "run_id": "11111111111111111111111111111111", "stage": "desktop", "case_id": "UI"}
	_, err = service.Start(run, "web", board, false, nil, func(context.Context) (*stationvisual.Model, error) {
		close(started)
		<-done
		return nil, context.Canceled
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("mock visual worker did not start")
	}
	var failure *stationsettings.Failure
	if err = web.prepareSettings(t.Context(), plan); !errors.As(err, &failure) || failure.Status != 423 || web.cfg.LocalAgent.Restarting() {
		t.Fatal("detached visual worker did not block restart", err)
	}
}

func TestMacSettingsPeerPrivateOnly(t *testing.T) {
	web, worker, _ := macAgentSettings(t, true)
	if agentPath(agentHoldPath) {
		t.Fatal("private hold exposed to the Web proxy")
	}
	empty := NewPeerAgent("")
	empty.server = worker // A peer must never fall back to a stale local worker.
	if empty.hold(web) || NewPeerAgent(web.cfg.Agent.Socket+".other").hold(web) {
		t.Fatal("held an unconfigured or unrelated worker")
	}
	for _, missing := range []string{"owner", "unix", "nonce", "worker", "local", "ambiguous"} {
		t.Run(missing, func(t *testing.T) {
			s := &Server{cfg: worker.cfg}
			s.cfg.LocalAgent = &LocalAgent{server: s}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, agentHoldPath, nil)
			r.Header.Set(runnerOwner, "1")
			r.Header.Set(agentHoldHeader, "challenge")
			switch missing {
			case "owner":
				r.Header.Del(runnerOwner)
			case "unix":
				s.cfg.Agent.Socket = ""
			case "nonce":
				r.Header.Del(agentHoldHeader)
			case "worker":
				s.cfg.Agent.worker = false
			case "local":
				s.cfg.LocalAgent = nil
			case "ambiguous":
				r.Header.Set(runnerMember, "other")
			}
			w := httptest.NewRecorder()
			s.agentPrivate(w, r)
			if w.Code != 403 {
				t.Fatal("accepted invalid private hold", w.Code)
			}
		})
	}
}

func TestMacSettingsPeerUnconfirmed(t *testing.T) {
	web, _, plan := macAgentSettings(t, true)
	for _, mode := range []string{"old", "stale", "finite", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				web.cfg.Agent.link.transport = backendFn(func(r *http.Request) (*http.Response, error) {
					if !web.agentRequests.TryLock() {
						t.Fatal("held entry lock while waiting on worker")
					}
					web.agentRequests.Unlock()
					if mode == "timeout" {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					w := httptest.NewRecorder()
					switch mode {
					case "old":
						reply(w, 200, object{"idle": true})
					case "stale":
						w.Header().Set(agentHoldHeader, "held:other")
					case "finite":
						w.Header().Set(agentHoldHeader, "held:"+r.Header.Get(agentHoldHeader))
						w.Header().Set("Content-Length", "0")
					}
					return w.Result(), nil
				})
				var failure *stationsettings.Failure
				if err := web.prepareSettings(t.Context(), plan); !errors.As(err, &failure) || failure.Status != 423 || web.cfg.LocalAgent.Restarting() {
					t.Fatal("unconfirmed hold reached collector activation", err)
				}
			})
		})
	}
}
