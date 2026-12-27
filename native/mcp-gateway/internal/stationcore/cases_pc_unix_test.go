//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtitanx"
)

const (
	pcTestRun    = "19e11fc5-063b-4daa-a7a3-1af568b353b5"
	pcTestVerify = "009b34ee-cb60-4bf9-8d76-fa593ec4b1fd"
	pcTestScript = "#!/bin/sh\n# @case.target pc\necho '##CASE_RESULT##'\n"
)

func pcSubmission() (object, object, object) {
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(pcTestScript)))
	body := object{"action": "submit_script", "target": "pc", "case_code": "PC_1", "device_code": "pc-example:1", "board_sn": "BOARD-1", "script": strings.TrimSuffix(pcTestScript, "\n")}
	accepted := object{"accepted": true, "verify_id": pcTestVerify, "content_sha": sum, "case_code": "PC_1", "status": "queued"}
	request := object{"device_code": "pc-example:1", "serial": "BOARD-1", "job_id": pcTestVerify, "run_id": pcTestRun,
		"round": 1, "runner": "adb", "case_code": "PC_1", "script_sha256": sum}
	return body, accepted, request
}

func TestPCApprovalConcurrentSubmissionAndRedemption(t *testing.T) {
	site, err := stationcases.NewPersonal("https://example.test", "example-mcp")
	if err != nil {
		t.Fatal(err)
	}
	var approvals pcApprovals
	body, receipt, d := pcSubmission()
	after, finish := approvals.submitting(site, body, nil)
	defer finish()
	found := make(chan *pcApproval, 1)
	go func() { found <- approvals.lookup(t.Context(), d, pcTestVerify, false) }()
	select {
	case <-found:
		t.Fatal("callback raced past the pending submission")
	case <-time.After(20 * time.Millisecond):
	}
	after(receipt)
	p := <-found
	if p == nil || p.script != pcTestScript {
		t.Fatal("missing accepted script")
	}
	defer approvals.remove(p)
	for field, wrong := range (object{"serial": "BOARD-2", "case_code": "PC_2", "device_code": "pc-example:2", "script_sha256": strings.Repeat("a", 64)}) {
		other := maps.Clone(d)
		other[field] = wrong
		if approvals.lookup(t.Context(), other, pcTestVerify, false) != nil {
			t.Fatalf("accepted changed %s", field)
		}
	}
	var attempts sync.WaitGroup
	var wins atomic.Int32
	for range 12 {
		attempts.Go(func() {
			if _, err := approvals.redeem(p, 1, pcTestRun); err == nil {
				wins.Add(1)
			}
		})
	}
	attempts.Wait()
	if wins.Load() != 1 || approvals.lookup(t.Context(), d, pcTestVerify, false) != nil {
		t.Fatal("verification approval reused")
	}
	for _, mismatch := range []object{nil, {"accepted": true, "case_code": "PC_1", "content_sha": "bad", "verify_id": pcTestVerify}} {
		callback, end := approvals.submitting(site, body, nil)
		if mismatch != nil {
			callback(mismatch)
		}
		end()
		if approvals.lookup(t.Context(), d, pcTestVerify, false) != nil {
			t.Fatal("unconfirmed submission granted execution")
		}
	}
}

func TestPCPlanOneAuthorizationPerRound(t *testing.T) {
	for id, want := range map[string]bool{"15_1234567890123456": true, "15": true, "15_wrong": false, "15_1_2": false, pcTestVerify: false} {
		if pcJob.MatchString(id) != want {
			t.Fatalf("unexpected plan job format %q", id)
		}
	}
	site, _ := stationcases.NewPersonal("https://example.test", "example-mcp")
	_, _, d := pcSubmission()
	var approvals pcApprovals
	p := &pcApproval{platform: site, serial: "BOARD-1", device: "pc-example:1", code: "PC_1", digest: text(d, "script_sha256"), script: pcTestScript, ref: "31", plan: 15, rounds: 2}
	if err := approvals.add(p); err != nil {
		t.Fatal(err)
	}
	if approvals.lookup(t.Context(), d, "31", true) != p || approvals.lookup(t.Context(), d, "31", false) != nil {
		t.Fatal("plan and verification confused")
	}
	for _, trial := range []struct {
		round int
		run   string
		ok    bool
	}{
		{0, pcTestRun, false}, {3, pcTestRun, false}, {1, pcTestRun, true}, {1, pcTestVerify, false}, {2, pcTestRun, false}, {2, pcTestVerify, true},
	} {
		_, err := approvals.redeem(p, trial.round, trial.run)
		if trial.ok != (err == nil) {
			t.Errorf("round %d, unexpected outcome %v", trial.round, err)
		}
	}
	if approvals.lookup(t.Context(), d, "31", true) != nil {
		t.Fatal("retained a completed plan")
	}
	p.ref = "32"
	if err := approvals.add(p); err != nil {
		t.Fatal(err)
	}
	approvals.remove(p)
	if _, err := approvals.redeem(p, 1, pcTestRun); err == nil {
		t.Fatal("cancelled plan still usable")
	}
}

