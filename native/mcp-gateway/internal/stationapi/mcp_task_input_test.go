package stationapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	selectionTarget = "aabbccddeeff001122334456"
	selectionLoader = "aabbccddeeff001122334457"
	selectionPlan   = "aabbccddeeff001122334458"
	selectionLayout = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func waitingMCPWorkspace() Object {
	return Object{
		"id": taskID, "kind": "flash", "state": "running", "cancel_requested": false,
		"progress": Object{"phase": "awaiting-selection"}, "board_targets": []any{serial},
		"flash_targets": []any{Object{"target_id": selectionTarget, "generation": generation}},
		"flash": Object{
			"operation": "nor-workspace", "attempt_id": taskID, "request_serial": serial,
			"target_id": selectionTarget, "target_generation": generation,
			"selection_workspace": true, "dispatch_issued": false, "recovery_required": false, "plan_id": "",
			"selection_layout": selectionLayout, "selection_deadline": json.Number("4102444800"),
			"inspection": Object{"layout_digest": selectionLayout}, "nor_before": Object{"layout_digest": selectionLayout},
		},
	}
}

func selectionKey(t *testing.T, task Object) string {
	t.Helper()
	forms := MCPTaskInput(task)
	if len(forms) != 1 || !reflect.DeepEqual(forms, MCPTaskInput(task)) {
		t.Fatalf("expected one stable form, got %v", forms)
	}
	for key := range forms {
		req := obj(forms, key)
		params := obj(req, "params")
		schema := obj(params, "requestedSchema")
		if !requestID.MatchString(key) || req["method"] != "elicitation/create" || params["mode"] != "form" ||
			schema["type"] != "object" || !reflect.DeepEqual(schema["required"], []string{"plan_id", "approved"}) ||
			has(obj(obj(schema, "properties"), "approved"), "default") {
			t.Fatal("invalid form", req)
		}
		for _, field := range []string{"preview_flash_selection", taskID, selectionTarget, selectionLayout} {
			if !strings.Contains(str(params, "message"), field) {
				t.Fatalf("missing %s in form", field)
			}
		}
		return key
	}
	return ""
}

func TestMCPTaskInputRequiresLiveStorageWorkspace(t *testing.T) {
	row := waitingMCPWorkspace()
	key := selectionKey(t, row)
	obj(row, "progress")["phase"] = "reading-payload-metadata"
	if selectionKey(t, row) != key {
		t.Fatal("preview progress lost the outstanding form")
	}
	for _, reason := range []string{"cancelled", "ended", "starting", "other-kind", "wrong-attempt", "inventory", "missing-usb",
		"wrong-generation", "unobserved", "stale-loader", "board", "layout", "snapshot", "expired", "issued", "recovery", "plan", "answered"} {
		t.Run(reason, func(t *testing.T) {
			task := waitingMCPWorkspace()
			f := obj(task, "flash")
			switch reason {
			case "cancelled":
				task["cancel_requested"] = true
			case "ended":
				task["state"] = "completed"
			case "starting":
				obj(task, "progress")["phase"] = "reading-nor"
				delete(f, "selection_deadline")
			case "other-kind":
				task["kind"] = "flash-preview"
			case "wrong-attempt":
				f["attempt_id"] = selectionPlan
			case "inventory":
				f["operation"] = "storage-inventory"
			case "missing-usb":
				delete(task, "flash_targets")
			case "wrong-generation":
				f["target_generation"] = selectionLoader
			case "unobserved":
				f["bootrom_workspace"] = true
				f["prepared_target_generation"] = selectionLoader
			case "stale-loader":
				f["bootrom_workspace"], f["prepared_loader_observed"] = true, true
				f["prepared_target_generation"] = generation
			case "board":
				task["board_targets"] = []any{"SIBLING"}
			case "layout":
				f["selection_layout"] = strings.Repeat("0", 64)
			case "snapshot":
				delete(f, "nor_before")
			case "expired":
				f["selection_deadline"] = json.Number("1")
			case "issued":
				f["dispatch_issued"] = true
			case "recovery":
				f["recovery_required"] = true
			case "plan":
				f["plan_id"] = selectionPlan
			case "answered":
				f["selection_request"] = Object{"request_id": key}
			}
			if MCPTaskInput(task) != nil {
				t.Fatal("unexpected form")
			}
			cancel, err := new(Session).UpdateMCPTaskInput(t.Context(), task, Object{key: Object{"action": "cancel"}})
			if cancel || err != nil {
				t.Fatal("processed stale response", cancel, err)
			}
		})
	}
}

