//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"os/exec"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationapi"
)

// The child process trusts only the loopback test CA, independent of the
// system roots already cached by the parent suite.
func TestProjectCatalogueRoundTrip(t *testing.T) {
	if os.Getenv("DECKLAB_TEST_CATALOGUE_CHILD") == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProjectCatalogueRoundTrip$", "-test.timeout=1m")
		cmd.Env = append(os.Environ(), "DECKLAB_TEST_CATALOGUE_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	f := apiStation(t, false)
	f.s.mu.Lock()
	f.a.board.info["model"] = "SpacemiT K3 CoM260 IFX"
	f.s.mu.Unlock()
	var calls atomic.Int32
	cfg := planSimulation{mode: "catalogue", batch: func(name string, args object) any {
		calls.Add(1)
		if name != "listCases" || args["project"] == nil || args["caseName"] != "Example" {
			t.Errorf("unexpected operation %s %#v", name, args)
		}
		return object{"pageNo": 1, "total": 1, "list": []object{{"caseId": 12, "caseCode": "EXAMPLE_0001", "caseName": "Example"}}}
	}}
	api := cfg.connect(t, f)
	board := stationapi.Attachment{Key: f.a.key(), Connection: f.a.id, Serial: f.a.serial()}
	for _, test := range []struct {
		a               stationapi.Attachment
		requested, want string
	}{
		{stationapi.Attachment{}, "", "K1"},
		{board, "", "K3"},
		{board, "K1", "K1"},
		{stationapi.Attachment{}, "K3", "K3"},
	} {
		args := object{"name": "Example", "page": 1}
		if test.a.Connection != "" {
			args["connection_id"] = test.a.Connection
			args["device"] = test.a.Key
		}
		if test.requested != "" {
			args["project"] = test.requested
		}
		got, err := api.Case(t.Context(), test.a, "list_team_test_cases", args)
		if err != nil || got["project"] != test.want || len(got["projects"].([]any)) != 2 {
			t.Fatalf("response %v err=%v", got, err)
		}
	}
	for _, q := range []object{
		{"view": "plans", "project": "K3"},
		{"view": "cases", "project": "removed"},
		{"view": "cases", "project": "bad code"},
		{"view": "authoring", "action": "options", "project": "K1"},
	} {
		if _, err := api.Get(t.Context(), stationapi.Attachment{}, "/api/team-test-cases", q); err == nil {
			t.Error("unexpected success", q)
		}
	}
	if calls.Load() != 4 || cfg.starts.Load()+cfg.creates.Load() != 0 {
		t.Error("unexpected dispatch", calls.Load())
	}
}
