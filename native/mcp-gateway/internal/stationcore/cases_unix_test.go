//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/base64"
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
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
)

func TestTeamLibraryMaintenanceScope(t *testing.T) {
	// Use the fixture's private workbench, even on an installed workstation.
	t.Setenv("DECKLAB_TEST_PLATFORM_URL", "")
	t.Setenv("DECKLAB_TEST_PLATFORM_TOKEN_FILE", "")
	f := apiStation(t, false)
	for _, retired := range []string{"groups", "members", "retry"} {
		if _, err := f.s.teamCatalogue(request{ctx: t.Context(), owner: true, q: map[string][]string{"view": {retired}}}); err == nil {
			t.Fatalf("accepted removed view %s without a platform", retired)
		}
	}
	for _, view := range []string{"cases", "detail&id=1", "authoring", "plans"} {
		req := httptest.NewRequest("GET", "/api/team-test-cases?view="+view, nil)
		req.Header.Set("X-DeckLab-Actor", "shared-agent/1234567890abcdef")
		req.Header.Set("X-DeckLab-Owner", "0")
		req.Header.Set("X-DeckLab-Grant-Generation", "0")
		req.Header.Set("X-DeckLab-Maintainer-Scope", "all")
		got, err := parseRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		f.s.ServeHTTP(rec, req)
		if view == "authoring" {
			if rec.Code != 409 {
				t.Fatalf("unconfigured station must require TitanX before authoring: %d", rec.Code)
			}
			continue
		}
		var result object
		if got.teamDeviceScope() || rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result["configured"] != false {
			t.Fatalf("%s: status %d, expected an unconfigured local fixture", view, rec.Code)
		}
		req.Header.Set("X-DeckLab-Device-Maintainer", "1")
		if _, err := parseRequest(req); err == nil {
			t.Fatal("conflicting scopes accepted")
		}
		req.Header.Del("X-DeckLab-Maintainer-Scope")
		subset, err := parseRequest(req)
		if err != nil || !subset.teamDeviceScope() {
			t.Fatal("a board label permission alone cannot grant library access", err)
		}
	}
}

func TestCaseLibraryScopeBoundToActorAndBoard(t *testing.T) {
	makeRequest := func(path string) *http.Request {
		r := httptest.NewRequest("GET", "/api/"+path, nil)
		r.Header.Set("X-DeckLab-Owner", "0")
		r.Header.Set("X-DeckLab-Device-Maintainer", "1")
		r.Header.Set("X-DeckLab-Actor", "shared-agent/1234567890abcdef")
		r.Header.Set("X-DeckLab-Grant-Generation", "1")
		r.Header.Set("X-DeckLab-Case-Maintainer", `{"serial":"DEMO"}`)
		return r
	}
	const catalogue = "team-test-cases?view=cases"
	const plans = "team-test-cases?view=plans"
	for _, path := range []string{plans, plans + "&key=demo&serial=DEMO&connection_id=c1"} {
		got, err := parseRequest(makeRequest(path))
		if err != nil || !got.teamDeviceScope() || got.stationCaseBrowse() {
			t.Fatalf("board grant cannot enumerate workstation plans: %s %v", path, err)
		}
	}
	for _, path := range []string{catalogue, "board-test-cases", "team-test-cases?view=detail&key=demo&serial=DEMO"} {
		got, err := parseRequest(makeRequest(path))
		if err != nil || !got.managesCases() || got.caseSerial != "DEMO" || got.owner {
			t.Fatal(path, err)
		}
	}
	for _, path := range []string{plans + "&key=demo&serial=OTHER&connection_id=c2", "team-test-cases?view=detail&key=demo&serial=OTHER", "board-test-cases?key=demo", "settings", "devices", "tasks"} {
		if _, e := parseRequest(makeRequest(path)); e == nil {
			t.Fatalf("scope leaked to %s", path)
		}
	}
	for _, h := range []string{"Actor", "Device-Maintainer", "Grant-Generation"} {
		r := makeRequest(catalogue)
		r.Header.Del("X-DeckLab-" + h)
		if _, e := parseRequest(r); e == nil {
			t.Fatal("accepted without", h)
		}
	}
	r := makeRequest(catalogue)
	r.Header.Set("X-DeckLab-Actor", "web")
	r.Header.Del("X-DeckLab-Grant-Generation")
	r.Header.Del("X-DeckLab-Device-Maintainer")
	r.Header.Set("X-DeckLab-Case-Maintainer", `{"serial":""}`)
	if _, e := parseRequest(r); e == nil {
		t.Fatal("missing member")
	}
	r.Header.Set("X-DeckLab-Collaborator", `{"id":"1234567890abcdef","name":"tester"}`)
	if got, e := parseRequest(r); e != nil || !got.caseMember || got.owner {
		t.Fatalf("member %+v %v", got, e)
	}
}

