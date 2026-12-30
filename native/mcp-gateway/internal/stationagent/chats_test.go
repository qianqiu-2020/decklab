//go:build decklab_registry_slice

package stationagent

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func statusIs(e error, status int) bool { var f *Error; return errors.As(e, &f) && f.Status == status }
func testChat(t *testing.T, source string) (*Chats, string, string) {
	t.Helper()
	c, e := OpenChats(t.Context(), t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.Close() })
	chat, id := NewID(), NewID()
	if e = c.Begin(t.Context(), Object{"chat_id": chat, "turn_id": id, "source": source, "message": "inspect", "board": "sample:actor"}); e != nil {
		t.Fatal(e)
	}
	return c, chat, id
}
func TestAgentChatMigrationReplayAndConflict(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	path := filepath.Join(base, "device-agent-chats.sqlite3")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Exec(`CREATE TABLE chats (id TEXT PRIMARY KEY,source TEXT,target TEXT,board TEXT,title TEXT,updated INTEGER,last_turn TEXT);
 CREATE TABLE turns (id TEXT PRIMARY KEY,chat_id TEXT,started INTEGER,state TEXT,message TEXT,answer TEXT,completed INTEGER,desktop_closed INTEGER,verdict TEXT,events TEXT DEFAULT '[]');`)
	db.Close()
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(path, 0600); e != nil {
		t.Fatal(e)
	}
	c, e := OpenChats(ctx, base)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if fi, e := os.Stat(path); e != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0600 {
		t.Fatal("history permissions")
	}
	chat, id, actor := NewID(), NewID(), "collaborator/"+NewID()
	d := Object{"chat_id": chat, "turn_id": id, "source": "web", "board": "sample", "message": "inspect", "request_fingerprint": "digest", "principal": actor}
	if e = c.Begin(ctx, d); e != nil {
		t.Fatal(e)
	}
	second, e := OpenChats(ctx, base)
	if e != nil {
		t.Fatal(e)
	}
	defer second.Close()
	if e = second.Begin(ctx, d); !statusIs(e, 409) {
		t.Fatal("duplicate execution admitted")
	}
	prior, h, e := second.Start(ctx, d)
	if e != nil || prior["state"] != "running" || len(h) != 0 {
		t.Fatal("duplicate was not replayed", e)
	}
	for k, v := range (Object{"turn_id": NewID(), "message": "different", "request_fingerprint": "another", "source": "visual", "board": "other", "principal": "web"}) {
		other := maps.Clone(d)
		other[k] = v
		if _, _, e = second.Start(ctx, other); e == nil {
			t.Fatal("accepted mismatched request", k)
		}
	}
	if e = c.Partial(ctx, id, "working"); e != nil {
		t.Fatal(e)
	}
	if e = c.Event(ctx, id, Object{"phase": "tool-start", "step": "model-1", "model": "fixture"}); e != nil {
		t.Fatal(e)
	}
	live, e := second.Turn(ctx, chat, id)
	if e != nil || live["answer"] != "working" || len(objects(live["events"])) != 1 || objects(live["events"])[0]["at"] == nil {
		t.Fatal("live evidence", e)
	}
	if _, e = c.Detail(ctx, chat, "", "other"); !statusIs(e, 404) {
		t.Fatal("chat scope")
	}
	if _, _, e = c.WithSource(ctx, chat, id, "other"); !statusIs(e, 404) {
		t.Fatal("turn scope")
	}
	if e = c.Finish(ctx, id, Object{"answer": "done", "desktop_cleanup_confirmed": true}, 200); e != nil {
		t.Fatal(e)
	}
	_ = c.Finish(ctx, id, Object{"error": "late"}, 500)
	_ = c.Event(ctx, id, Object{"phase": "late"})
	data, e := second.Detail(ctx, chat, "", actor)
	if e != nil {
		t.Fatal(e)
	}
	row := objects(data["turns"])[0]
	if row["state"] != "completed" || row["answer"] != "done" || row["desktop_cleanup_confirmed"] != true || len(objects(row["events"])) != 1 {
		t.Fatal("archived evidence changed")
	}
	d["turn_id"] = NewID()
	_, history, e := second.Start(ctx, d)
	if e != nil || len(history) != 2 || history[0]["content"] != "inspect" || history[1]["content"] != "done" {
		t.Fatal("context mismatch", e)
	}
	_, e = c.db.Exec("UPDATE turns SET started=0 WHERE id=?", d["turn_id"])
	if e != nil {
		t.Fatal(e)
	}
	value, e := c.Turn(ctx, chat, str(d["turn_id"]))
	if e != nil || value["state"] != "interrupted" {
		t.Fatal("stale state")
	}
	items, e := c.List(ctx, "", "spec", "web", actor)
	if e != nil || len(objects(items["chats"])) != 1 {
		t.Fatal("search", e)
	}
	for _, cursor := range []string{"1", "bad:" + chat, "1:bad"} {
		if _, e = c.List(ctx, cursor, "", "", ""); !statusIs(e, 400) {
			t.Fatal("invalid cursor")
		}
	}
}
func TestAgentContinueAfterMissingAnswer(t *testing.T) {
	for _, state := range []string{"failed", "interrupted"} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			base := t.TempDir()
			c, err := OpenChats(ctx, base)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			turn := Object{"chat_id": NewID(), "turn_id": NewID(), "message": "check the installer", "source": "web", "board": "sample"}
			if err := c.Begin(ctx, turn); err != nil {
				t.Fatal(err)
			}
			id := str(turn["turn_id"])
			for _, event := range []Object{
				{"phase": "tool-start", "step": 0, "tool": "run_board_command"},
				{"phase": "tool-end", "step": 0, "tool": "run_board_command", "id": "receipt-one", "channel": "serial", "exit_code": 0, "ok": true, "decision": "private-marker", "stdout": "private-marker"},
				{"phase": "tool-end", "step": 1, "tool": "capture_desktop", "frame": Object{"id": "private-marker"}, "ok": true},
				{"phase": "tool-start", "step": 2, "tool": "click_desktop", "input": "private-marker"},
			} {
				if err = c.Event(ctx, id, event); err != nil {
					t.Fatal(err)
				}
			}
			if state == "failed" {
				err = c.Finish(ctx, id, Object{"error": "模型未在本轮工具调用次数内完成回答"}, 502)
			} else if err = c.Partial(ctx, id, "private-marker"); err == nil {
				_, err = c.db.Exec("UPDATE turns SET started=0 WHERE id=?", id)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = c.Close(); err != nil {
				t.Fatal(err)
			}
			archive, err := OpenChats(ctx, base)
			if err != nil {
				t.Fatal(err)
			}
			defer archive.Close()
			prior, history, err := archive.Start(ctx, turn)
			if err != nil || prior["state"] != state || len(history) > 0 {
				t.Fatal("lost original response", err)
			}
			turn["turn_id"], turn["message"] = NewID(), "继续"
			for key, other := range (Object{"principal": "other", "board": "other", "source": "visual"}) {
				bad := maps.Clone(turn)
				bad[key] = other
				if _, h, e := archive.Start(ctx, bad); e == nil || len(h) > 0 {
					t.Fatal("shared across boundary", key)
				}
			}
			_, history, err = archive.Start(ctx, turn)
			if err != nil || len(history) != 2 || history[0]["role"] != "user" || history[0]["content"] != "check the installer" || history[1]["role"] != "assistant" {
				t.Fatal("lost original question", history, err)
			}
			summary := str(history[1]["content"])
			for _, key := range []string{id, state, "receipt-one", "serial", "exit_code", "click_desktop", "unknown"} {
				if !strings.Contains(summary, key) {
					t.Fatal("missing interrupted step", key, summary)
				}
			}
			if strings.Contains(summary, "private-marker") || strings.Count(summary, "run_board_command") != 1 {
				t.Fatal("duplicate or private tool data in continuation")
			}
		})
	}
}

