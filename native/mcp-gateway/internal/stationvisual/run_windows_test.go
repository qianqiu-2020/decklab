//go:build decklab_registry_slice

package stationvisual

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The two services have independent locks, as in a Web and Agent process.
// Windows enforces sharing between handles even in the same process.
func runForPublication(t *testing.T) (*registration, *Service, string) {
	t.Helper()
	base := t.TempDir()
	agent, web := new(Service), new(Service)
	agent.Init(base, base, false)
	web.Init(base, base, true)
	id := uid()
	agent.active[id] = "demo"
	record := Object{"run_id": id, "state": "running", "principal": "web", "board": Object{"serial": "demo"}}
	r := &registration{service: agent, record: record}
	if err := r.checkpoint(); err != nil {
		t.Fatal(err)
	}
	r.record["lease_released"] = true
	return r, web, filepath.Join(web.runs, id, "run.json")
}

func checkPublication(t *testing.T, web *Service, id string, previous Object) {
	t.Helper()
	if previous["run_id"] != id || previous["state"] != "running" || previous["lease_released"] != nil {
		t.Fatal("reader did not retain its original run snapshot")
	}
	current, err := web.Status(id, "web", "demo")
	if err != nil || current["run_id"] != id || current["state"] != "completed" || current["lease_released"] != true {
		t.Fatalf("final run or lease release missing: %v", err)
	}
}

type publishAtDecode struct {
	run      *registration
	previous Object
}

func (d *publishAtDecode) UnmarshalJSON(b []byte) error {
	if err := d.run.finish(); err != nil {
		return err
	}
	return json.Unmarshal(b, &d.previous)
}

func TestRunPublicationDuringDecode(t *testing.T) {
	run, web, path := runForPublication(t)
	reader := publishAtDecode{run: run}
	if err := readJSON(path, 64<<20, &reader); err != nil {
		t.Fatal(err)
	}
	checkPublication(t, web, str(run.record, "run_id"), reader.previous)
}

func TestRunPublicationBlocked(t *testing.T) {
	run, _, path := runForPublication(t)
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	err = run.finish()
	file.Close()
	if err == nil {
		t.Fatal("published despite a persistent reader")
	}
	status, err := run.service.Status(str(run.record, "run_id"), "web", "demo")
	if err != nil || status["state"] != "interrupted" || status["lease_released"] == true {
		t.Fatal("failed publication claimed a completed run or release", err)
	}
}
