//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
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

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcases"
)

// Each TLS scenario runs in a child that trusts only httptest's
// certificate. SSL_CERT_FILE alone has no effect on macOS.
func isolatedPlan(t *testing.T, timeout string, options ...string) bool {
	t.Helper()
	if os.Getenv("DECKLAB_TEST_PLAN_CHILD") == t.Name() {
		return true
	}
	home, err := os.MkdirTemp(os.TempDir(), "dl-plan-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	args := append([]string{"-test.run=^" + t.Name() + "$", "-test.timeout=" + timeout}, options...)
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	cmd.Env = []string{"DECKLAB_TEST_PLAN_CHILD=" + t.Name(), "HOME=" + home, "TMPDIR=" + home,
		"GOMAXPROCS=2", "GODEBUG=x509usefallbackroots=1", "NO_PROXY=127.0.0.1",
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "DECKLAB_TEST_TERMINAL_WORKER=" + os.Getenv("DECKLAB_TEST_TERMINAL_WORKER")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return false
}

var trustPlanFixture sync.Once

// Exercise Web, the collector, journal and personal plan client together.
// The only transport is loopback TLS. Isolate the test root certificate
// because crypto/x509 caches system roots on first use.
func TestTemporaryPlanRoundTrip(t *testing.T) {
	if !isolatedPlan(t, "90s") {
		return
	}
	for _, chip := range []string{"K1", "K3"} {
		for _, scenario := range []string{"debian", "failed", "bianbu", "changed", "release-debian", "release-failed", "release-bianbu", "release-changed", "release-project", "release-board"} {
			t.Run(chip+"/"+scenario, func(t *testing.T) { testUploadRun(t, chip, scenario) })
		}
	}
}

type uploadBoard struct {
	os, chip             string
	model                string
	medium               string
	changeDisk           bool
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
		model := b.model
		if model == "" {
			model = "SpacemiT " + b.chip + " example"
		}
		fmt.Fprintf(out, "%s\ngnome\n%s\npresent\n", system, model)
		if strings.Contains(script, readRootMedium) {
			if b.changeDisk && b.env.Load() > 1 {
				fmt.Fprintln(out, "SD /sys/devices/platform/mmc_host/mmc0/mmc0:0001/block/mmcblk0")
			} else {
				fmt.Fprintln(out, b.medium)
			}
		}
		return 0, nil
	}
	token := regexp.MustCompile(`DECKLAB-ADB-[0-9a-f]{24}`).FindString(script)
	mark := regexp.MustCompile(`DECKLAB_(READY|REMOVED)_[0-9a-f]{32}`).FindString(script)
	if mark == "" && token != "" && strings.Contains(script, "/etc/os-release") {
		fmt.Fprintf(out, "debian\n\x1e%s:0\n", token)
		return 0, nil
	}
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

type planSimulation struct {
	batch                                     func(string, object) any
	caseRead                                  func(string, object)
	mode, chip, project, code, source, digest string
	id, rounds                                int
	release, pc                               bool
	creates, starts                           atomic.Int32
}

func (cfg *planSimulation) connect(t *testing.T, f *apiFixture) *stationapi.Session {
	t.Helper()
	const slot = "pc-example:1"
	chip, mode, project, code := cfg.chip, cfg.mode, cfg.project, cfg.code
	source, digest, releasePlan := cfg.source, cfg.digest, cfg.release
	var mu sync.Mutex
	starts, creates := &cfg.starts, &cfg.creates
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
			if project == "Debian" {
				props := object{"chip": object{"type": "string"}, "project": object{"type": "string"}}
				reply = object{"tools": []object{{"name": "createTestPlan", "inputSchema": object{"type": "object", "properties": props}}}}
			} else if cfg.mode == "catalogue" {
				reply = object{"tools": []object{{"name": "listCases", "inputSchema": object{"type": "object", "properties": object{"project": object{"type": "string"}}, "required": []string{"project"}}}}}
			}
		case "tools/call":
			a := req.Params.Arguments
			var value any
			if cfg.batch != nil && req.Params.Name != "listPersonalDevices" && req.Params.Name != "listProjects" && req.Params.Name != "listBoardModels" {
				value = cfg.batch(req.Params.Name, a)
			} else {
				switch req.Params.Name {
				case "listPersonalDevices":
					row := object{"deviceCode": slot, "boardSn": "BOARD-1", "state": "idle", "online": true, "model": "Example"}
					if cfg.pc {
						row["capabilities"], row["present"] = []string{"decklab-pc-shell-v1"}, true
					}
					if mode == "slot" && creates.Load() > 0 {
						row["deviceCode"] = "pc-example:9"
					}
					value = []object{row}
				case "listBoardModels":
					if project != "Debian" || len(a) != 1 || a["project"] != project {
						t.Error("wrong model lookup", a)
					}
					value = []object{{"chip": "SPACEMIT-K3", "name": "K3-Pico-ITX"}, {"chip": "SPACEMIT-K1", "name": "K1-MUSE-Pi-Pro"}, {"chip": "SPACEMIT-K3", "name": "K3-CoM260"}}
				case "listProjects":
					value = []object{{"code": project, "name": project}}
					if project == "Debian" {
						all := []object{{"code": project, "name": project, "chip": "SPACEMIT-K1,SPACEMIT-K3", "boardModels": []string{"K1-MUSE-Pi-Pro", "K3-Pico-ITX", "K3-CoM260"}}}
						if mode == "project" {
							all = append(all, object{"code": "K3", "name": "K3"}, object{"code": "K1", "name": "K1"})
						}
						value = all
					} else if mode == "project" || mode == "catalogue" {
						value = []object{{"code": "K3", "name": "K3"}, {"code": "K1", "name": "K1"}}
					}
				case "listCases":
					size, _ := a["pageSize"].(float64)
					if !cfg.pc || len(a) != 4 || a["project"] != project || a["caseCode"] != code || a["pageNo"] != float64(1) || size < 1 || size > 200 {
						t.Error("unexpected case lookup", a)
					}
					row := object{"caseId": cfg.id, "caseName": "Example", "caseCode": code, "executionMode": "script",
						"isAutomated": true, "isAutomationCompleted": true, "effective": true}
					value = object{"pageNo": 1, "total": 1, "list": []object{row}}
				case "getCase":
					labels := object{"projects": []string{project}}
					if releasePlan || cfg.pc {
						labels = object{"project": project}
					}
					if mode == "project" && creates.Load() > 0 {
						labels = object{"project": "K1"}
						if chip == "K1" {
							labels = object{"projects": []string{"K1", "K3"}}
						}
					}
					value = object{"caseInfo": object{"caseId": cfg.id, "caseName": "Example", "caseCode": code, "executionMode": "script", "isAutomated": true, "isAutomationCompleted": true, "reviewStatus": 2, "steps": []object{{"stepInfo": "test", "expectedResult": "ok"}}}, "caseLabels": labels}
				case "getCaseScript":
					value = object{"found": true, "engine": "shell", "caseCode": code, "content": source, "contentSha": digest}
				case "createTestPlan":
					if project == "Debian" && a["chip"] != "SPACEMIT-"+chip {
						t.Error("wrong chip", a)
					}
					if a["project"] != project || a["restartDeviceBeforeTest"] != false || a["autoCommitBug"] != false || fmt.Sprint(a["cases"]) != fmt.Sprintf("[map[caseCode:%s times:%d]]", code, cfg.rounds) || a["timeoutMinutes"] != float64(10080) || fmt.Sprint(a["deviceCodes"]) != "["+slot+"]" {
						t.Error("wrong project, timeout or slot")
					}
					creates.Add(1)
					planName = text(a, "name")
					value = object{"success": true, "name": planName, "taskId": 91, "caseCount": 1}
				case "startTestPlan":
					starts.Add(1)
					value = object{"success": true, "taskId": 91}
					if mode == "lost-start" {
						value = object{}
					}
				case "getTaskOverview":
					item := object{"caseOnlyId": 15, "caseCode": code, "times": cfg.rounds, "totalRounds": cfg.rounds, "failedRounds": []int{}, "status": 3}
					row := object{"taskId": 91, "taskName": planName, "status": 0, "isPass": true,
						"config":    object{"deviceCodes": []string{slot}, "restartDeviceBeforeTest": false, "autoCommitBug": false, "projectCode": project, "timeoutMinutes": 10080},
						"caseTotal": 1, "cases": []object{item}, "jobTotal": 0, "jobs": []object{}}
					if project == "Debian" {
						row["config"].(object)["chip"] = "SPACEMIT-" + chip
					}
					if mode == "wrong-device" {
						row["config"].(object)["deviceCodes"] = []string{"pc-example:9"}
					}
					if mode == "wrong-project" {
						row["config"].(object)["projectCode"] = "UNRELATED"
					}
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
				if cfg.caseRead != nil {
					switch req.Params.Name {
					case "getCase", "getCaseScript", "listCases":
						cfg.caseRead(req.Params.Name, value.(object))
					}
				}
			}
			raw, _ := json.Marshal(value)
			reply = object{"content": []object{{"type": "text", "text": string(raw)}}}
		default:
			t.Error("unexpected method", req.Method)
		}
		_ = json.NewEncoder(w).Encode(object{"jsonrpc": "2.0", "id": req.ID, "result": reply})
	}))
	t.Cleanup(remote.Close)
	trustPlanFixture.Do(func() {
		roots := x509.NewCertPool()
		roots.AddCert(remote.Certificate())
		x509.SetFallbackRoots(roots)
	})

	path := f.s.config.workbench.PersonalPath()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	profile, _ := json.Marshal(object{"mode": "personal", "slots": object{"1": "BOARD-1"}, "api_url": remote.URL, "node_id": "pc-example", "agent_key": "example-key", "mcp_token": "example-api", "broker": "ssl://broker.example.test:8883"})
	if e := os.WriteFile(path, profile, 0600); e != nil {
		t.Fatal(e)
	}
	store, web, secret, _ := taskWeb(t, f)
	client, err := stationapi.Local(web.URL)
	if err != nil {
		t.Fatal(err)
	}
	if mode == "connection-only" {
		token, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Name: "test connection", Role: "maintainer",
			Scope: "connection", Key: f.a.key(), Connection: f.a.id})
		if err != nil {
			t.Fatal(err)
		}
		return client.Session("Bearer "+token, "decklab-mcp", "mcpc-0123456789abcdef")
	}
	api := client.Session("Bearer "+secret, "web", "mcpc-0123456789abcdef")
	return api
}

