//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcases"
)

// Exercise Web, the collector, journal and personal plan client together.
// The only transport is loopback TLS. Isolate the test root certificate
// because crypto/x509 caches system roots on first use.
func TestTemporaryPlanRoundTrip(t *testing.T) {
	if os.Getenv("DECKLAB_TEST_PLAN_CHILD") == "" {
		runner := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTemporaryPlanRoundTrip$", "-test.timeout=90s")
		runner.Env = append(os.Environ(), "DECKLAB_TEST_PLAN_CHILD=1")
		if out, e := runner.CombinedOutput(); e != nil {
			t.Fatalf("%v\n%s", e, out)
		}
		return
	}
	for _, chip := range []string{"K1", "K3"} {
		for _, scenario := range []string{"debian", "failed", "bianbu", "changed"} {
			t.Run(chip+"/"+scenario, func(t *testing.T) { testUploadRun(t, chip, scenario) })
		}
	}
}

type uploadBoard struct {
	os, chip             string
	changeAfterCreate    bool
	env, prepare, remove atomic.Int32
}

func (b *uploadBoard) Engine() string { return "native-adb-shell-v2" }
func (b *uploadBoard) Close() error   { return nil }
func (b *uploadBoard) Run(ctx context.Context, script string, _ io.Reader, out, stderr io.Writer) (int, error) {
	if !strings.Contains(script, sampleBoot) || !strings.Contains(script, "BOARD-1") {
		return -1, fmt.Errorf("unverified fixture")
	}
	if strings.Contains(script, stationcases.ReadCaseEnvironment) {
		system := b.os
		if b.env.Add(1) > 1 && b.changeAfterCreate {
			system = "bianbu"
		}
		fmt.Fprintf(out, "%s\ngnome\nSpacemiT %s example\npresent\n", system, b.chip)
		return 0, nil
	}
	token := regexp.MustCompile(`DECKLAB-ADB-[0-9a-f]{24}`).FindString(script)
	mark := regexp.MustCompile(`DECKLAB_(READY|REMOVED)_[0-9a-f]{32}`).FindString(script)
	if mark == "" || token == "" {
		return -1, fmt.Errorf("unknown command")
	}
	if strings.Contains(mark, "READY") {
		b.prepare.Add(1)
	} else {
		b.remove.Add(1)
	}
	fmt.Fprintf(out, "%s\n\x1e%s:0\n", mark, token)
	return 0, nil
}