func TestCaseAuthorCollectorIdentity(t *testing.T) {
	const path = "/api/team-test-cases"
	for _, tc := range []struct {
		path, body string
		allowed    bool
	}{
		{path + "?view=cases&name=demo", "", true},
		{path + "?view=authoring&action=guide", "", true},
		{path, `{"action":"create"}`, true},
		{path + "?view=authoring&action=reviewers", "", false},
		{path + "?view=cases&key=other", "", false},
		{path, `{"action":"submit_script"}`, false},
		{path, `{"action":"submit_review"}`, false},
		{path, `{"action":"self_review"}`, false},
		{"/api/devices", "", false},
		{"/api/task-start", `{"action":"create"}`, false},
	} {
		method := "GET"
		if tc.body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-DeckLab-Actor", "shared-agent/1234567890abcdef")
		req.Header.Set("X-DeckLab-Owner", "0")
		req.Header.Set("X-DeckLab-Case-Author", "1")
		req.Header.Set("X-DeckLab-Grant-Generation", "0")
		got, err := parseRequest(req)
		if (err == nil) != tc.allowed || err == nil && (!got.caseAuthor || got.owner || got.teamDeviceScope()) {
			t.Fatal(tc, err)
		}
	}
}

func TestBuiltinCaseSteps(t *testing.T) {
	legacy := builtins(false)
	for i, row := range builtins(true) {
		pairs := row["step_pairs"].([]object)
		steps := legacy[i]["steps"].([]string)
		if len(pairs) == 0 || len(pairs) != len(steps) || legacy[i]["script"] != nil || legacy[i]["step_pairs"] != nil {
			t.Fatal("inconsistent builtin catalogue")
		}
		for j, pair := range pairs {
			action, expected := text(pair, "command"), text(pair, "expected")
			if action == "" || expected == "" || action+expected != steps[j] {
				t.Fatalf("missing action or expectation on %v step %d", row["id"], j+1)
			}
		}
	}
}

type caseChannel struct {
	f              *apiFixture
	mode           string
	posts, lookups atomic.Int32
}

func (c *caseChannel) Engine() string { return "simulated" }
func (c *caseChannel) Close() error   { return nil }

var unitPattern = regexp.MustCompile(`--unit=decklab-case-([a-f0-9]{24})-([0-9]+)(?:-([0-9]+))?`)

const testCaseMedia = `model=SpacemiT K3 CoM260 IFX
firmware=sample
distribution=debian
multi_user=active
root=01234567-0123-4567-8901-0123456789ab ext4 rw,relatime
root_path=/devices/example.ufshc/host0
disk_model=sample
esp_partuuid=01234567-0123-4567-8901-0123456789ab
entry=Linux/UFS(0)/HD(01234567-0123-4567-8901-0123456789ab)
`