// The final plan checkpoint can land after the last step report. A timed-out
// long poll is not a terminal receipt. Read the same request once more and
// require its original task ID, without repeating upload or plan admission.
func waitPlanTask(t *testing.T, api *stationapi.Session, a stationapi.Attachment, request string) object {
	t.Helper()
	read := func() object {
		t.Helper()
		out, err := api.GetTask(t.Context(), a, object{"request_id": request, "compact": false, "until": "terminal", "wait_seconds": json.Number("8")})
		if err != nil {
			t.Fatal("read original", err)
		}
		return out
	}
	reply := read()
	if reply["timed_out"] == true {
		id := text(child(reply, "task"), "id")
		if id == "" {
			t.Fatal("missing task ID while waiting")
		}
		reply = read()
		if text(child(reply, "task"), "id") != id {
			t.Fatal("task changed while waiting")
		}
		if reply["timed_out"] == true {
			t.Fatal("original task still active", child(reply, "task")["state"])
		}
	}
	return child(reply, "task")
}

func testUploadRun(t *testing.T, chip, mode string) {
	mode, releasePlan := strings.CutPrefix(mode, "release-")
	code := "OS_DEBIAN_EXAMPLE_0001"
	const source = "echo example"
	project := "Debian-" + chip
	model := map[string]string{"K1": "spacemit k1-x MUSE-Pi-Pro board", "K3": "SpacemiT K3 CoM260 IFX"}[chip]
	if releasePlan {
		code, project = "EXAMPLE_MEMORY_0001", "Debian"
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(source)))
	ctx := t.Context()
	f := apiStation(t, false)
	f.mockADBTools(t)
	if releasePlan {
		installReleaseFixture(t, f, model, code, digest)
	}
	cfg := &planSimulation{mode: mode, chip: chip, project: project, code: code, source: source, digest: digest, id: 21, rounds: 1, release: releasePlan}
	api := cfg.connect(t, f)
	starts, creates := &cfg.starts, &cfg.creates
	a := stationapi.Attachment{Serial: f.a.serial(), Connection: f.a.id, Key: f.a.key()}
	file := f.fileClient(t, "adb")
	file.runDir = t.TempDir()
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
	if releasePlan {
		plan.Steps = append([]stationapi.CaseStep{{Kind: "check", Systems: []string{"debian"}, Channels: []string{"adb"}}}, plan.Steps...)
	}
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
	up := waitPlanTask(t, api, a, id)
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
	if releasePlan {
		b.model = model
	}
	if mode == "board" {
		b.model = map[string]string{"K1": "SpacemiT K3 CoM260 IFX", "K3": "spacemit k1-x MUSE-Pi-Pro board"}[chip]
	}
	if mode == "bianbu" {
		b.os = mode
	}
	f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return b, nil }
	args["review"], args["request_id"], args["action"] = preview["review"], "sample-upload-plan", "start"
	accepted, err := api.Case(ctx, a, "run_test_plan", args)
	if err != nil {
		t.Fatal("start", err)
	}
	parent := waitPlanTask(t, api, a, "sample-upload-plan")
	rows, _ := child(parent, "result")["report"].([]any)
	if parent["id"] != accepted["task_id"] || b.prepare.Load() != 1 {
		t.Fatal("parent", parent["state"], parent["error"])
	}
	if releasePlan {
		if len(rows) < 3 {
			t.Fatal("missing test step", parent["error"], rows)
		}
		rows = rows[1:]
		test := rows[1].(object)
		if test["chip"] != chip || test["project"] != project || test["release_check"] != "SYS-09" {
			t.Fatal("lost release binding", test)
		}
		if creates.Load() > 0 {
			env := child(test, "environment")
			if env["chip"] != chip || env["debian"] != true || env["memtester"] != true || env["boot_id"] != sampleBoot {
				t.Fatal("missing observed environment", test)
			}
		}
	}
	// The platform object exists but its script must never start if the OS
	// changes during verification. Do not clean files on the changed system.
	if mode == "changed" || mode == "project" {
		checks := int32(2)
		if mode == "project" {
			checks = 1
		}
		if creates.Load() != 1 || starts.Load() != 0 || b.env.Load() != checks || b.remove.Load() != 0 ||
			parent["state"] != "interrupted" || len(rows) != 2 || rows[1].(object)["platform_task_id"] == nil ||
			rows[1].(object)["platform_created"] == false || rows[1].(object)["temporary_stopped"] == true {
			t.Fatalf("changed system: %v %v checks=%d creates=%d starts=%d removals=%d rows=%d", parent["state"], parent["error"], b.env.Load(), creates.Load(), starts.Load(), b.remove.Load(), len(rows))
		}
		return
	}
	if mode == "bianbu" || mode == "board" {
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
