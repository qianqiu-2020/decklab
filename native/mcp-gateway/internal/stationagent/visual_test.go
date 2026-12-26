//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestVisualStepBeforeAndCurrentFrames(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		compare, current, reportOnly bool
		count                        int
	}{
		{"standard", false, true, false, 1},
		{"team", true, true, false, 2},
		{"team-report", true, true, true, 2},
		{"missing-current", true, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, other, latest := NewID(), NewID(), NewID()
			m := simulatedModel(t, func(w http.ResponseWriter, body Object) {
				s := jsonText(body["messages"])
				limit := float64(1200)
				if tc.count == 2 {
					limit = 4096
				}
				if body["max_tokens"] != limit {
					t.Errorf("unexpected comparison budget: %v", body["max_tokens"])
				}
				if strings.Count(s, "data:image/png;base64,") != tc.count || strings.Contains(s, other) ||
					strings.Contains(s, "old-frame") || strings.Contains(s, latest) != tc.current ||
					strings.Contains(s, before) != (tc.count == 2) ||
					tc.count == 2 && strings.Index(s, before) > strings.Index(s, latest) {
					t.Error("wrong original or current frame in model request")
				}
				_ = json.NewEncoder(w).Encode(Object{"choices": []Object{{"message": Object{"content": ""}}}})
			})
			d := &DesktopTurn{Mode: "interact", CompareFirstInput: tc.compare, IntermediateScreenshots: []Object{
				{"frame": Object{"id": "old-frame"}, "png_base64": before}, {"png_base64": other},
			}}
			turn, err := m.Start(t.Context(), TurnOptions{Desktop: d, Assertion: "original items remain"})
			if err != nil {
				t.Fatal(err)
			}
			defer turn.Close()
			if tc.current {
				turn.frame, turn.image = "current-frame", latest
				d.frame = Object{"id": turn.frame, "width": 100, "height": 100}
			}
			if _, _, _, err := turn.request(t.Context(), turn.messages, tc.reportOnly); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Input(t.Context(), "click_desktop", Object{"frame_id": "old-frame", "x": 1, "y": 1}); err == nil {
				t.Fatal("comparison image became a valid input target")
			}
		})
	}
}

