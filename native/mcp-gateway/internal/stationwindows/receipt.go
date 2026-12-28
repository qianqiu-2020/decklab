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
	receipt        = stationowner.ProcessReceipt
	shutdown       = "station-shutdown.json"
	shutdownDenied = "无法确认工位空闲，请检查任务、设备占用、终端、桌面和设备助手"
)

type record = map[string]any

var errStopFailed = errors.New("station child shutdown failed; inspect station-processes.json")

func read(base, name string) record {
	return parseRecord(stationowner.ReadPrivate(filepath.Join(base, name), 64<<10))
}
func parseRecord(raw []byte, e error) record {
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
	return stationowner.ReplaceRecord(ctx, filepath.Join(base, name), b, func() bool {
		return name == receipt || read(base, receipt)["run_id"] == m["run_id"]
	})
}

// Journal records process identity and progress, never bootstrap material.
// Only the lock-owning supervisor updates this file.
type Journal struct {
	base, run string
	current   record
}

func (b Bootstrap) Begin(base string, pid int) (*Journal, error) {
	j := &Journal{base, b.RunID, record{"run_id": b.RunID, "supervisor_pid": pid, "state": "starting", "bind": b.Bind,
		"web_port": b.Port, "backend_port": b.Backend.Port, "agent_port": b.Agent.Port}}
	return j, j.Publish(nil)
}
func (j *Journal) Publish(fields record) error {
	maps.Copy(j.current, fields)
	return write(j.base, receipt, j.current)
}

// A stale file must never shut down a newly started worker.
func (j *Journal) Shutdown() string {
	m := read(j.base, shutdown)
	id, _ := m["id"].(string)
	if m["run_id"] != j.run || !validID(id) || j.current["shutdown_id"] == id {
		return ""
	}
	return id
}

func Stop(ctx context.Context, base string) error {
	return stopRun(ctx, base, "")
}

// A tray confirmation belongs to the generation whose status was shown.
// Do not stop a replacement if the data directory moved or we lost ownership
// while the operator was reading the confirmation.
func (b Bootstrap) Stop(ctx context.Context, base string) error {
	if !validID(b.RunID) {
		return errors.New("invalid station generation")
	}
	return stopRun(ctx, base, b.RunID)
}

func stopRun(ctx context.Context, base, expected string) error {
	lock, e := stationowner.Acquire(filepath.Join(base, ".station-shutdown"))
	if e != nil {
		return e
	}
	defer lock.Close()
	current := parseRecord(stationowner.ReadProcessReceipt(ctx, base))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if expected != "" && current["run_id"] != expected {
		return errors.New("station was replaced before request")
	}
	if current["state"] == "stopped" {
		return nil
	}
	run, _ := current["run_id"].(string)
	pid, _ := current["backend_pid"].(json.Number)
	n, _ := pid.Int64()
	if !validID(run) || n <= 0 || (current["state"] != "running" && current["state"] != "web-exited") {
		return errors.New("no ready local station")
	}
	id := random(16)
	m := record{"id": id, "run_id": run}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e = writeRecord(ctx, base, shutdown, m); e != nil {
		return e
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return errors.New("station request has not been confirmed; inspect station-processes.json")
		case <-tick.C:
		}
		current = read(base, receipt)
		if current == nil {
			continue
		}
		if current["run_id"] != run {
			return errors.New("station was replaced during request")
		}
		if current["shutdown_id"] != id {
			continue
		}
		if current["shutdown_result"] == "denied" {
			return errors.New(shutdownDenied)
		}
		if current["state"] == "stop-failed" {
			return errStopFailed
		}
		if current["state"] == "stopped" && current["shutdown_result"] == "accepted" {
			return nil
		}
	}
}

// Status reads the actual Web listener instead of the command line. Setup,
// saved settings and a restarted Web worker may all change the address.
func (b Bootstrap) Status(base string) (string, Ready) {
	m := parseRecord(stationowner.ReadProcessReceipt(context.Background(), base))
	if !validID(b.RunID) || m["run_id"] != b.RunID {
		return "", Ready{}
	}
	state, _ := m["state"].(string)
	if state != "running" {
		return state, Ready{}
	}
	bind, _ := m["bind"].(string)
	port, _ := m["web_port"].(json.Number)
	n, _ := port.Int64()
	pid, _ := m["web_pid"].(json.Number)
	p, _ := pid.Int64()
	if p <= 0 || n <= 0 || n > 65535 {
		return "", Ready{}
	}
	return state, Ready{PID: int(p), Bind: bind, Port: int(n)}
}

// ConfirmParent rejects accidental direct launches and delayed bootstrap
// messages from another supervisor generation.
func (b Bootstrap) ConfirmParent(base string, parentPID int) bool {
	m := parseRecord(stationowner.ReadProcessReceipt(context.Background(), base))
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