func pcWorkerFixture(t *testing.T) (*apiFixture, stationaccess.Grant, stationaccess.Grant, func(stationaccess.Grant, string, object, bool) object) {
	t.Helper()
	f := apiStation(t, false)
	st := stationtitanx.Station{Workbench: f.s.config.workbench}
	ctx := t.Context()
	profile := object{"mode": "personal", "slots": object{"1": "BOARD-1"}, "api_url": "https://example.test", "node_id": "pc-example",
		"agent_key": "example-node", "mcp_token": "example-mcp", "broker": "ssl://broker.example.test:8883"}
	raw, _ := json.Marshal(profile)
	if err := os.MkdirAll(st.GUI, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.PersonalPath(), raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := st.Read()
	if err != nil {
		t.Fatal(err)
	}
	if active, err := st.Prepare(ctx, cfg, "http://127.0.0.1:19191", f.s.grants, filepath.Join(st.GUI, "edge.yaml")); err != nil || !active {
		t.Fatal("worker", err)
	}
	list, err := f.s.grants.List(ctx, nil)
	if err != nil || len(list) != 1 {
		t.Fatal("worker grant", err)
	}
	worker := list[0].Grant
	_, other, err := f.s.grants.Issue(ctx, stationaccess.GrantRequest{Scope: "all", Role: "maintainer", Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	call := func(grant stationaccess.Grant, path string, body object, success bool) object {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequestWithContext(ctx, "POST", f.server.URL+"/api/"+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-DeckLab-Actor", grant.Actor)
		req.Header.Set("X-DeckLab-Grant-Generation", strconv.FormatInt(grant.Generation, 10))
		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var reply object
		if err = json.NewDecoder(resp.Body).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if success != (resp.StatusCode == 200) || !success && reply["script"] != nil || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s status %d: %s", path, resp.StatusCode, text(reply, "error"))
		}
		return reply
	}
	return f, worker, other, call
}

func TestPCWorkerRequiresBoundLeaseAndOriginalConnection(t *testing.T) {
	ctx := t.Context()
	f, worker, other, call := pcWorkerFixture(t)
	site, _ := stationcases.NewPersonal("https://example.test", "example-mcp")
	body, receipt, d := pcSubmission()
	after, finish := f.s.pcCases.submitting(site, body, nil)
	after(receipt)
	finish()
	claim := object{"key": "demo", "serial": f.a.serial(), "connection_id": f.a.id, "scope": "board"}
	proof := call(worker, "input-claim", claim, true)["execution_lease"]
	claim["execution_lease"] = proof
	d["key"], d["connection_id"], d["execution_lease"] = "demo", f.a.id, proof
	const route = "team-pc-script"
	call(other, route, d, false)
	for key, bad := range (object{"execution_lease": nil, "connection_id": "stale", "serial": "BOARD-2", "runner": "local", "case_only_id": nil, "job_id": pcTestRun, "script": "echo no", "round": 2}) {
		invalid := maps.Clone(d)
		invalid[key] = bad
		call(worker, route, invalid, false)
	}
	if got := call(worker, route, d, true); got["script"] != pcTestScript || got["script_sha256"] != d["script_sha256"] || got["run_id"] != pcTestRun {
		t.Fatal("wrong script response")
	}
	call(worker, route, d, false)
	call(worker, "input-release", claim, true)
	after, finish = f.s.pcCases.submitting(site, body, nil)
	receipt["verify_id"], d["job_id"] = pcTestRun, pcTestRun
	after(receipt)
	finish()
	call(worker, route, d, false)
	if p := f.s.pcCases.lookup(ctx, d, pcTestRun, false); p != nil {
		f.s.pcCases.remove(p)
	} else {
		t.Fatal("missing approval before lease check")
	}
	f.expect(t, "")
}

func TestPCWebDispatchRequiresBoundWorkerAndLeaseBeforeLookup(t *testing.T) {
	f, worker, other, call := pcWorkerFixture(t)
	_, _, d := pcSubmission()
	d["job_id"], d["case_only_id"] = "42_123", "17"
	claim := object{"key": "demo", "serial": f.a.serial(), "connection_id": f.a.id, "scope": "board"}
	proof := call(worker, "input-claim", claim, true)["execution_lease"]
	claim["execution_lease"] = proof
	d["key"], d["connection_id"], d["execution_lease"] = "demo", f.a.id, proof
	const route = "team-pc-script"
	call(worker, route, d, false)
	row := object{"key": "demo", "serial": f.a.serial(), "device_code": d["device_code"], "connection_id": f.a.id}
	call(worker, "team-pc-worker", object{"node_id": "pc-example", "capability": "pc-shell-compat-v1", "devices": []object{row}}, true)
	call(other, route, d, false)
	call(worker, "input-release", claim, true)
	call(worker, route, d, false)
	f.expect(t, "")
}

func TestPCWorkerCapabilityBoundToLiveGrantAndConnection(t *testing.T) {
	const route, device = "team-pc-worker", "pc-example:1"
	ctx := t.Context()
	f, worker, other, call := pcWorkerFixture(t)
	row := object{"key": "demo", "serial": f.a.serial(), "device_code": device, "connection_id": f.a.id}
	report := func(rows ...object) object {
		return object{"node_id": "pc-example", "capability": "pc-shell-compat-v1", "devices": rows}
	}
	profile := f.s.config.workbench.PersonalPath()
	original, err := os.ReadFile(profile)
	if err != nil {
		t.Fatal(err)
	}
	var pin pcBinding
	site, err := f.s.casePlatform(&pin)
	if err != nil {
		t.Fatal(err)
	}
	ready := func(want bool) {
		t.Helper()
		if site.LocalPCShell(ctx, f.a.serial(), device) != want {
			t.Fatalf("unexpected PC readiness, want %v", want)
		}
	}
	ready(false)
	f.call(t, route, report(row), 403)
	call(other, route, report(row), false)
	for _, field := range []string{"node_id", "capability", "devices", "script"} {
		invalid := report(row)
		invalid[field] = "unknown"
		call(worker, route, invalid, false)
	}
	for _, field := range []string{"key", "serial", "connection_id", "device_code", "script"} {
		invalid := maps.Clone(row)
		invalid[field] = "other"
		call(worker, route, report(invalid), false)
	}
	call(worker, route, report(row, row), false)
	ready(false)
	full, empty := report(row), report([]object{}...)
	if result := call(worker, route, full, true); len(result) != 1 || result["ok"] != true {
		t.Fatal("non-minimal report receipt", result)
	}
	ready(true)
	if pin.actor != worker.Actor || pin.connection != f.a.id || site.LocalPCShell(ctx, f.a.serial(), "pc-example:2") {
		t.Fatal("confirmation not pinned to the worker and slot")
	}
	call(other, route, empty, false)
	ready(true)
	call(worker, route, empty, true)
	ready(false)
	call(worker, route, full, true)
	f.s.pcCases.mu.Lock()
	f.s.pcCases.worker.expires = time.Now().Add(-time.Second)
	f.s.pcCases.mu.Unlock()
	ready(false)
	call(worker, route, full, true)
	ready(true)
	for field, value := range (object{"mcp_token": "other-example", "agent_key": "other-node", "paused_slots": []string{"1"}}) {
		var changed object
		if err := json.Unmarshal(original, &changed); err != nil {
			t.Fatal(err)
		}
		changed[field] = value
		raw, _ := json.Marshal(changed)
		if err := os.WriteFile(profile, raw, 0600); err != nil {
			t.Fatal(err)
		}
		ready(false)
		if err := os.WriteFile(profile, original, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ready(true)
	// A report alone can never authorize a script. An approved version
	// needs this same live worker again when it redeems the board lease.
	claim := object{"key": "demo", "serial": f.a.serial(), "connection_id": f.a.id, "scope": "board"}
	claim["execution_lease"] = call(worker, "input-claim", claim, true)["execution_lease"]
	body, receipt, d := pcSubmission()
	d["key"], d["connection_id"], d["execution_lease"] = "demo", f.a.id, claim["execution_lease"]
	call(worker, "team-pc-script", d, false)
	after, finish := f.s.pcCases.submitting(site, body, &pin)
	after(receipt)
	finish()
	call(worker, route, empty, true)
	call(worker, "team-pc-script", d, false)
	call(worker, route, full, true)
	call(worker, "team-pc-script", d, true)
	call(worker, "team-pc-script", d, false)
	call(worker, "input-release", claim, true)
	if _, err := f.s.grants.Revoke(ctx, worker.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	ready(false)
	f.expect(t, "")
}

func TestPCWorkerReattachedBoardNeedsNewConfirmation(t *testing.T) {
	f, worker, _, call := pcWorkerFixture(t)
	const route, device = "team-pc-worker", "pc-example:1"
	serial := f.a.serial()
	row := object{"key": f.a.key(), "serial": serial, "device_code": device, "connection_id": f.a.id}
	report := object{"node_id": "pc-example", "capability": "pc-shell-compat-v1", "devices": []object{row}}
	call(worker, route, report, true)
	ctx := t.Context()
	old, err := f.s.casePlatform(new(pcBinding))
	if err != nil || !old.LocalPCShell(ctx, serial, device) {
		t.Fatal("missing initial connection", err)
	}
	if !old.LocalBoardPresent(serial) || old.LocalBoardPresent("") || old.LocalBoardPresent("OTHER") {
		t.Fatal("did not match a live physical board")
	}
	failReader(t, f.s, f.a)
	if err = f.s.Scan(ctx); err != nil {
		t.Fatal(err)
	}
	now := f.s.ports[f.a.port.Key]
	if now == nil || now.serial() != serial || now.id == f.a.id {
		t.Fatal("expected the same serial on a new connection")
	}
	call(worker, route, report, false)
	current, err := f.s.casePlatform(nil)
	if err != nil || current.LocalPCShell(ctx, serial, device) {
		t.Fatal("reused report after reconnection", err)
	}
	row["connection_id"] = now.id
	call(worker, route, report, true)
	if !current.LocalPCShell(ctx, serial, device) || old.LocalPCShell(ctx, serial, device) {
		t.Fatal("an old plan followed a new attachment")
	}
	port := f.changeMode(t, now, "port")
	row["connection_id"], row["key"] = port.id, port.key()
	call(worker, route, report, false)
	if current.LocalBoardPresent(serial) || current.LocalPCShell(ctx, serial, device) {
		t.Fatal("port-only execution inherited board permission")
	}
}

func TestPCOnlyOwnerCanApproveExactScript(t *testing.T) {
	f := apiStation(t, false)
	attempt := func(owner bool, sum string) (string, error) {
		data := object{"source": "titanx", "case": json.Number("9"), "script_sha256": sum}
		j := job{s: f.s, r: request{ctx: t.Context(), actor: "web", owner: owner, data: data}}
		if !owner {
			j.r.actor = "shared-agent/0123456789abcdef"
		}
		j.admission.Actor, j.admission.Serial, j.admission.ConnectionID, j.admission.RequestID = j.r.actor, f.a.serial(), f.a.id, "test-digest-1"
		_, err := j.teamCase()
		return j.admission.InputDigest, err
	}
	first, err := attempt(true, strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	other, err := attempt(true, strings.Repeat("b", 64))
	if err != nil || first == other {
		t.Fatal("input digest did not include script revision", err)
	}
	if _, err = attempt(false, strings.Repeat("a", 64)); err == nil {
		t.Fatal("agent could approve a host script")
	}
	if _, err = attempt(true, "bad"); err == nil {
		t.Fatal("invalid script digest allowed")
	}
}

func TestLongPersonalPCApprovals(t *testing.T) {
	site, _ := stationcases.NewPersonal("https://example.test", "example-mcp")
	_, _, d := pcSubmission()
	for _, n := range []int{500, 1000} {
		var approvals pcApprovals
		p := &pcApproval{platform: site, serial: "BOARD-1", device: "pc-example:1", code: "PC_1", digest: text(d, "script_sha256"), script: pcTestScript, ref: "31", plan: 15, rounds: n}
		if err := approvals.add(p); err != nil {
			t.Fatal(err)
		}
		if _, err := approvals.redeem(p, n+1, pcTestRun); err == nil {
			t.Fatal("out of range")
		}
		for i := 1; i <= n; i++ {
			run := fmt.Sprintf("%08d-aaaa-4bbb-8ccc-123456789abc", i)
			got, err := approvals.redeem(p, i, run)
			if err != nil || got["script"] != pcTestScript || got["run_id"] != run {
				t.Fatal(i, err)
			}
			if _, err := approvals.redeem(p, i, pcTestRun); err == nil {
				t.Fatal("replayed round", i)
			}
			if _, err := approvals.redeem(p, i+1, run); err == nil {
				t.Fatal("reused execution ID", i)
			}
		}
		if approvals.lookup(t.Context(), d, p.ref, true) != nil {
			t.Fatal("approval still live")
		}
	}
}