func TestAgentVisualProbeFailures(t *testing.T) {
	for _, tc := range []struct {
		name, finish, want string
		calls              []Object
	}{
		{"length", "length", "长度上限", nil},
		{"no tool", "stop", "指定的工具", nil},
		{"wrong image", "tool_calls", "颜色", []Object{{"function": Object{"name": "report_colors", "arguments": jsonText(Object{"colors": []string{"red", "red", "red", "red"}})}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			private := NewID()
			m := simulatedModel(t, func(w http.ResponseWriter, body Object) {
				calls.Add(1)
				if body["max_tokens"] != float64(1200) {
					t.Error("unexpected visual budget")
				}
				_ = json.NewEncoder(w).Encode(Object{"choices": []Object{{"finish_reason": tc.finish, "message": Object{"tool_calls": tc.calls, "content": private}}}})
			})
			e := m.Ready(t.Context())
			if e == nil || !strings.Contains(e.Error(), tc.want) || strings.Contains(e.Error(), private) || calls.Load() != 1 {
				t.Fatal("probe must reject without replaying the response", e)
			}
		})
	}
}

func TestAgentVisualReportOnly(t *testing.T) {
	for _, tc := range []struct {
		name, mode, reply, verdict, want string
		requests                         int32
	}{
		{"login-before-input", "interact", "SYSTEM_LOGIN_REQUIRED", "INCONCLUSIVE", "登录界面", 1},
		{"lock", "interact", "SCREEN_LOCKED", "INCONCLUSIVE", "手动解锁", 2},
		{"plain-text", "interact", "", "INCONCLUSIVE", "只返回了文字", 2},
		{"extra-input", "interact", "click_desktop", "INCONCLUSIVE", "补报一次", 2},
		{"missing-receipt", "interact", "Menu appeared", "INCONCLUSIVE", "输入回执", 2},
		{"recovered-verdict", "observe", "Menu appeared", "PASS", "Menu appeared", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			chats, chat, id := testChat(t, "visual")
			image, private := base64.StdEncoding.EncodeToString(originalImage(t)), NewID()
			var requests atomic.Int32
			m := simulatedModel(t, func(w http.ResponseWriter, body Object) {
				n := requests.Add(1)
				if !strings.Contains(jsonText(body), image) || strings.Contains(jsonText(body), private) {
					t.Error("expected the original screenshot without the unstructured reply")
				}
				msg := Object{"role": "assistant", "content": "PASS " + private}
				if n == 2 {
					tools := objects(body["tools"])
					if len(tools) != 1 || obj(tools[0]["function"])["name"] != "report_test_result" {
						t.Error("report-only request exposed another tool")
					}
				}
				if n == tc.requests {
					name, args := "report_test_result", Object{"verdict": "PASS", "reason": tc.reply}
					if tc.reply == "click_desktop" {
						name, args = tc.reply, Object{"frame_id": "f1", "x": 8, "y": 12}
					}
					if tc.reply != "" {
						msg["tool_calls"] = []Object{{"id": "report", "function": Object{"name": name, "arguments": jsonText(args)}}}
					}
				}
				_ = json.NewEncoder(w).Encode(Object{"choices": []Object{{"message": msg}}})
			})
			d := &DesktopTurn{Mode: tc.mode, SessionID: "session"}
			captures := 0
			d.Request = func(_ context.Context, path string, _ Object, _ bool) (Object, error) {
				if path != "/api/desktop/frame" || captures != 0 {
					t.Fatal("unexpected desktop action")
				}
				captures++
				return Object{"session": Object{"id": d.SessionID}, "frame": Object{"id": "f1", "width": 480, "height": 320}, "png_base64": image}, nil
			}
			turn, e := m.Start(ctx, TurnOptions{Desktop: d, Assertion: "visible", Chats: chats, TurnID: id})
			if e != nil {
				t.Fatal(e)
			}
			defer turn.Close()
			if _, e = turn.invoke(ctx, "capture_desktop", Object{}); e != nil {
				t.Fatal(e)
			}
			bridge := &caseBridge{turn: turn}
			history := Object{"messages": []any{turn.messages[0], turn.messages[1]}}
			if _, e = bridge.model(ctx, history); e != nil {
				t.Fatal(e)
			}
			if len(bridge.expected) > 0 {
				next := bridge.expected[0]
				if next.name != "report_test_result" {
					t.Fatal("queued an action during verdict recovery")
				}
				if _, e = bridge.tool(ctx, Object{"jsonrpc": "2.0", "method": "tools/call", "params": Object{"name": next.name, "arguments": next.args}}); e != nil {
					t.Fatal(e)
				}
			}
			if _, e = bridge.model(ctx, history); e != nil || requests.Load() != tc.requests || len(bridge.expected) != 0 {
				t.Fatal("retried after a terminal response")
			}
			result, e := turn.finish("")
			if e != nil || result["verdict"] != tc.verdict || !strings.Contains(str(result["answer"]), tc.want) {
				t.Fatal("unexpected visual result")
			}
			if e = chats.Finish(ctx, id, result, 200); e != nil {
				t.Fatal(e)
			}
			turnRecord, e := chats.Turn(ctx, chat, id)
			if e != nil || turnRecord["answer"] != result["answer"] || strings.Contains(jsonText(turnRecord), private) || strings.Contains(jsonText(turnRecord), "补报判定") != (tc.requests == 2) {
				t.Fatal("missing or unsafe replay")
			}
		})
	}
}

func TestAgentVisualMissingReport(t *testing.T) {
	for _, tc := range []struct {
		name, content, finish, want string
	}{
		{"empty", "", "stop", "没有返回内容"},
		{"truncated", "PASS", "length", "长度上限"},
		{"unconfirmed", "PASS", "stop", "勿重复操作"},
		{"limit", "", "", "轮模型调用上限"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := simulatedModel(t, func(w http.ResponseWriter, body Object) {
				_ = json.NewEncoder(w).Encode(Object{"choices": []Object{{"finish_reason": tc.finish, "message": Object{"content": tc.content}}}})
			})
			d := &DesktopTurn{Mode: "interact", InputUnconfirmed: tc.name == "unconfirmed"}
			turn, e := m.Start(t.Context(), TurnOptions{Desktop: d, Assertion: "visible"})
			if e != nil {
				t.Fatal(e)
			}
			defer turn.Close()
			if tc.name == "limit" {
				turn.requests = turn.limit
			}
			turn.image, turn.frame = "image", "frame"
			turn.remember(Object{"tool": "capture_desktop", "ok": true})
			turn.remember(Object{"tool": "click_desktop", "ok": true, "outcome": "acknowledged"})
			turn.remember(Object{"tool": "click_desktop", "ok": false, "outcome": "not-issued"})
			res, e := turn.Advance(t.Context(), "model")
			if e != nil || res["verdict"] != "INCONCLUSIVE" || !strings.Contains(str(res["answer"]), tc.want) ||
				!strings.Contains(str(res["answer"]), "1 帧截图，已确认 1 次输入") || strings.Contains(str(res["answer"]), "PASS") {
				t.Fatal("missing verdict became a claim or lost its evidence summary")
			}
		})
	}
}