func TestMCPTaskInputResponses(t *testing.T) {
	task := waitingMCPWorkspace()
	key := selectionKey(t, task)
	for _, tc := range []struct {
		name            string
		response        any
		cancel, invalid bool
	}{
		{"decline", Object{"action": "decline"}, true, false},
		{"cancel", Object{"action": "cancel"}, true, false},
		{"no-approval", Object{"action": "accept", "content": Object{"plan_id": selectionPlan, "approved": false}}, true, false},
		{"wrong-shape", "accept", false, true},
		{"unknown-action", Object{"action": "yes"}, false, true},
		{"no-content", Object{"action": "accept"}, false, true},
		{"missing-approval", Object{"action": "accept", "content": Object{"plan_id": selectionPlan}}, false, true},
		{"missing-plan", Object{"action": "accept", "content": Object{"approved": true}}, false, true},
		{"bad-plan", Object{"action": "accept", "content": Object{"plan_id": "latest", "approved": true}}, false, true},
		{"bad-backup", Object{"action": "accept", "content": Object{"plan_id": selectionPlan, "approved": true, "retain_backup": "yes"}}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cancel, err := new(Session).UpdateMCPTaskInput(t.Context(), task, Object{key: tc.response})
			if cancel != tc.cancel || errors.Is(err, ErrMCPTaskInput) != tc.invalid || !tc.invalid && err != nil {
				t.Fatal(cancel, err)
			}
		})
	}
	f := obj(task, "flash")
	f["bootrom_workspace"] = true
	f["prepared_target_generation"], f["prepared_loader_observed"] = selectionLoader, true
	if selectionKey(t, task) == key {
		t.Fatal("changed USB attachment retained old form key")
	}
	cancel, err := new(Session).UpdateMCPTaskInput(t.Context(), task, Object{key: Object{"action": "decline"}})
	if cancel || err != nil {
		t.Fatal("interpreted superseded answer", cancel, err)
	}
}

func TestMCPTaskInputConfirmsOnlyReviewedWorkspace(t *testing.T) {
	for _, outcome := range []string{"success", "handoff", "lost-reply", "unconfirmed", "wrong-board", "stale-plan"} {
		t.Run(outcome, func(t *testing.T) {
			task, updated := waitingMCPWorkspace(), waitingMCPWorkspace()
			gen := generation
			if outcome == "handoff" {
				gen = selectionLoader
				for _, row := range []Object{task, updated} {
					f := obj(row, "flash")
					f["bootrom_workspace"] = true
					f["prepared_target_generation"], f["prepared_loader_observed"] = gen, true
				}
			}
			key := selectionKey(t, task)
			retain := outcome == "handoff"
			receipt := Object{"plan_id": selectionPlan, "request_id": key, "layout_digest": selectionLayout, "retain_backup": retain}
			obj(updated, "flash")["selection_request"] = receipt
			var posts, reads atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				switch r.Method + " " + r.URL.Path {
				case "GET /api/flash-capabilities":
					if q.Get("target_id") != selectionTarget || q.Get("target_generation") != gen || q.Get("serial") != serial {
						t.Error("changed USB target")
					}
					if outcome == "wrong-board" {
						json.NewEncoder(w).Encode(Object{"board_serial": "SIBLING"})
					} else {
						json.NewEncoder(w).Encode(Object{"board_serial": serial})
					}
					return
				case "POST /api/flash-selection":
					posts.Add(1)
					var m Object
					if json.NewDecoder(r.Body).Decode(&m) != nil || m["id"] != taskID || m["target_id"] != selectionTarget ||
						m["target_generation"] != gen || m["serial"] != serial || m["layout_digest"] != selectionLayout ||
						m["request_id"] != key || m["plan_id"] != selectionPlan || (m["retain_backup"] == true) != retain ||
						has(m, "execution_lease") || has(m, "selections") {
						t.Error("unsafe confirmation", m)
					}
					switch outcome {
					case "lost-reply", "unconfirmed":
						http.Error(w, "missing response", 502)
						return
					case "stale-plan":
						http.Error(w, "selection plan unavailable", 409)
						return
					}
				case "GET /api/task":
					reads.Add(1)
					if q.Get("id") != taskID || q.Get("target_id") != selectionTarget || q.Get("serial") != serial {
						t.Error("unscoped lookup")
					}
					if outcome == "unconfirmed" {
						json.NewEncoder(w).Encode(Object{"task": task})
						return
					}
				default:
					t.Error("unexpected route", r.URL.Path)
				}
				json.NewEncoder(w).Encode(Object{"task": updated})
			})
			content := Object{"plan_id": selectionPlan, "approved": true, "target_id": taskID, "request_id": request,
				"execution_lease": Object{"id": "ignored"}, "selections": []any{"ignored"}}
			if retain {
				content["retain_backup"] = true
			}
			responses := Object{"obsolete": Object{"action": "cancel"}, key: Object{"action": "accept", "content": content}}
			cancel, err := s.UpdateMCPTaskInput(t.Context(), task, responses)
			var f *Failure
			switch outcome {
			case "wrong-board", "unconfirmed", "stale-plan":
				if !errors.As(err, &f) || outcome == "wrong-board" && f.Detail["code"] != "usb-target-serial-mismatch" ||
					outcome == "unconfirmed" && f.Detail["code"] != "flash-confirmation-unconfirmed" || outcome == "stale-plan" && f.Status != 409 {
					t.Fatal("wrong error", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				cancel, err = s.UpdateMCPTaskInput(t.Context(), updated, responses)
				if err != nil {
					t.Fatal("unexpected error on retry", err)
				}
			}
			if cancel || posts.Load() > 1 || (posts.Load() == 0) != (outcome == "wrong-board") ||
				reads.Load() > 1 || (reads.Load() == 1) != (outcome == "lost-reply" || outcome == "unconfirmed") {
				t.Fatal(cancel, posts.Load(), reads.Load())
			}
		})
	}
}
