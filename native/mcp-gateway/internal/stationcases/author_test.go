package stationcases

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func authorCreateBody() object {
	d := definitionForm()
	delete(d, "projects")
	d["request_id"] = strings.Repeat("b", 32)
	d["action"] = "create"
	return d
}

func TestCaseAuthorReadsOnlyCurrentDefinition(t *testing.T) {
	p := personalFixture(t, func(name string, args object) any {
		if name != "getCase" {
			t.Error("unexpected tool")
		}
		return definitionDetail(2, true)
	})
	var a Authoring
	q := url.Values{"view": {"authoring"}, "action": {"case"}, "case_code": {definitionCode}}
	d, e := a.ByAgent(t.Context(), p, LocalPaths(t.TempDir()), "fixture", q, nil)
	item, _ := d["case"].(object)
	if e != nil || item["case_code"] != definitionCode || item["owner"] != nil || item["review_comment"] != nil || d["has_draft"] != true || d["draft"] != nil || d["self_review"] != nil || d["revision"] != nil {
		t.Fatal("unexpected public definition", e, d)
	}
}

func TestAgentDefinitionReceiptsArePrivate(t *testing.T) {
	var calls atomic.Int32
	p := personalFixture(t, func(name string, args object) any {
		if name == "listCaseLabelDictionary" {
			return definitionDictionary()
		}
		if name != "createCase" || calls.Add(1) != 1 {
			t.Error("unexpected upstream call", name)
		}
		return object{"success": true, "caseId": 42, "caseCode": definitionCode, "effective": true}
	})
	var a Authoring
	ctx, w, d := t.Context(), LocalPaths(t.TempDir()), authorCreateBody()
	q := url.Values{"view": {"authoring"}, "action": {"receipt"}, "request_id": {str(d["request_id"])}}
	if reply, e := a.ByAgent(ctx, p, w, "agent-one", nil, d); e != nil || reply["effective"] != true {
		t.Fatal(reply, e)
	}
	if _, e := a.ByAgent(ctx, p, w, "agent-one", q, nil); e != nil {
		t.Fatal(e)
	}
	if _, e := a.Read(ctx, p, w, q); e != nil {
		t.Fatal(e)
	}
	if _, e := a.ByAgent(ctx, p, w, "agent-two", q, nil); e == nil {
		t.Fatal("read another grant's receipt")
	}
	if _, e := a.ByAgent(ctx, p, w, "agent-two", nil, d); e == nil {
		t.Fatal("replayed another grant's creation")
	}
	for _, action := range []string{"submit_review", "self_review", "submit_script"} {
		if _, e := a.ByAgent(ctx, p, w, "agent-one", nil, object{"action": action}); e == nil {
			t.Fatal(action)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("definition replayed")
	}
}

func TestCreatedDefinitionReviewPolicy(t *testing.T) {
	for _, tc := range []struct {
		name       string
		wire, want any
		message    string
	}{
		{"effective", true, true, "无需送审"},
		{"pending", false, false, "等待提交评审"},
		{"legacy", nil, nil, "查询评审状态"},
		{"malformed", "false", nil, "查询评审状态"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			p := personalFixture(t, func(name string, args object) any {
				if name == "listCaseLabelDictionary" {
					return definitionDictionary()
				}
				if name != "createCase" || calls.Add(1) != 1 {
					t.Error("unexpected call", name)
				}
				out := object{"success": true, "caseId": 42, "caseCode": definitionCode}
				if tc.wire != nil {
					out["effective"] = tc.wire
				}
				return out
			})
			var a Authoring
			ctx, w, d := t.Context(), LocalPaths(t.TempDir()), authorCreateBody()
			first, err := a.Submit(ctx, p, w, d, nil)
			if err != nil {
				t.Fatal(err)
			}
			q := url.Values{"view": {"authoring"}, "action": {"receipt"}, "request_id": {str(d["request_id"])}}
			saved, err := a.Read(ctx, p, w, q)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range []object{first, saved} {
				value, known := r["effective"]
				if known != (tc.want != nil) || value != tc.want || r["state"] != "accepted" || r["case_code"] != definitionCode || !strings.Contains(str(r["message"]), tc.message) {
					t.Fatal(r)
				}
			}
			if calls.Load() != 1 {
				t.Fatal("must create exactly once")
			}
		})
	}
}