func TestAgentVisualLoginBoundary(t *testing.T) {
	for _, setup := range []bool{false, true} {
		t.Run(fmt.Sprint("setup-", setup), func(t *testing.T) {
			d := &DesktopTurn{Mode: "interact", Serial: "board"}
			d.Request = func(_ context.Context, _ string, data Object, _ bool) (Object, error) {
				stage := "login"
				if data["initial_setup"] == true {
					stage = "initial"
				}
				return Object{"session": Object{"id": d.SessionID, "serial": d.Serial, "login_stage": stage}}, nil
			}
			if e := d.OpenReserved(t.Context(), setup, false); e != nil {
				t.Fatal(e)
			}
			turn, e := (&Model{}).Start(t.Context(), TurnOptions{Desktop: d, Assertion: "visible"})
			if e != nil {
				t.Fatal(e)
			}
			defer turn.Close()
			if strings.Contains(str(turn.messages[0]["content"]), desktopPrerequisite) == setup || turn.verdict != nil {
				t.Fatal("desktop and initial setup preconditions crossed")
			}
		})
	}
}

func TestVisualSystemPromptRechecksFrameWithoutChangingCaseResult(t *testing.T) {
	for _, name := range []string{"ordinary", "unsupported", "stale", "unconfirmed", "cancelled", "unchanged", "max", "not-requested", "not-verified", "login-screen"} {
		t.Run(name, func(t *testing.T) {
			chats, _, id := testChat(t, "visual")
			png := base64.StdEncoding.EncodeToString(originalImage(t))
			captures, attempts := 0, 0
			d := &DesktopTurn{Mode: "interact", SessionID: "session"}
			d.Request = func(_ context.Context, path string, _ Object, post bool) (Object, error) {
				if post || path != "/api/desktop/frame" {
					t.Fatal("unexpected ordinary desktop operation", path)
				}
				captures++
				f := fmt.Sprint("frame", captures)
				if name == "unchanged" {
					f = "frame1"
				}
				return Object{"session": Object{"id": "session"}, "frame": Object{"id": f, "width": 480, "height": 320}, "png_base64": png}, nil
			}
			secret := NewID()
			if name != "unsupported" {
				d.ConfirmSystemPrompt = func(context.Context) error {
					attempts++
					if name == "not-verified" || name == "login-screen" {
						return fmt.Errorf("private: %s", secret)
					}
					return nil
				}
			}
			turn, err := (&Model{Name: "fixture", key: NewID()}).Start(t.Context(), TurnOptions{Desktop: d, Assertion: "see a list", Chats: chats, TurnID: id})
			if err != nil {
				t.Fatal(err)
			}
			defer turn.Close()
			if _, err = turn.invoke(t.Context(), "capture_desktop", Object{}); err != nil {
				t.Fatal(err)
			}
			tag := "SYSTEM_LOGIN_REQUIRED"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch name {
			case "stale":
				d.frame["id"] = "different"
			case "unconfirmed":
				d.InputUnconfirmed = true
			case "max":
				turn.requests = turn.limit
			case "not-requested":
				tag = "SCREEN_LOCKED"
			case "cancelled":
				cancel()
			}
			report := Object{"verdict": "INCONCLUSIVE", "reason": tag}
			got, err := turn.invoke(ctx, "report_test_result", report)
			if name == "cancelled" {
				if err == nil || attempts != 0 {
					t.Fatal("submitted after cancellation")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "ordinary":
				if got["recorded"] != false || turn.verdict != nil || turn.frame != "frame2" || turn.image == "" || attempts != 1 || captures != 2 {
					t.Fatal("no fresh observation after the single submission", attempts, captures, turn.frame, turn.verdict)
				}
				got, err = turn.invoke(ctx, "report_test_result", report)
				if err != nil || attempts != 1 || captures != 2 {
					t.Fatal("retried")
				}
			case "not-verified", "login-screen", "unchanged":
				if attempts != 1 || d.ConfirmSystemPrompt != nil {
					t.Fatal("did not consume callback")
				}
			default:
				if attempts != 0 || captures != 1 {
					t.Fatal("unexpected prompt handling", attempts, captures)
				}
			}
			if turn.verdict["verdict"] != "INCONCLUSIVE" || got["recorded"] != true || strings.Contains(jsonText(turn.verdict), secret) {
				t.Fatal("wrong public result")
			}
		})
	}
}
