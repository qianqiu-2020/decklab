//go:build decklab_registry_slice

package stationvisual

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fixture(t *testing.T, items ...Object) *Service {
	t.Helper()
	s := &Service{}
	s.Init(t.TempDir(), t.TempDir(), false)
	if len(items) == 0 {
		items = []Object{{"id": "CHECK", "title": "图形测试", "steps": "读取画面", "assertion": "桌面出现", "session": "desktop", "desktop": "observe"}}
	}
	if err := saveJSON(filepath.Join(s.base, "visual-cases.json"), Object{"gui_checks": items}); err != nil {
		t.Fatal(err)
	}
	return s
}

func wantStatus(t *testing.T, e error, status int) {
	t.Helper()
	var issue *Error
	if !errors.As(e, &issue) || issue.Status != status {
		t.Fatalf("expected HTTP %d, got %v", status, e)
	}
}

func testBoard() Object {
	return Object{"key": "demo", "serial": "example-board", "connection_id": "current"}
}

func TestVisualNativeCatalogueAndAccount(t *testing.T) {
	s := fixture(t)
	catalog, e := s.Catalogue()
	if e != nil {
		t.Fatal(e)
	}
	if len(rows(catalog["cases"])) != 1 || len(str(catalog, "revision")) != 64 {
		t.Fatal("missing catalog revision")
	}
	add := Object{"title": "浏览器", "steps": "打开", "assertion": "图标可见", "input_limits": Object{"click_desktop": 2}}
	c, e := s.SaveCase(add)
	if e != nil || c["desktop"] != "interact" || integer(c["version"]) != 1 {
		t.Fatal("failed to save policy", e)
	}
	add["case_id"] = c["id"]
	add["version"] = 1
	delete(add, "input_limits")
	ed, e := s.SaveCase(add)
	if e != nil || integer(obj(ed, "input_limits")["click_desktop"]) != 2 {
		t.Fatal("lost stored policy", e)
	}
	_, e = s.SaveCase(add)
	wantStatus(t, e, 409)
	add["version"], add["desktop"], add["input_limits"] = 2, "observe", Object{"click_desktop": 1}
	_, e = s.SaveCase(add)
	wantStatus(t, e, 400)
	add["input_limits"] = nil
	if _, e = s.SaveCase(add); e != nil {
		t.Fatal(e)
	}
	next, e := s.Catalogue()
	if e != nil || next["revision"] == catalog["revision"] || len(rows(next["cases"])) != 2 {
		t.Fatal("catalogue did not change", e)
	}
	serial := str(testBoard(), "serial")
	secret := uid()
	change := Object{"action": "save", "username": "demo", "password": secret, "allow_mcp": false, "expected_revision": ""}
	public, e := s.Account(serial, true, change)
	if e != nil || public["password_saved"] != true {
		t.Fatal("failed to save account", e)
	}
	// Windows permissions come from the directory ACL, not Unix mode bits.
	if info, err := os.Lstat(s.accountPath(serial)); err != nil || !info.Mode().IsRegular() ||
		runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatal("unsafe file mode")
	}
	_, e = s.Account(serial, true, change)
	wantStatus(t, e, 409)
	change["password"], change["allow_mcp"], change["expected_revision"] = "", true, public["revision"]
	revised, e := s.Account(serial, true, change)
	if e != nil || revised["revision"] == public["revision"] || revised["allow_mcp"] != true {
		t.Fatal("elevation update failed", e)
	}
	delegated, e := s.Account(serial, false, nil)
	if e != nil || delegated["username"] != nil || delegated["revision"] != nil || delegated["can_edit"] != false {
		t.Fatal("delegated account data leaked")
	}
	raw, _ := json.Marshal([]Object{public, revised, delegated})
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatal("password exposed")
	}
	_, e = s.Account(serial, true, Object{"action": "remove", "expected_username": "different"})
	wantStatus(t, e, 409)
	result, e := s.Account(serial, true, Object{"action": "remove", "expected_username": "demo"})
	if e != nil || result["password_saved"] != false {
		t.Fatal("credential not removed")
	}
}

func TestVisualNativeDraft(t *testing.T) {
	output, e := Draft(t.Context(), Object{"description": "测试桌面"}, "test", func(ctx context.Context, p Object) (Object, error) {
		if len(rows(p["tools"])) != 1 {
			t.Fatal("unexpected tools")
		}
		return Object{"choices": []Object{{"message": Object{"tool_calls": []Object{{"function": Object{"name": "record_case_definition", "arguments": `{"title":"桌面","steps":"观察","assertion":"不是黑屏"}`}}}}}}}, nil
	})
	if e != nil || output["title"] != "桌面" {
		t.Fatal("draft failed", e)
	}
}

func TestVisualNativeRegistration(t *testing.T) {
	s := fixture(t)
	catalog, _ := s.Catalogue()
	board := testBoard()
	req := Object{"run_id": uid(), "stage": "desktop", "revision": catalog["revision"], "case_id": "CHECK", "execution_lease": Object{"id": uid(), "token": uid(), "generation": 1}}
	first, receipt, e := s.begin(req, "agentA", board, false)
	if e != nil {
		t.Fatal(e)
	}
	if obj(receipt, "external_lease")["token"] != nil || receipt["principal"] != nil {
		t.Fatal("private fields returned")
	}
	dup, _, e := s.begin(req, "agentA", board, false)
	if dup != nil || e != nil {
		t.Fatal("repeated request was not resolved from original")
	}
	mismatch := maps.Clone(req)
	mismatch["case_id"] = "OTHER"
	_, _, e = s.begin(mismatch, "agentA", board, false)
	wantStatus(t, e, 409)
	_, _, e = s.begin(req, "agentB", board, false)
	wantStatus(t, e, 404)
	other := maps.Clone(req)
	other["run_id"] = uid()
	_, _, e = s.begin(other, "agentA", board, false)
	wantStatus(t, e, 409)
	id := str(req, "run_id")
	reloaded := &Service{}
	reloaded.Init(s.base, s.root, false)
	current, e := reloaded.Status(id, "agentA", "")
	if e != nil || current["state"] != "interrupted" {
		t.Fatal("missing restart recovery", e)
	}
	first.record["results"] = []Object{{"id": "CHECK", "verdict": "FAIL"}}
	if e = first.finish(); e != nil {
		t.Fatal(e)
	}
	history, e := s.History(str(board, "serial"), "")
	if e != nil || len(rows(history["runs"])) != 1 {
		t.Fatal("history missing")
	}
	_, e = s.Status(id, "web", "other")
	wantStatus(t, e, 404)
	_, e = s.Status(strings.Repeat("../", 10), "web", "")
	wantStatus(t, e, 400)
}
