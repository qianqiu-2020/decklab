package stationcases

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func fixturePlatform(t *testing.T, handler func(*http.Request, object) any) *Platform {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "sample" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected platform request")
		}
		var body object
		if r.Method == "POST" {
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid request body")
			}
		}
		data := handler(r, body)
		switch data {
		case "drop":
			conn, _, e := w.(http.Hijacker).Hijack()
			if e != nil {
				t.Error(e)
				return
			}
			conn.Close()
		case "denied":
			w.WriteHeader(http.StatusForbidden)
		case "redirect":
			http.Redirect(w, r, "/unexpected", http.StatusFound)
		case "duplicate":
			io.WriteString(w, `{"code":20000,"code":20000,"data":null}`)
		default:
			json.NewEncoder(w).Encode(object{"code": 20000, "data": data})
		}
	}))
	t.Cleanup(server.Close)
	p, e := NewPlatform(server.URL, "sample")
	if e != nil {
		t.Fatal(e)
	}
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	p.client.Transport = transport
	return p
}
func TestCaseCredentials(t *testing.T) {
	for _, origin := range []string{"http://example.test", "https://user@example.test", "https://example.test/path", "https://example.test:65536", "https://example.test?x=1", "https://example.test#fragment"} {
		if _, e := NewPlatform(origin, "sample"); e == nil {
			t.Fatal("invalid origin")
		}
	}
	for _, token := range []string{"", "x\n", "x\r\nexample", "Ω", strings.Repeat("a", 4097)} {
		if _, e := NewPlatform("https://example.test", token); e == nil {
			t.Fatal("invalid credential accepted")
		}
	}
	base := t.TempDir()
	config := filepath.Join(base, "settings.json")
	file := filepath.Join(base, "token")
	if e := os.WriteFile(file, []byte("sample\n"), 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("DECKLAB_TEST_PLATFORM_URL", "https://example.test")
	t.Setenv("DECKLAB_TEST_PLATFORM_TOKEN_FILE", file)
	paths := Workbench{Base: base, GUI: base}
	p, e := paths.Configured(config)
	if e != nil || p.token != "sample" {
		t.Fatal("private file", e)
	}
	alias, e := NewPlatform("https://EXAMPLE.test:443/", "replacement")
	if e != nil || alias.Fingerprint() != p.Fingerprint() {
		t.Fatal("same site with rotated token")
	}
	if e = os.WriteFile(config, []byte(`{"version":1,"environment":{"TEAM_CATALOGUE_URL":"","TEAM_CATALOGUE_TOKEN":""},"documents":{}}`), 0600); e != nil {
		t.Fatal(e)
	}
	if p, e = paths.Configured(config); e != nil || p != nil {
		t.Fatal("disabled settings ignored", e)
	}
	personal := []byte(`{"mode":"personal","node_id":"pc-test","slots":{"1":"ONE"},"api_url":"https://example.test","broker":"ssl://example.test:8883","mcp_token":"example-mcp","agent_key":"example-node"}`)
	if e = os.WriteFile(paths.PersonalPath(), personal, 0600); e != nil {
		t.Fatal(e)
	}
	if p, e = paths.Configured(config); e != nil || p == nil || !p.Personal() || p.token != "example-mcp" {
		t.Fatal("personal profile did not take precedence", e)
	}
	if e = os.Remove(config); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(paths.PersonalPath(), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	if p, e = paths.Configured(config); e == nil || p != nil {
		t.Fatal("malformed personal profile fell back to laboratory credentials")
	}
	if e = os.Remove(paths.PersonalPath()); e != nil {
		t.Fatal(e)
	}
	if p, e = paths.Configured(config); e != nil || p == nil || p.Personal() || p.token != "sample" {
		t.Fatal("laboratory credentials not restored", e)
	}
}
func TestCaseBrowse(t *testing.T) {
	var calls atomic.Int32
	p := fixturePlatform(t, func(r *http.Request, b object) any {
		calls.Add(1)
		switch r.URL.RequestURI() {
		case "/api/caseInfo/page":
			if b["caseName"] != "demo" || b["pageNo"] != float64(2) || b["pageSize"] != float64(20) {
				t.Error("bad pagination")
			}
			items := []object{}
			for _, status := range []any{0, 1, 2, 3, nil, true} {
				items = append(items, object{"id": 1, "caseName": "demo", "caseCode": "X", "isAutomated": true, "isAutomationCompleted": true, "reviewStatus": status, "private": "hidden"})
			}
			return object{"total": len(items), "list": items}
		case "/api/caseGroup/list":
			return []object{{"id": 1, "groupName": "sample"}}
		case "/api/caseGroup/case/1":
			return []object{{"caseGroupId": 1, "caseId": 2, "caseName": "demo", "caseCode": "X", "times": 1, "executeOrder": 0}}
		case "/api/caseInfo/2":
			return object{"id": 2, "caseName": "demo", "caseCode": "X", "reviewStatus": 2, "testPreCondition": "ready"}
		case "/api/caseInfo/caseStep?caseId=2":
			return []object{{"caseId": 2, "stepInfo": "echo hello", "expectedResult": "hello"}}
		case "/api/caseInfo/3":
			return "redirect"
		case "/api/caseInfo/4":
			return "duplicate"
		}
		t.Error("unexpected route")
		return nil
	})
	ctx := t.Context()
	result, e := p.Browse(ctx, url.Values{"view": {"cases"}, "name": {" demo "}, "page": {"2"}})
	if e != nil {
		t.Fatal(e)
	}
	for i, item := range result["cases"].([]object) {
		if item["runnable"] != (i < 3) || item["reviewed"] != (i == 2) || item["private"] != nil {
			t.Fatal("wrong review status")
		}
	}
	for _, view := range []string{"members", "groups"} {
		if _, e = p.Browse(ctx, url.Values{"view": {view}, "id": {"1"}}); e != nil {
			t.Fatal(e)
		}
	}
	row, e := p.Detail(ctx, 2)
	if e != nil || row["prerequisite"] != "ready" || row["runnable"] != false || len(row["steps"].([]object)) != 1 {
		t.Fatal("case detail", e)
	}
	for _, id := range []int64{3, 4} {
		if _, e = p.Detail(ctx, id); e == nil {
			t.Fatal("accepted invalid response")
		}
	}
	if calls.Load() != 7 {
		t.Fatal("unexpected retry")
	}
}
func TestCasePlatformPlan(t *testing.T) {
	var starts atomic.Int32
	var mismatch atomic.Bool
	var oldTimeout atomic.Bool
	var mu sync.Mutex
	var info object
	p := fixturePlatform(t, func(r *http.Request, b object) any {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.RequestURI() {
		case "/api/userInfo/detail":
			return object{"id": 1}
		case "/api/taskInfo/saveOrUpdate":
			info = b["taskInfo"].(object)
			info["id"] = 23
			if info["timeoutMinutes"] != float64(10080) {
				t.Errorf("lab plan timeout = %v", info["timeoutMinutes"])
			}
			if info["projectLabel"] != "Demo" || info["remark"] != "retry" || len(b["taskDevices"].([]any)) != 1 {
				t.Error("plan not pinned")
			}
			return object{"id": 23}
		case "/api/taskInfo/taskDevice/list/23":
			return []object{{"deviceId": "CODE"}}
		case "/api/taskInfo/taskCase/list/23":
			return []object{{"caseId": 5, "times": 2, "id": 42}}
		case "/api/taskInfo/23":
			copy := object{}
			for k, v := range info {
				copy[k] = v
			}
			copy["status"] = 0
			if starts.Load() > 0 {
				copy["status"] = 2
			}
			if mismatch.Load() {
				copy["autoCommitBug"] = true
			}
			if oldTimeout.Load() {
				copy["timeoutMinutes"] = 60
			}
			return copy
		case "/api/taskInfo/start?taskId=23":
			starts.Add(1)
			return "drop"
		case "/api/taskInfo/listJob/page":
			return object{"total": 1, "list": []object{{"id": "job", "deviceId": "CODE", "taskId": 23}}}
		case "/api/task/record/job/job":
			index := 1
			if mismatch.Load() {
				index = 2
			}
			return []object{{"jobId": "job", "taskCaseId": 42, "index": 2, "status": -1}, {"jobId": "job", "taskCaseId": 42, "index": index, "status": 1}}
		}
		t.Error("unexpected plan call")
		return nil
	})
	ctx := t.Context()
	plan := Plan{Name: "DeckLab-demo", Code: "CODE", CaseID: 5, Rounds: 2, Remark: "retry"}
	id, e := p.Create(ctx, plan, "Demo")
	if e != nil || id != 23 {
		t.Fatal("save", e)
	}
	plan.ID = id
	mismatch.Store(true)
	if _, _, e = p.Verify(ctx, plan, false); e == nil {
		t.Fatal("unverified task options")
	}
	mismatch.Store(false)
	oldTimeout.Store(true)
	if _, _, e := p.Verify(ctx, plan, false); e == nil {
		t.Fatal("accepted shortened lab plan")
	}
	oldTimeout.Store(false)
	remote, _, e := p.Verify(ctx, plan, false)
	if e != nil || remote != 42 {
		t.Fatal("readback", e)
	}
	if e = p.Start(ctx, plan.ID); e != nil || starts.Load() != 1 {
		t.Fatal("lost start receipt", e)
	}
	oldTimeout.Store(true)
	if _, state, e := p.Verify(ctx, plan, true); e != nil || state != 2 {
		t.Fatal("recovery", e)
	}
	rows, e := p.Records(ctx, plan, remote)
	if e != nil || rows[0]["status"] != "passed" || rows[1]["status"] != "failed" {
		t.Fatal("round order", e)
	}
	mismatch.Store(true)
	if _, e = p.Records(ctx, plan, remote); e == nil {
		t.Fatal("duplicate round")
	}
}
func TestCasePlatformMappingAndRetry(t *testing.T) {
	ctx := t.Context()
	var changed atomic.Bool
	p := fixturePlatform(t, func(r *http.Request, b object) any {
		row := object{"code": "A", "deviceId": "node:1", "serial": "usb:2-3", "state": "idle", "project": "Demo", "nodeId": 9, "remoteComserver": 100, "remoteCom": 1, "noDispatch": true}
		switch r.URL.RequestURI() {
		case "/api/deviceNode/listVO":
			return []object{{"id": 9, "originNodeId": "node", "deviceBoards": []object{row}}}
		case "/api/deviceBoard/listVO":
			if changed.Load() {
				row["remoteCom"] = 2
			}
			return object{"total": 1, "list": []object{row}}
		case "/api/task/record/job/job":
			return []object{{"id": 14, "jobId": "job", "taskId": 4, "taskCaseId": 3, "index": 2, "status": -1, "decklabUrl": "https://example.test/#device=board"}}
		case "/api/taskInfo/4":
			return object{"id": 4, "status": 2}
		case "/api/taskInfo/taskCase/list/4":
			return []object{{"id": 3, "caseId": 17}}
		case "/api/deviceLog/testJobLog":
			return []object{{"jobId": "job", "caseOnlyId": "3", "round": 2, "log": "ok"}}
		}
		t.Error("unexpected query")
		return nil
	})
	w := object{"node_id": "node", "slots": object{"1": "board"}, "lab_id": json.Number("1"), "api_url": p.origin}
	m, known, e := p.commissioned(ctx, t.TempDir(), "board", w)
	if e != nil || !known || m == nil {
		t.Fatal("mapping", e)
	}
	if _, delegated, e := p.Match(ctx, m, "board", "2-3", false); e != nil || !delegated {
		t.Fatal("missing Edge reservation", e)
	}
	changed.Store(true)
	if _, _, e = p.Match(ctx, m, "board", "2-3", false); e == nil {
		t.Fatal("changed COM accepted")
	}
	w["paused_slots"] = []any{"1"}
	if _, _, e = p.commissioned(ctx, t.TempDir(), "board", w); e == nil {
		t.Fatal("paused board accepted")
	}
	ref := object{"job_id": "job", "plan_id": "4", "record_id": "14"}
	if _, e = p.Retry(ctx, "other", ref); e == nil {
		t.Fatal("failure belongs to a different board")
	}
	if origin, e := p.Retry(ctx, "board", ref); e != nil || origin["case_id"] != int64(17) {
		t.Fatal("retry", e)
	}
	if _, _, e = p.Logs(ctx, "job", 3, 1, "case"); e == nil {
		t.Fatal("wrong log scope")
	}
	if rows, _, e := p.Logs(ctx, "job", 3, 2, "case"); e != nil || len(rows) != 1 {
		t.Fatal("missing logs", e)
	}
}

func TestCasePlanAndEnrollmentIdentity(t *testing.T) {
	var calls atomic.Int32
	p := fixturePlatform(t, func(r *http.Request, body object) any {
		calls.Add(1)
		switch r.URL.Path {
		case "/api/deviceNode/add":
			return "denied"
		case "/api/taskInfo/9":
			return object{"id": 8, "status": 2}
		default:
			t.Error("unexpected platform call")
			return nil
		}
	})
	if _, e := p.State(t.Context(), 9); !errors.Is(e, ErrPlanState) {
		t.Fatal("accepted another plan's status")
	}
	var denied *HTTPError
	if e := p.Register(t.Context(), "/deviceNode/add", object{}); !errors.As(e, &denied) || denied.Status != 403 {
		t.Fatal("upstream permission denial lost")
	}
	if e := p.Register(t.Context(), "/taskInfo/start", object{}); e == nil || calls.Load() != 2 {
		t.Fatal("unexpected write or automatic retry")
	}
}
func TestCaseWorkbenchSource(t *testing.T) {
	dir := t.TempDir()
	w := Workbench{Base: dir, System: filepath.Join(dir, "system.json"), GUI: dir}
	if e := os.WriteFile(w.System, []byte(`{"node_id":"station","first_com":1,"slots":{"1":"ONE"}}`), 0640); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(w.ConfigPath(), []byte(`{"node_id":"other"}`), 0600); e != nil {
		t.Fatal(e)
	}
	extra := `{"station":[null,null,null,"station",1],"boards":{"2":{"serial":"TWO","project":"K1"}},"paused_slots":["1"]}`
	if e := os.WriteFile(w.Additions(), []byte(extra), 0600); e != nil {
		t.Fatal(e)
	}
	cfg, _, e := w.Read()
	if e != nil || cfg["node_id"] != "station" || cfg["slots"].(object)["2"] != "TWO" || cfg["projects"].(object)["2"] != "K1" {
		t.Fatal("incorrect merge", e)
	}
	if e = os.WriteFile(w.Additions(), []byte(strings.Replace(extra, "station\",1", "other\",1", 1)), 0600); e != nil {
		t.Fatal(e)
	}
	cfg, _, e = w.Read()
	if e != nil || cfg["slots"].(object)["2"] != nil {
		t.Fatal("applied another station's overlay")
	}
	for _, mode := range []os.FileMode{0644, 0660} {
		if e := os.Chmod(w.System, mode); e != nil {
			t.Fatal(e)
		}
		cfg, _, err := w.Read()
		if runtime.GOOS == "windows" {
			if err != nil || cfg["node_id"] != "station" {
				t.Fatalf("Windows system file rejected or replaced by GUI settings: %v", err)
			}
		} else if !errors.Is(err, configError) {
			t.Fatalf("expected system file mode %04o to be rejected, got %v", mode, err)
		}
	}
	if runtime.GOOS == "windows" {
		base := t.TempDir()
		user := Paths(base)
		if user.System != "" || user.ConfigPath() != filepath.Join(base, "titanx", "titanx.json") {
			t.Fatal("expected a per-user Windows workbench")
		}
		if err := os.Mkdir(user.GUI, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(user.ConfigPath(), []byte(`{"node_id":"local"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if cfg, _, err := user.Read(); err != nil || cfg["node_id"] != "local" {
			t.Fatalf("failed to read Windows user configuration: %v", err)
		}
	}
}