func TestAgentRecentHistoryKeepsLastUnresolvedStep(t *testing.T) {
	ctx := t.Context()
	c, chat, first := testChat(t, "web")
	if err := c.Finish(ctx, first, Object{"answer": "old"}, 200); err != nil {
		t.Fatal(err)
	}
	next := Object{"chat_id": chat, "source": "web", "board": "sample:actor"}
	for _, question := range []string{"一", "二", "三", "四", "五", "六"} {
		id := NewID()
		next["turn_id"], next["message"] = id, question
		if err := c.Begin(ctx, next); err != nil {
			t.Fatal(err)
		}
		if question != "六" {
			if err := c.Finish(ctx, id, Object{"answer": question}, 200); err != nil {
				t.Fatal(err)
			}
			continue
		}
		for i := 0; i < deviceToolLimit-1; i++ {
			if err := c.Event(ctx, id, Object{"phase": "tool-end", "step": i, "tool": "run_board_command", "channel": "serial",
				"id": NewID(), "request_id": NewID(), "state": "completed", "outcome": "completed", "exit_code": 0, "ok": true}); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Event(ctx, id, Object{"phase": "tool-start", "step": deviceToolLimit - 1, "tool": "click_desktop"}); err != nil {
			t.Fatal(err)
		}
		if err := c.Finish(ctx, id, Object{"error": "private-marker", "desktop_cleanup_confirmed": false}, 504); err != nil {
			t.Fatal(err)
		}
	}
	// Two requests can share the same clock tick. Preserve insertion order.
	if _, err := c.db.Exec("UPDATE turns SET started=1"); err != nil {
		t.Fatal(err)
	}
	next["turn_id"], next["message"] = NewID(), "继续"
	_, history, err := c.Start(ctx, next)
	if err != nil || len(history) != 12 || history[0]["content"] != "一" || history[10]["content"] != "六" {
		t.Fatal("turn history order or limit", err)
	}
	last := str(history[11]["content"])
	if len(last) > 2400 || !strings.Contains(last, "omitted") || !strings.Contains(last, "cleanup unconfirmed") ||
		!strings.Contains(last, "click_desktop") || !strings.Contains(last, "unknown") || strings.Contains(last, "private-marker") {
		t.Fatal("incomplete or excessive history summary")
	}
}

func TestAgentOriginalFrameScopeAndBoundedReplay(t *testing.T) {
	ctx := t.Context()
	c, chat, id := testChat(t, "visual")
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{123}, 512)...)
	image := base64.StdEncoding.EncodeToString(png)
	frame := Object{"id": "source-1", "width": 1920, "height": 1080}
	if ok, e := c.SaveFrame(ctx, id, frame, image); e != nil || !ok {
		t.Fatal("save original", e)
	}
	if ok, e := c.SaveFrame(ctx, id, frame, image+"\n"); e != nil || ok {
		t.Fatal("invalid encoding")
	}
	if ok, e := c.SaveFrame(ctx, id, Object{"id": "../escape"}, image); e != nil || ok {
		t.Fatal("unsafe frame ID")
	}
	if _, e := c.Frame(ctx, chat, id, "source-1", "other"); !statusIs(e, 404) {
		t.Fatal("reader scope")
	}
	if _, e := c.Frame(ctx, NewID(), id, "source-1", "web"); !statusIs(e, 404) {
		t.Fatal("chat binding")
	}
	if _, e := c.VisualTurn(ctx, chat, id, "other", "actor"); !statusIs(e, 404) {
		t.Fatal("wrong serial")
	}
	if _, e := c.VisualTurn(ctx, chat, id, "sample", "other"); !statusIs(e, 404) {
		t.Fatal("wrong actor")
	}
	if e := c.Finish(ctx, id, Object{"verdict": "PASS"}, 200); e != nil {
		t.Fatal(e)
	}
	v, e := c.VisualTurn(ctx, chat, id, "sample", "actor")
	if e != nil || v["verdict"] != "PASS" {
		t.Fatal("visual archive")
	}
	raw, e := c.Frame(ctx, chat, id, "source-1", "web")
	if e != nil || !bytes.Equal(raw, png) {
		t.Fatal("image changed")
	}
	if ok, _ := c.SaveFrame(ctx, id, Object{"id": "late"}, image); ok {
		t.Fatal("archived frames are immutable")
	}
}
