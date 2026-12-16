//go:build decklab_registry_slice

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
	after, finish := approvals.submitting(site, body)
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
		callback, end := approvals.submitting(site, body)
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

func TestPCWorkerRequiresBoundLeaseAndOriginalConnection(t *testing.T) {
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
	cfg, _, err := st.Read()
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
	site, _ := stationcases.NewPersonal("https://example.test", "example-mcp")
	body, receipt, d := pcSubmission()
	after, finish := f.s.pcCases.submitting(site, body)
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
	after, finish = f.s.pcCases.submitting(site, body)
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
