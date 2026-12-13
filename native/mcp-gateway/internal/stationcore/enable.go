//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

// Older direct Web actions do not pass an execution lease. Reserve the board
// for this one job, without renewing or releasing any pre-existing owner.
func (j *job) acquireTemporaryLease() error {
	a := &j.admission
	if a.ClientID == "" {
		a.ClientID = randomID()
		j.r.client = a.ClientID
	}
	entry, e := j.s.registry.Lease(j.r.ctx, stationtask.LeaseRequest{Action: "claim", Serial: a.Serial, ConnectionID: a.ConnectionID, Actor: a.Actor, ClientID: a.ClientID, TTL: 300})
	if e != nil {
		return e
	}
	proof := entry.ExecutionLease
	if proof == nil {
		return stationtask.ErrRegistryLost
	}
	a.Proof = proof
	j.r.temporary = proof
	return nil
}
func (j *job) releaseTemporaryLease() {
	if !j.temporaryLease || j.admission.Proof == nil || j.s.registry.Lost() {
		return
	}
	a := j.admission
	// An unconfirmed command can still hold the board. That hold must survive
	// release and must be resolved via the original task.
	_, _ = j.s.registry.Lease(context.WithoutCancel(j.r.ctx), stationtask.LeaseRequest{Action: "release", Serial: a.Serial, Actor: a.Actor, ClientID: a.ClientID, Proof: a.Proof})
}

func (j *job) enableSSH() (err error) {
	a := j.target.a
	if !a.write.TryLock() {
		return problem(423, "serial input busy")
	}
	defer a.write.Unlock()
	const budget = 240 * time.Second
	defer a.begin(j.ctx, j.stop, j.kind, j.r.actor, budget)()
	c, e := j.console()
	if e != nil {
		return e
	}
	if e = c.ensure(); e != nil {
		return problem(502, "串口未进入可用 Shell，SSH 启用命令未执行")
	}
	var started float64
	var receipt object
	var observed bool
	result := object{"cleanup_confirmed": false}
	finish := func(state string) {
		receipt["state"], receipt["finished_at"], receipt["end_off"] = state, max(started, epoch()), a.stream.cursor()
	}
	defer func() {
		if receipt != nil && !observed && !j.s.registry.Lost() {
			finish("unconfirmed")
			if e := j.change("retain", result, ""); e != nil {
				err = e
			}
		}
	}()
	raw, e := c.run(stationshell.EnableSSH, budget, false, func() error {
		if err := c.guard(j.ctx); err != nil {
			return err
		}
		started = epoch()
		running := object{"state": "running", "started_at": started, "serial_window": object{"connection_id": a.id, "start_off": a.stream.cursor()}}
		result["ssh_enable_receipt"] = running
		if err := j.change("issue", result, ""); err != nil {
			return err
		}
		receipt = running
		return nil
	}, nil)
	if e != nil && receipt == nil {
		return e
	}
	var state string
	for line := range strings.SplitSeq(raw, "\n") {
		if service, ok := strings.CutPrefix(line, "SSHD="); ok {
			state = strings.TrimSpace(service)
		}
	}
	if e != nil || !stationtask.SSHEnableServiceState(state) {
		return problem(502, "SSH 服务状态回执未确认")
	}
	finish("exited")
	receipt["sshd"], result["cleanup_confirmed"] = state, true
	if e := j.change("update", result, "observed"); e != nil {
		return e
	}
	observed = true
	if state != "active" && state != "activating" {
		return problem(502, "sshd 未能启动: "+state)
	}
	return j.change("complete", result, "")
}
