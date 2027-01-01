//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationagent"
)

// Chats is the same turn store used by the device assistant. The run record
// indexes turns; it never duplicates the live event log.
type Chats interface {
	Begin(context.Context, Object) error
	Event(context.Context, string, Object) error
	SaveFrame(context.Context, string, Object, string) (bool, error)
	Frame(context.Context, string, string, string, string) ([]byte, error)
	Turn(context.Context, string, string) (Object, error)
	VisualTurn(context.Context, string, string, string, string) (Object, error)
	Finish(context.Context, string, Object, int) error
}

func (s *Service) write(record Object) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return saveJSON(filepath.Join(s.runs, str(record, "run_id"), "run.json"), record)
}

func (s *Service) readLocked(id, principal, serial string) (Object, error) {
	if !runPattern.MatchString(id) {
		return nil, problem(400, "无效的会话或消息编号")
	}
	var m Object
	err := readJSON(filepath.Join(s.runs, id, "run.json"), 64<<20, &m)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err != nil || m["run_id"] != id || principal != "web" && principal != m["principal"] || serial != "" && serial != obj(m, "board")["serial"] {
		return nil, problem(404, "找不到图形测试运行")
	}
	if !s.archived && m["state"] == "running" && s.active[id] == "" {
		m["state"], m["error"] = "interrupted", "控制服务已重启，请核对原板卡占用"
	}
	return m, nil
}

func publicRun(m Object) Object {
	if code := str(obj(m, "team_case"), "code"); code != "" {
		m["case_code"] = code
	}
	delete(m, "principal")
	delete(m, "case_turns")
	delete(m, "account_binding")
	delete(m, "handoff_uid")
	delete(m, "initial_uid")
	delete(m, "initial_maintainer")
	return m
}

func (s *Service) Status(id, principal, serial string) (Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, e := s.readLocked(id, principal, serial)
	return publicRun(m), e
}

func (s *Service) History(serial, before string) (Object, error) {
	if serial == "" || !fits(serial, 256) {
		return nil, problem(400, "请选择要查看执行记录的板卡")
	}
	var stamp float64
	var cursor string
	if before != "" {
		prefix, id, _ := strings.Cut(before, ":")
		t, e := strconv.ParseFloat(prefix, 64)
		if e != nil || !runPattern.MatchString(id) || math.IsNaN(t) || math.IsInf(t, 0) {
			return nil, problem(400, "无效的图形执行记录游标")
		}
		stamp, cursor = t, id
	}
	records := []Object{}
	files, e := os.ReadDir(s.runs)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	for _, entry := range files {
		id := entry.Name()
		if !entry.IsDir() || !runPattern.MatchString(id) {
			continue
		}
		m, err := s.Status(id, "web", serial)
		if err != nil {
			continue
		}
		created, ok := m["created"].(float64)
		if !ok || before != "" && (created > stamp || created == stamp && id >= cursor) {
			continue
		}
		row := Object{}
		for _, k := range []string{"run_id", "title", "stage", "state", "created"} {
			row[k] = m[k]
		}
		if app := str(m, "preferred_app"); app != "" {
			row["preferred_app"] = app
		}
		if setup := str(obj(m, "test_setup"), "run_id"); runPattern.MatchString(setup) {
			row["test_setup"] = Object{"run_id": setup}
		}
		cases, results := rows(m["cases"]), rows(m["results"])
		for _, k := range []string{"initial_user", "initial_user_run_id", "initial_user_desktop_exit", "desktop_transport", "desktop_connection", "chip", "project", "device_code", "release_check", "previous_boot_id", "plan_task_id", "plan_step", "previous_run_id", "session_handoff", "session_handoff_confirmed", "desktop_cleanup_confirmed", "lease_released"} {
			if m[k] != nil {
				row[k] = m[k]
			}
		}
		if obj(m, "team_case") != nil {
			for _, k := range []string{"case_id", "case_code", "visual_sha256", "preferred_browser", "team_verdict", "team_stopped_at", "pinyin_input_confirmed"} {
				if m[k] != nil {
					row[k] = m[k]
				}
			}
			login := 0
			if m["stage"] == "team-login-desktop" {
				login = 1
			}
			row["team_total"], row["team_completed"] = len(cases)-login, max(0, len(results)-login)
		} else if len(cases) == 1 {
			row["title"] = cases[0]["title"]
		}
		ids := []string{}
		for _, c := range cases {
			ids = append(ids, str(c, "id"))
		}
		verdicts := map[string]int{}
		for _, v := range results {
			verdicts[str(v, "verdict")]++
		}
		row["completed"], row["total"], row["case_ids"], row["verdicts"] = len(results), len(cases), ids, verdicts
		records = append(records, row)
	}
	slices.SortFunc(records, func(a, b Object) int {
		x, y := a["created"].(float64), b["created"].(float64)
		if x > y {
			return -1
		}
		if x < y {
			return 1
		}
		return strings.Compare(str(b, "run_id"), str(a, "run_id"))
	})
	next := ""
	if len(records) > 20 {
		records = records[:20]
		last := records[19]
		next = fmt.Sprint(last["created"], ":", last["run_id"])
	}
	return Object{"runs": records, "next": next}, nil
}

