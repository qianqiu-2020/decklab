//go:build decklab_registry_slice

package stationwindows

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
)

const (
	receipt  = "station-processes.json"
	reload   = "station-web-reload.json"
	shutdown = "station-shutdown.json"
)

type record = map[string]any

var errStopFailed = errors.New("station child shutdown failed; inspect station-processes.json")

func read(base, name string) record {
	raw, e := stationowner.ReadPrivate(filepath.Join(base, name), 64<<10)
	if e != nil {
		return nil
	}
	value, e := strictjson.Decode(raw)
	if e != nil {
		return nil
	}
	m, _ := value.(record)
	return m
}
func write(base, name string, m record) error {
	return writeRecord(context.Background(), base, name, m)
}
func writeRecord(ctx context.Context, base, name string, m record) error {
	b, e := json.Marshal(m)
	if e != nil {
		return e
	}
	path := filepath.Join(base, name)
	// A Windows reader can briefly prevent replacing the previous record.
	// Retry only a failed rename, with the original bytes and request ID.
	// Never retry publication after a successful or ambiguous submission.
	for attempt := 0; ; attempt++ {
		e = stationowner.ReplacePrivate(path, b, ctx.Err)
		if e == nil || attempt == 4 || !recordBusy(path, e) {
			return e
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
		if name != receipt && read(base, receipt)["run_id"] != m["run_id"] {
			return e
		}
	}
}

// Journal records process identity and progress, never bootstrap material.
// Only the lock-owning supervisor updates this file.
type Journal struct {
	base, run string
	current   record
}

func (b Bootstrap) Begin(base string, pid int, compatibility any) (*Journal, error) {
	j := &Journal{base, b.RunID, record{"run_id": b.RunID, "supervisor_pid": pid, "state": "starting", "bind": b.Bind,
		"web_port": b.Port, "backend_port": b.Backend.Port, "agent_port": b.Agent.Port, "web_compatibility": compatibility}}
	return j, j.Publish(nil)
}
func (j *Journal) Publish(fields record) error {
	maps.Copy(j.current, fields)
	return write(j.base, receipt, j.current)
}

// A stale file must never shut down a newly started worker. In particular
// the reload message may select only verified assets, never a file path.
func (j *Journal) pending(file, field string) string {
	m := read(j.base, file)
	id, _ := m["id"].(string)
	if m["run_id"] != j.run || !validID(id) || j.current[field] == id {
		return ""
	}
	if file == reload && (m["selection"] != true || len(m) != 3) {
		return ""
	}
	return id
}
func (j *Journal) Shutdown() string { return j.pending(shutdown, "shutdown_id") }
func (j *Journal) Reload() string   { return j.pending(reload, "reload_id") }
func Stop(ctx context.Context, base string) error {
	_, e := request(ctx, base, shutdown)
	return e
}
func Reload(ctx context.Context, base string) (map[string]any, error) {
	return request(ctx, base, reload)
}
func request(ctx context.Context, base, file string) (record, error) {
	op, timeout := "shutdown", 40*time.Second
	if file == reload {
		op, timeout = "reload", 45*time.Second
	}
	lock, e := stationowner.Acquire(filepath.Join(base, ".station-"+op))
	if e != nil {
		return nil, e
	}
	defer lock.Close()
	current := read(base, receipt)
	if current["state"] == "stopped" && file == shutdown {
		return current, nil
	}
	run, _ := current["run_id"].(string)
	pid, _ := current["backend_pid"].(json.Number)
	n, _ := pid.Int64()
	if !validID(run) || n <= 0 || (current["state"] != "running" && current["state"] != "web-exited") {
		return nil, errors.New("no ready split station")
	}
	id := random(16)
	m := record{"id": id, "run_id": run}
	if file == reload {
		m["selection"] = true
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if e = writeRecord(ctx, base, file, m); e != nil {
		return nil, e
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, errors.New("station request has not been confirmed; inspect station-processes.json")
		case <-tick.C:
		}
		current = read(base, receipt)
		if current == nil {
			continue
		}
		if current["run_id"] != run {
			return nil, errors.New("station was replaced during request")
		}
		if file == reload && current["state"] == "stopped" {
			return nil, errors.New("station stopped during Web reload")
		}
		if current[op+"_id"] != id {
			continue
		}
		if file == reload {
			if current["reload_result"] == "applied" {
				return current, nil
			}
			return nil, errors.New("staged Web did not start; inspect station-processes.json")
		}
		if current["shutdown_result"] == "denied" {
			return nil, errors.New("采集器拒绝停止，请检查任务及设备占用状态")
		}
		if current["state"] == "stop-failed" {
			return nil, errStopFailed
		}
		if current["state"] == "stopped" && current["shutdown_result"] == "accepted" {
			return current, nil
		}
	}
}

// ConfirmParent rejects accidental direct launches and delayed bootstrap
// messages from another supervisor generation.
func (b Bootstrap) ConfirmParent(base string, parentPID int) bool {
	m := read(base, receipt)
	pid, _ := m["supervisor_pid"].(json.Number)
	n, e := pid.Int64()
	if e != nil || parentPID <= 0 || n != int64(parentPID) || m["run_id"] != b.RunID {
		return false
	}
	switch m["state"] {
	case "starting", "running", "backend-restarting", "web-exited":
		return true
	}
	return false
}