func testUploadRun(t *testing.T, chip, mode string) {
	const code = "OS_DEBIAN_EXAMPLE_0001"
	const slot = "pc-example:1"
	const source = "echo example"
	project := "Debian-" + chip
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(source)))
	var mu sync.Mutex
	var starts, creates atomic.Int32
	var planName string
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		if r.URL.Path != "/open/mcp" || r.Header.Get("Authorization") != "Bearer example-api" {
			t.Error("invalid mock route")
			w.WriteHeader(403)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		var req struct {
			ID     any
			Method string
			Params struct {
				Name      string
				Arguments object
			}
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("invalid MCP input")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var reply any
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "example-session")
			reply = object{"protocolVersion": "2025-06-18", "capabilities": object{"tools": object{}}, "serverInfo": object{"name": "mock", "version": "1"}}
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			reply = object{"tools": []object{}}
		case "tools/call":
			a := req.Params.Arguments
			var value any
			switch req.Params.Name {
			case "listPersonalDevices":
				value = []object{{"deviceCode": slot, "boardSn": "BOARD-1", "state": "idle", "online": true, "model": "Example"}}
			case "listProjects":
				value = []object{{"code": project, "name": project}}
			case "getCase":
				value = object{"caseInfo": object{"caseId": 21, "caseName": "Example", "caseCode": code, "executionMode": "script", "isAutomated": true, "isAutomationCompleted": true, "reviewStatus": 2, "steps": []object{{"stepInfo": "test", "expectedResult": "ok"}}}, "caseLabels": object{"projects": []string{project}}}
			case "getCaseScript":
				value = object{"found": true, "engine": "shell", "caseCode": code, "content": source, "contentSha": digest}
			case "createTestPlan":
				if a["project"] != project || a["timeoutMinutes"] != float64(10080) || fmt.Sprint(a["deviceCodes"]) != "["+slot+"]" {
					t.Error("wrong project, timeout or slot")
				}
				creates.Add(1)
				planName = text(a, "name")
				value = object{"success": true, "name": planName, "taskId": 91, "caseCount": 1}
			case "startTestPlan":
				starts.Add(1)
				value = object{"success": true, "taskId": 91}
			case "getTaskOverview":
				item := object{"caseOnlyId": 15, "caseCode": code, "times": 1, "totalRounds": 1, "failedRounds": []int{}, "status": 3}
				row := object{"taskId": 91, "taskName": planName, "status": 0, "isPass": true,
					"config":    object{"deviceCodes": []string{slot}, "restartDeviceBeforeTest": false, "autoCommitBug": false, "projectCode": project, "timeoutMinutes": 10080},
					"caseTotal": 1, "cases": []object{item}, "jobTotal": 0, "jobs": []object{}}
				if starts.Load() > 0 {
					if mode == "failed" {
						row["isPass"], item["status"], item["failedRounds"] = false, 4, []int{1}
					}
					row["jobTotal"], row["status"] = 1, 2
					row["jobs"] = []object{{"jobId": "91_1", "deviceCode": slot, "cases": []object{item}, "status": 2}}
				}
				value = row
			case "getTestJobLog":
				value = object{"lines": []object{}, "hasMore": false}
			default:
				t.Error("unsupported mock operation", req.Params.Name)
			}
			raw, _ := json.Marshal(value)
			reply = object{"content": []object{{"type": "text", "text": string(raw)}}}
		default:
			t.Error("unexpected method", req.Method)
		}
		_ = json.NewEncoder(w).Encode(object{"jsonrpc": "2.0", "id": req.ID, "result": reply})
	}))
	defer remote.Close()
	dir := t.TempDir()
	cert := filepath.Join(dir, "fixture.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: remote.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", cert)
	t.Setenv("SSL_CERT_DIR", dir)

	ctx := t.Context()
	f := apiStation(t, false)
	path := f.s.config.workbench.PersonalPath()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	profile, _ := json.Marshal(object{"mode": "personal", "slots": object{"1": "BOARD-1"}, "api_url": remote.URL, "node_id": "pc-example", "agent_key": "example-key", "mcp_token": "example-api", "broker": "ssl://broker.example.test:8883"})
	if e := os.WriteFile(path, profile, 0600); e != nil {
		t.Fatal(e)
	}
	_, web, secret, _ := taskWeb(t, f)
	client, err := stationapi.Local(web.URL)
	if err != nil {
		t.Fatal(err)
	}
	api := client.Session("Bearer "+secret, "web", "mcpc-0123456789abcdef")
	a := stationapi.Attachment{Serial: f.a.serial(), Connection: f.a.id, Key: f.a.key()}
	file := f.fileClient(t, "adb")
	file.runDir = dir
	input := []byte("sample tool")
	artifact := f.stageFile(t, input)
	id := strings.Repeat("b", 32)
	u := &stationcases.TemporaryUpload{RequestID: id, SHA256: text(artifact, "sha256"), BootID: sampleBoot, Size: int64(len(input))}
	makeStep := func(action string) stationapi.CaseStep {
		mark := "DECKLAB_" + action + "_" + id
		command := fmt.Sprintf("test -f /run/decklab-%s && echo %s # %s %s", id, mark, sampleBoot, u.SHA256)
		item := child(f.call(t, "board-test-cases", object{"name": action, "timeout": 15, "commands": []object{{"command": command, "expected": mark}}}, 200), "case")
		return stationapi.CaseStep{Kind: "shell", CaseID: text(item, "id"), Revision: 1, Channels: []string{"adb"}}
	}
	plan := stationapi.CasePlan{Name: "Offline tool", Steps: []stationapi.CaseStep{makeStep("READY"),
		{Kind: "titanx", CaseID: "21", CaseCode: code, BoardSHA: digest, Project: project, Rounds: 1, Temporary: u}, makeStep("REMOVED")}}
	args := object{"plan": plan, "connection_id": a.Connection, "action": "preview"}
	preview, err := api.Case(ctx, a, "run_test_plan", args)
	if err != nil {
		t.Fatal("preview", err)
	}
	if creates.Load() != 0 || file.calls.Load() != 0 {
		t.Fatal("unexpected write during preview")
	}
	if _, err := api.Action(ctx, a, "claim_board", nil); err != nil {
		t.Fatal(err)
	}
	_, err = api.Action(ctx, a, "upload_file", object{"request_id": id, "artifact_id": artifact["id"], "connection_id": a.Connection, "channel": "adb", "path": "/run/decklab-" + id})
	if err != nil {
		t.Fatal("upload", err)
	}
	wait := func(request string) object {
		t.Helper()
		out, e := api.GetTask(ctx, a, object{"request_id": request, "compact": false, "until": "terminal", "wait_seconds": json.Number("8")})
		if e != nil {
			t.Fatal("read original", e)
		}
		return child(out, "task")
	}
	up := wait(id)
	if up["state"] != "completed" || child(up, "result")["boot_id"] != sampleBoot {
		t.Fatal("upload evidence", up["state"], up["error"])
	}
	release, err := api.Action(ctx, a, "release_board", nil)
	receipt := child(release, "released_lease")
	if err != nil || len(receipt) != 3 || receipt["serial"] != a.Serial || receipt["id"] != child(up, "result")["reservation_id"] ||
		receipt["generation"] != child(up, "result")["lease_generation"] || release["input_owner"] != nil {
		t.Fatal("did not confirm original upload release", err)
	}
	b := &uploadBoard{os: "debian", chip: chip, changeAfterCreate: mode == "changed"}
	if mode == "bianbu" {
		b.os = mode
	}
	f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return b, nil }
	args["review"], args["request_id"], args["action"] = preview["review"], "sample-upload-plan", "start"
	accepted, err := api.Case(ctx, a, "run_test_plan", args)
	if err != nil {
		t.Fatal("start", err)
	}
	parent := wait("sample-upload-plan")
	rows, _ := child(parent, "result")["report"].([]any)
	if parent["id"] != accepted["task_id"] || b.prepare.Load() != 1 {
		t.Fatal("parent", parent["state"], parent["error"])
	}
	// The platform object exists but its script must never start if the OS
	// changes during verification. Do not clean files on the changed system.
	if mode == "changed" {
		if creates.Load() != 1 || starts.Load() != 0 || b.env.Load() != 2 || b.remove.Load() != 0 ||
			parent["state"] != "interrupted" || len(rows) != 2 || rows[1].(object)["platform_task_id"] == nil ||
			rows[1].(object)["platform_created"] == false || rows[1].(object)["temporary_stopped"] == true {
			t.Fatalf("changed system: %v %v checks=%d creates=%d starts=%d removals=%d rows=%d", parent["state"], parent["error"], b.env.Load(), creates.Load(), starts.Load(), b.remove.Load(), len(rows))
		}
		return
	}
	if mode == "bianbu" {
		if creates.Load() != 0 || starts.Load() != 0 || b.env.Load() != 1 || parent["state"] != "failed" ||
			len(rows) != 3 || rows[1].(object)["platform_created"] != false || rows[1].(object)["temporary_stopped"] != true ||
			b.remove.Load() != 1 || rows[2].(object)["lease_released"] != true {
			t.Fatalf("wrong system: %v %v checks=%d", parent["state"], parent["error"], b.env.Load())
		}
		return
	}
	want := "completed"
	if mode == "failed" {
		want = "failed"
	}
	if len(rows) != 3 || parent["state"] != want || rows[2].(object)["lease_released"] != true || b.remove.Load() != 1 || b.env.Load() != 2 || starts.Load() != 1 || creates.Load() != 1 {
		t.Fatalf("wrong parent: %v %v checks=%d removal=%d starts=%d creates=%d rows=%d", parent["state"], parent["error"], b.env.Load(), b.remove.Load(), starts.Load(), creates.Load(), len(rows))
	}
}