func evidence(result Object) Object {
	frames := Object{}
	add := func(frame Object, before string) {
		if id := str(frame, "id"); id != "" {
			item := Object{"frame": frame, "case_id": result["id"]}
			if before != "" {
				item["before"] = before
			}
			frames[id] = item
		}
	}
	for i, v := range rows(result["input_observations"]) {
		add(obj(v, "frame"), strconv.Itoa(i+1))
	}
	add(obj(result, "screenshot"), "")
	return frames
}

// Auxiliary playback observations have their own turn IDs, but do not
// increase the count of reviewed business steps in a team case.
func replayResults(run Object) []Object {
	out := rows(run["results"])
	p := obj(run, "desktop_check")
	for _, key := range []string{"primary", "second", "stop"} {
		if r := obj(p, key); r != nil && find(out, str(r, "id")) == nil {
			out = append(out, r)
		}
	}
	return out
}

func (s *Service) Archive(runID string) (string, Object, error) {
	m, err := s.Status(runID, "web", "")
	var issue *Error
	if errors.As(err, &issue) && issue.Status == 404 {
		return "", Object{}, nil
	}
	if err != nil {
		return "", nil, err
	}
	frames := Object{}
	for _, r := range replayResults(m) {
		if turn := str(r, "turn_id"); turn != "" {
			frames[turn] = evidence(r)
		}
	}
	return str(m, "state"), frames, nil
}