func TestAuthoringRecovery(t *testing.T) {
	for _, state := range []string{"accepted", "rejected", "unknown"} {
		t.Run(state, func(t *testing.T) {
			var calls atomic.Int32
			started, finish := make(chan struct{}), make(chan struct{})
			p := personalFixture(t, func(name string, args object) any {
				if name == "listCaseLabelDictionary" {
					return definitionDictionary()
				}
				if name != "createCase" || calls.Add(1) != 1 {
					t.Error("unexpected upstream request", name)
					return object{}
				}
				close(started)
				<-finish
				switch state {
				case "accepted":
					return object{"success": true, "caseId": 42, "caseCode": definitionCode}
				case "rejected":
					return object{"success": false, "message": "private-field"}
				default:
					return object{"success": true}
				}
			})
			var author Authoring
			ctx, w, d := t.Context(), LocalPaths(t.TempDir()), authorCreateBody()
			id := str(d["request_id"])
			q := url.Values{"view": {"authoring"}, "action": {"receipt"}, "request_id": {id}}
			done := make(chan error, 1)
			go func() { _, e := author.Submit(ctx, p, w, d, nil); done <- e }()
			select {
			case e := <-done:
				t.Fatal("stopped before creating", e)
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			during, err := author.Read(ctx, p, w, q)
			duplicate, conflict := author.Submit(ctx, p, w, d, nil)
			close(finish)
			e := <-done
			if err != nil || during["state"] != "pending" || conflict == nil || duplicate["state"] != "pending" {
				t.Fatal("concurrent request did not stay pending")
			}
			if (e == nil) != (state == "accepted") {
				t.Fatal("wrong submission result", e)
			}
			// Reopen on a new collector, including a request whose remote write
			// returned no usable ID. Re-reading it must never issue another POST.
			var other Authoring
			reply, err := other.Read(ctx, p, w, q)
			if err != nil || reply["state"] != state || reply["request_id"] != id || reply["action"] != "create" {
				t.Fatal("missing original state", reply, err)
			}
			if state == "accepted" && reply["case_code"] != definitionCode {
				t.Fatal("lost case code")
			}
			if got, e := other.Submit(ctx, p, w, d, nil); got["state"] != state || (e == nil) != (state == "accepted") {
				t.Fatal("lost original receipt", e)
			}
			d["name"] = "different"
			if _, e := other.Submit(ctx, p, w, d, nil); !errors.Is(e, authorConflict) {
				t.Fatal("changed request was not rejected")
			}
			rotated := *p
			rotated.token = "other-example"
			if _, e := other.Read(ctx, &rotated, w, q); !errors.Is(e, authorConflict) {
				t.Fatal("wrong account read another receipt")
			}
			if _, e := other.Submit(ctx, &rotated, w, d, nil); !errors.Is(e, authorConflict) {
				t.Fatal("token change repeated a submission")
			}
			raw, e := os.ReadFile(authorPath(w.Base, id))
			if e != nil || calls.Load() != 1 {
				t.Fatal("wrong number of upstream calls")
			}
			for _, secret := range []string{p.token, "private-field", "检查设置", "展开菜单"} {
				if bytes.Contains(raw, []byte(secret)) {
					t.Error("unnecessary data in receipt")
				}
			}
		})
	}
}

func TestAuthoringBoundaries(t *testing.T) {
	var a Authoring
	w := LocalPaths(t.TempDir())
	ctx := context.Background()
	p := personalFixture(t, func(name string, _ object) any {
		if name != "listReviewers" {
			t.Error("invalid request reached upstream", name)
		}
		return []object{{"username": "personal-test", "email": "example@example.test"}}
	})
	for _, q := range []url.Values{
		{"action": {"receipt"}, "request_id": {"../record"}},
		{"action": {"reviewers"}},
		{"action": {"options"}, "token": {"unexpected"}},
		{"action": {"submit_review"}},
		{"action": {"script"}, "case_code": {p.token}},
		{"action": {"devices", "devices"}},
	} {
		if _, e := a.Read(ctx, p, w, q); e == nil {
			t.Fatal("invalid author query accepted")
		}
	}
	for _, field := range []string{"url", "mcp_token", "name", "action", "request_id"} {
		d := authorCreateBody()
		d[field] = p.token
		if _, err := a.Submit(ctx, p, w, d, nil); err == nil {
			t.Fatal("invalid argument accepted", field)
		}
	}
	if _, e := os.Stat(authorPath(w.Base, str(authorCreateBody()["request_id"]))); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("wrote a receipt before checking fields")
	}
}