func (c *caseChannel) Run(ctx context.Context, script string, in io.Reader, out, stderr io.Writer) (int, error) {
	if strings.Contains(script, "efibootmgr -v") {
		io.WriteString(out, testCaseMedia)
		return 0, nil
	}
	m := unitPattern.FindStringSubmatch(script)
	if m == nil || !strings.Contains(script, sampleBoot) {
		return 125, nil
	}
	c.posts.Add(1)
	tag := "DECKLAB-CASE " + m[1] + " " + m[2]
	if m[3] != "" {
		tag += " STEP " + m[3]
	}
	serial := "BOARD-1"
	data := "\n" + tag + " ISSUED\r\n" + tag + " OUTPUT\r\nhello\n" + tag + " OUTPUT-END\r\n"
	extra := ""
	switch c.mode {
	case "identity":
		serial = "OTHER"
	case "rtc":
		data = "\n" + tag + " ARMED\r\n"
		extra = `,"rtc_wake":{"counter_source":"RTC 专用中断","counter_before":1,"counter_after":3,"deep_entries":1,"deep_exits":1,"service_result":"success","service_exit_code":0,"alarm_cleared":true}`
	case "rtc-incomplete":
		data = "\n" + tag + " ARMED\r\n"
	case "reboot":
		c.f.a.stream.append([]byte("\n" + tag + " ISSUED\r\nnor m:0x1 d:0x2\n"))
		return 0, nil
	case "rejected":
		io.WriteString(stderr, "Failed to start transient service unit: Permission denied.\n")
		return 1, nil
	}
	data += fmt.Sprintf("%s RESULT {\"serial\":%q,\"boot_id\":%q,\"status\":\"passed\",\"reason\":\"ok\"%s}\r\n", tag, serial, sampleBoot, extra)
	c.f.a.stream.append([]byte(data))
	if c.mode == "dropped" {
		return -1, io.ErrUnexpectedEOF
	}
	return 0, nil
}
func newCaseFixture(t *testing.T, mode string) *caseChannel {
	f := apiStation(t, false)
	c := &caseChannel{f: f, mode: mode}
	client := new(simulatedCommand).client()
	client.Identify = func(context.Context, string) (stationadb.Device, error) {
		c.lookups.Add(1)
		boot := sampleBoot
		if mode == "reboot" && c.posts.Load() > 0 {
			boot = "11234567-0123-4567-8901-0123456789ab"
		}
		return stationadb.Device{Serial: "BOARD-1", UID: "0", Model: "SpacemiT K3 CoM260 IFX", BootID: boot, Consoles: "ttyS0 hvc0"}, nil
	}
	client.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return c, nil }
	f.s.config.ADB = client
	return c
}
func TestCaseLibraryAndWiring(t *testing.T) {
	c := newCaseFixture(t, "")
	f := c.f
	saved := object{"name": " Demo ", "timeout": 5, "commands": []object{{"command": "printf ok\r\n"}}}
	item := child(f.call(t, "board-test-cases", saved, 200), "case")
	if item["name"] != "Demo" || item["revision"] != float64(1) {
		t.Fatal("case not normalized")
	}
	saved["id"], saved["revision"] = item["id"], item["revision"]
	f.call(t, "board-test-cases", saved, 200)
	f.call(t, "board-test-cases", saved, 409)
	f.call(t, "board-test-cases", object{"name": "bad", "timeout": 5, "commands": []object{{"command": "x", "expected": "line\nbreak"}}}, 400)
	f.call(t, "board-test-cases", object{"name": "bad", "timeout": 5, "commands": []object{{"command": "x", "extra": "ignored?"}}}, 400)
	if rows := f.call(t, "board-test-cases", nil, 200)["cases"].([]any); len(rows) != 3 {
		t.Fatal("case definitions missing")
	}
	f.call(t, "board-test-cases", object{"action": "delete", "id": item["id"], "revision": 2}, 200)
	path := "hardware?serial=BOARD-1&key=" + f.a.key() + "&connection_id=" + f.a.id
	scan := f.call(t, path+"&adb_discovery=start", nil, 200)
	if scan["key"] != f.a.key() {
		t.Fatal("discovery did not echo board key")
	}
	key := text(scan, "adb_scan")
	for range 2 {
		reply := f.call(t, path+"&adb_binding=1&adb_scan="+key, nil, 200)
		if reply["key"] != f.a.key() || child(reply, "adb_binding")["boot_id"] != sampleBoot {
			t.Fatal("stale binding")
		}
	}
	if key == "" || c.lookups.Load() != 1 {
		t.Fatal("scan was not shared")
	}
	f.call(t, path+"&adb_binding=1&adb_scan=expired", nil, 409)
	if rows := f.call(t, path+"&test_cases=1", nil, 200)["test_cases"].([]any); len(rows) != 2 {
		t.Fatal("availability")
	}
}
func TestCaseExecution(t *testing.T) {
	for _, mode := range []string{"ok", "mismatch", "identity", "rejected", "dropped", "rtc", "rtc-incomplete", "reboot"} {
		t.Run(mode, func(t *testing.T) {
			c := newCaseFixture(t, mode)
			f := c.f
			args := object{"kind": "board-test", "request_id": randomID(), "serial": "BOARD-1", "connection_id": f.a.id, "rounds": 1}
			expect, count := "completed", int32(1)
			switch mode {
			case "rtc", "rtc-incomplete":
				args["case"] = rtcCase
			case "reboot":
				args["case"] = rebootCase
			default:
				wanted := "hello"
				if mode == "mismatch" {
					wanted = "not present"
				}
				item := child(f.call(t, "board-test-cases", object{"name": "demo", "timeout": 30, "commands": []object{{"command": "echo hello", "expected": wanted}, {"command": "echo other"}}}, 200), "case")
				args["case"], args["case_revision"] = item["id"], item["revision"]
				if mode == "ok" || mode == "dropped" {
					count = 2
				}
			}
			if mode == "mismatch" || mode == "identity" || mode == "rejected" || mode == "rtc-incomplete" {
				expect = "failed"
			}
			id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
			task := f.waitJob(t, id)
			result := child(task, "result")
			if task["state"] != expect || c.posts.Load() != count {
				t.Fatalf("unexpected %v %v posts %d", task["state"], task["error"], c.posts.Load())
			}
			hold := mode == "identity" || mode == "rtc-incomplete"
			if result["cleanup_confirmed"] == hold || hold && task["outcome"] != "unknown" {
				t.Fatalf("invalid cleanup %v %v", result["cleanup_confirmed"], task["outcome"])
			}
			if text(result, "report_artifact_id") == "" {
				t.Fatalf("missing report %v", result["report_artifact_error"])
			}
			evidence := f.call(t, "board-test-cases?view=round&serial=BOARD-1&task_id="+id+"&round=1", nil, 200)
			if mode != "rejected" && child(evidence, "serial_artifact")["sha256"] == nil {
				t.Fatal("missing serial artifact")
			}
			if text(child(f.call(t, "task-start", args, 202), "task"), "id") != id || c.posts.Load() != count {
				t.Fatal("replayed command")
			}
			args["rounds"] = 3
			f.call(t, "task-start", args, 409)
		})
	}
}
func TestCaseTargetShell(t *testing.T) {
	d := stationadb.Device{Serial: "BOARD-1", BootID: sampleBoot}
	for _, id := range []string{"shell", rebootCase, rtcCase} {
		path := filepath.Join(t.TempDir(), "serial.log")
		payload := casePayload(d, id, path, "sample", "marker", "printf '%s' 'line $1'", 2)
		if strings.Contains(payload, "python") {
			t.Fatal("unexpected runtime")
		}
		_, encoded, _ := strings.Cut(payload, "printf %s ")
		encoded, _, _ = strings.Cut(encoded, " | base64")
		source, e := base64.StdEncoding.DecodeString(encoded)
		if e != nil {
			t.Fatal(e)
		}
		// Syntax-only validation for power operations. Exercise only the saved
		// fixture command, replacing the identity probe with a constant.
		cmd := exec.Command("/bin/sh", "-n")
		cmd.Stdin = strings.NewReader(string(source))
		if output, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(output))
		}
		if id != "shell" {
			continue
		}
		safe := strings.Replace(string(source), caseIdentity(d), "serial=BOARD-1\n", 1)
		safe = strings.ReplaceAll(safe, "$(cat /proc/sys/kernel/random/boot_id)", sampleBoot)
		// The target shell normally has GNU timeout. On a host without
		// it, check the arguments and let the test context bound the run.
		if _, err := exec.LookPath("timeout"); err != nil {
			safe = "timeout() { [ \"$1 $2 $3 $4\" = '-s KILL 2 /bin/sh' ] || exit 125; shift 3; \"$@\"; }\n" + safe
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd = exec.CommandContext(ctx, "/bin/sh")
		cmd.Stdin = strings.NewReader(safe)
		if e := cmd.Run(); e != nil {
			t.Fatal(e)
		}
		raw, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		_, data, _ := strings.Cut(string(raw), "marker RESULT ")
		var reply object
		if json.Unmarshal([]byte(data), &reply) != nil || reply["status"] != "passed" || !strings.Contains(string(raw), "line $1") {
			t.Fatal("invalid shell result")
		}
	}
}