func (s *Service) recorded(run, caseID, before string, result Object) ([]byte, Object, error) {
	missing := problem(404, "找不到图形测试截图")
	if !casePattern.MatchString(caseID) {
		return nil, nil, missing
	}
	name, frame := caseID+".png", obj(result, "screenshot")
	if before != "" {
		if !slices.Contains([]string{"1", "2", "3", "4"}, before) {
			return nil, nil, missing
		}
		name, frame = caseID+"-before-"+before+".png", nil
		for _, v := range rows(result["input_observations"]) {
			if v["image"] == name {
				frame = obj(v, "frame")
				break
			}
		}
	}
	if frame == nil {
		return nil, nil, missing
	}
	b, err := os.ReadFile(filepath.Join(s.runs, run, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, missing
	}
	return b, frame, err
}

func (s *Service) Screenshot(run, caseID, principal, serial, before string) ([]byte, error) {
	m, err := s.Status(run, principal, serial)
	if err != nil {
		return nil, err
	}
	raw, _, err := s.recorded(run, caseID, before, find(replayResults(m), caseID))
	return raw, err
}

func stepFrames(events []Object) Object {
	frames := Object{}
	for _, e := range events {
		if id := str(e, "replay_frame"); id != "" && obj(e, "frame") != nil {
			frames[id] = e["frame"]
		}
	}
	return frames
}

func imageReply(query, result Object, pixels []byte, frame Object, err error) (Object, []byte, error) {
	if err != nil {
		return nil, nil, err
	}
	if query["format"] == "png" {
		return nil, pixels, nil
	}
	result["frame"], result["png_base64"] = frame, base64.StdEncoding.EncodeToString(pixels)
	return result, nil, nil
}

func BoardReplay(ctx context.Context, chats Chats, serial, actor string, q Object) (Object, []byte, error) {
	chat, turn := str(q, "chat_id"), str(q, "turn_id")
	m, e := chats.VisualTurn(ctx, chat, turn, serial, actor)
	if e != nil {
		return nil, nil, e
	}
	frames := stepFrames(rows(m["events"]))
	if !has(q, "frame_id") {
		return Object{"chat_id": chat, "serial": serial, "turn": m, "frames": frames}, nil, nil
	}
	id := str(q, "frame_id")
	frame := obj(frames, id)
	if frame == nil {
		return nil, nil, problem(404, "找不到回放截图")
	}
	b, e := chats.Frame(ctx, chat, turn, id, "")
	return imageReply(q, Object{"chat_id": chat, "turn_id": turn}, b, frame, e)
}

// Replay resolves the selected case before looking up any turn or screenshot.
// A saved result is still available after the chat frame cache ages out.
func (s *Service) Replay(ctx context.Context, chats Chats, serial string, q Object) (Object, []byte, error) {
	run, id, frameID, before := str(q, "run_id"), str(q, "case_id"), str(q, "frame_id"), str(q, "before")
	recorded := q["recorded"] == "1"
	if has(q, "before") && (!recorded || has(q, "frame_id") || before == "") {
		return nil, nil, problem(400, "请选择帧编号或输入前截图序号")
	}
	s.mu.Lock()
	m, err := s.readLocked(run, "web", serial)
	s.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	c := find(m["cases"], id)
	if c == nil {
		c = find(m["desktop_steps"], id)
	}
	if c == nil {
		return nil, nil, problem(404, "找不到图形测试回放")
	}
	result := find(replayResults(m), id)
	if result == nil {
		result = Object{}
	}
	archived := evidence(result)
	imageMeta := Object{"run_id": run, "case_id": id}
	saved := func() (Object, []byte, error) {
		if has(q, "frame_id") {
			item := obj(archived, frameID)
			if item == nil {
				return nil, nil, problem(404, "找不到归档截图")
			}
			before = str(item, "before")
		}
		raw, frame, e := s.recorded(run, id, before, result)
		return imageReply(q, imageMeta, raw, frame, e)
	}
	if recorded {
		return saved()
	}
	replay := Object{"run_id": run, "case_id": id, "case_title": c["title"], "steps_expected": c["steps"], "assertion": c["assertion"], "catalogue_revision": m["revision"], "board": m["board"], "run_state": m["state"], "result": result}
	if c["team_only"] == true && m["desktop_check"] != nil {
		replay["desktop_check"] = m["desktop_check"]
	}
	for _, k := range []string{"desktop_transport", "desktop_connection"} {
		if m[k] != nil {
			replay[k] = m[k]
		}
	}
	if c["session"] != "login" && m["agent_runtime"] != nil {
		replay["agent_runtime"] = m["agent_runtime"]
	}
	turnID := str(result, "turn_id")
	if turnID == "" {
		turnID = str(obj(m, "case_turns"), id)
	}
	steps := []Object{}
	if turnID != "" {
		turn, e := chats.Turn(ctx, run, turnID)
		if e != nil {
			if result["turn_id"] != nil || SafeError(e).Status != 404 {
				return nil, nil, e
			}
		} else {
			steps = stationagent.ReplaySteps(rows(turn["events"]))
			replay["started"], replay["completed"] = turn["started"], turn["completed"]
		}
	}
	frames := stepFrames(steps)
	if has(q, "frame_id") {
		if frame := obj(frames, frameID); frame != nil {
			b, e := chats.Frame(ctx, run, turnID, frameID, "")
			if e == nil || archived[frameID] == nil {
				return imageReply(q, imageMeta, b, frame, e)
			}
		}
		return saved()
	}
	for key := range archived {
		if frames[key] == nil {
			frames[key] = obj(archived, key)["frame"]
		}
	}
	replay["steps"], replay["frames"] = steps, frames
	return replay, nil, nil
}
