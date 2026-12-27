//go:build decklab_registry_slice && (linux || darwin)

package stationweb

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationsettings"
)

func TestMacSettingsKeepRunningAgentOnRefusal(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "index.html"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	local := new(LocalAgent)
	configure := func(cfg *Config) {
		cfg.LocalAgent = local
		cfg.Settings = stationsettings.New(base, "web")
		if err := ConfigureAgent(cfg, AgentOptions{Base: base, Root: base}); err != nil {
			t.Fatal(err)
		}
	}
	worker := fixture(t, nil, configure)
	worker.cfg.Agent.worker = true
	local.server = worker
	web := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, object{"restarting": false})
	}, configure)
	defer web.CloseAgent()
	defer worker.CloseAgent()
	env := map[string]string{"BASE": base, "STATIC": base, "SOCKET": filepath.Join(base, "next.sock"), "HANDOFF": filepath.Join(base, "file")}
	plan := &stationsettings.Plan{Collector: true, Active: map[string]string{"BASE": base, "SOCKET": filepath.Join(base, "prior.sock")}, Environment: env, Phase: func(string) {}}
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
			w := httptest.NewRecorder()
			worker.agentPrivate(w, request("/api/device-agent", ""))
			if w.Code != 423 {
				t.Fatal("Agent admitted a new request during activation", w.Code)
			}
			call(t, web, bearer(request("/api/device-agent", ""), "test password only"), 423)
			if lost {
				return nil, errors.New("fixture disconnect")
			}
			w = httptest.NewRecorder()
			reply(w, 423, object{"blocker": "active-tasks"})
			return w.Result(), nil
		})
		err := web.prepareSettings(t.Context(), plan)
		web.cfg.Backend.transport = original
		var failure *stationsettings.Failure
		if !errors.As(err, &failure) || failure.Unknown != lost || posted != 1 || local.Restarting() || !worker.agentIdle() {
			t.Fatal("refusal did not restore the current Agent", err, posted)
		}
	}
}