func TestCaseDebugCollectorIdentity(t *testing.T) {
	const team = "/api/team-test-cases"
	const action = `{"kind":"board-test","source":"titanx","key":"port","connection_id":"live","serial":"ok"}`
	for _, tc := range []struct {
		path, body string
		ok         bool
	}{
		{team + "?view=authoring&action=guide", "", true},
		{team + "?view=authoring&action=devices&source=room", "", false},
		{team + "?view=authoring&action=reviewers", "", false},
		{team + "?view=detail&key=port&serial=ok&connection_id=live", "", true},
		{team + "?view=detail&key=port&serial=other&connection_id=live", "", false},
		{team, `{"action":"update"}`, true},
		{team, `{"action":"self_review"}`, false},
		{team, `{"action":"submit_script","board_sn":"ok","target":"board"}`, true},
		{team, `{"action":"submit_script","board_sn":"other","target":"board"}`, false},
		{team, `{"action":"submit_script","board_sn":"ok","target":"pc"}`, false},
		{"/api/task-start", action, true},
		{"/api/task-start", strings.Replace(action, "ok", "other", 1), false},
		{"/api/task-start", strings.Replace(action, "titanx", "local", 1), false},
		{"/api/task-start", strings.Replace(action, "board-test", "serial-command", 1), false},
		{"/api/board-test-cases", `{"action":"create"}`, false},
	} {
		method := "GET"
		if tc.body != "" {
			method = "POST"
		}
		r := httptest.NewRequest(method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("X-DeckLab-Actor", "shared-agent/1234567890abcdef")
		r.Header.Set("X-DeckLab-Owner", "0")
		r.Header.Set("X-DeckLab-Grant-Generation", "0")
		r.Header.Set("X-DeckLab-Case-Debug", `{"serial":"ok"}`)
		got, err := parseRequest(r)
		if (err == nil) != tc.ok || err == nil && (got.caseDebug == nil || got.owner || got.caseAuthor || got.maintainLabel) {
			t.Fatal(tc, err)
		}
		r.Header.Set("X-DeckLab-Case-Author", "1")
		if _, err := parseRequest(r); err == nil {
			t.Fatal("mixed grants accepted")
		}
	}
}
