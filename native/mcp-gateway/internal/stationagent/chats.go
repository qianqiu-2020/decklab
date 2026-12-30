//go:build decklab_registry_slice

package stationagent

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationdb"
)

type Chats struct{ db *sql.DB }

var idPattern = regexp.MustCompile("^[0-9a-f]{32}$")
var framePattern = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")
var cursorPattern = regexp.MustCompile("^[0-9]{1,17}$")

func OpenChats(ctx context.Context, base string) (*Chats, error) {
	db, err := stationdb.OpenChats(ctx, filepath.Join(base, "device-agent-chats.sqlite3"))
	if err != nil {
		return nil, err
	}
	return &Chats{db}, nil
}
func (c *Chats) Close() error { return c.db.Close() }
func CheckID(ids ...string) error {
	for _, id := range ids {
		if !idPattern.MatchString(id) {
			return fail(400, "无效的会话或消息编号")
		}
	}
	return nil
}
func now() int64 { return time.Now().UnixMilli() }

// Tag only new, confirmation-driven turns. Older fingerprints and their
// four-minute abandoned-turn limit remain unchanged.
const CaseTurnPrefix = "case-v1:"
const caseTurnBudget = 15 * time.Minute

func turnState(s string, t int64, fp string) string {
	timeout := 4 * time.Minute
	if strings.HasPrefix(fp, CaseTurnPrefix) {
		timeout = caseTurnBudget + time.Minute
	}
	if s == "running" && t < now()-timeout.Milliseconds() {
		return "interrupted"
	}
	return s
}

const turnFields = "t.id,t.message,t.answer,t.state,t.started,t.completed,t.events,t.desktop_closed,t.verdict,t.request_fingerprint"

type scanner interface{ Scan(...any) error }

func publicTurn(r scanner, extra ...any) (Object, error) {
	var id, message, state, payload, fingerprint string
	var start int64
	var answer, completed, closed, verdict any
	fields := []any{&id, &message, &answer, &state, &start, &completed, &payload, &closed, &verdict, &fingerprint}
	if err := r.Scan(append(fields, extra...)...); err != nil {
		return nil, err
	}
	var events []Object
	if err := json.Unmarshal([]byte(payload), &events); err != nil {
		return nil, err
	}
	if closed != nil {
		closed = number(closed) != 0
	}
	out := Object{"id": id, "message": message, "answer": answer, "state": turnState(state, start, fingerprint), "started": start, "completed": completed, "events": events, "desktop_cleanup_confirmed": closed, "verdict": verdict}
	if strings.HasPrefix(fingerprint, CaseTurnPrefix) {
		out["allow_case_tools"] = true
	}
	return out, nil
}
func (c *Chats) Begin(ctx context.Context, d Object) error {
	prior, _, err := c.Start(ctx, d)
	if err == nil && prior != nil {
		return fail(409, "消息编号已用于其他请求")
	}
	return err
}

// A failed turn's answer is an error, and an abandoned stream may contain
// only a fragment. Reconstruct progress from the same receipts as replay.
// Never forward raw tool output, input, screenshots or a partial answer.
func historyAnswer(turn Object) string {
	const budget = 2400
	if turn["state"] == "completed" {
		return limit(str(turn["answer"]), budget)
	}
	header := fmt.Sprintf("DeckLab turn %s (%s) ended without a final answer. These are historical receipts only. Verify current state and unresolved operations before continuing. Never repeat unconfirmed actions.", turn["id"], turn["state"])
	if turn["desktop_cleanup_confirmed"] == false {
		header += " Desktop cleanup unconfirmed."
	}
	steps := ReplaySteps(objects(turn["events"]))
	const omitted = " Earlier steps omitted."
	remaining := budget - len(header) - len(omitted)
	var receipts []string
	for i := len(steps) - 1; i >= 0; i-- {
		step := steps[i]
		if step["tool"] == "call_model" {
			continue
		}
		fields := picked(step, "step", "tool", "id", "task_id", "run_id", "request_id", "channel", "exit_code", "state", "outcome", "ok", "written")
		if step["phase"] != "tool-end" {
			fields["outcome"] = "unknown"
		}
		line := "\n" + jsonText(fields)
		if len(line) > remaining {
			header += omitted
			break
		}
		receipts = append(receipts, line)
		remaining -= len(line)
	}
	slices.Reverse(receipts)
	return header + strings.Join(receipts, "")
}

func (c *Chats) Start(ctx context.Context, d Object) (Object, []Object, error) {
	chat, turn, board := str(d["chat_id"]), str(d["turn_id"]), str(d["board"])
	if err := CheckID(chat, turn); err != nil {
		return nil, nil, err
	}
	principal, source, msg, fp := first(d["principal"], "web"), str(d["source"]), str(d["message"]), str(d["request_fingerprint"])
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	var owner, src, key, last string
	err = tx.QueryRowContext(ctx, "SELECT principal,source,board,last_turn FROM chats WHERE id=?", chat).Scan(&owner, &src, &key, &last)
	fresh := errors.Is(err, sql.ErrNoRows)
	if !fresh {
		if err != nil {
			return nil, nil, err
		}
		if owner != principal {
			return nil, nil, fail(403, "会话属于其他使用者，请新建会话")
		}
		if src != source || src != "web" && src != "visual" || key != board {
			return nil, nil, fail(409, "会话与当前设备或来源不匹配，请新建会话")
		}
	}
	var cid, fingerprint string
	prior, err := publicTurn(tx.QueryRowContext(ctx, "SELECT "+turnFields+",chat_id,request_fingerprint FROM turns t WHERE id=?", turn), &cid, &fingerprint)
	if err == nil {
		if cid != chat || prior["message"] != msg || fingerprint != fp {
			return nil, nil, fail(409, "消息编号已用于其他请求")
		}
		return prior, nil, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	if d["resume_only"] == true {
		return nil, nil, fail(404, "未找到原用例会话，未创建新请求")
	}
	var history []Object
	start := now()
	if fresh {
		title := limit(strings.Join(strings.Fields(first(d["title"], msg)), " "), 80)
		_, err = tx.ExecContext(ctx, "INSERT INTO chats(id,source,target,board,title,updated,last_turn,principal,principal_name) VALUES(?,?,?,?,?,?,?,?,?)", chat, source, str(d["target"]), board, title, start, turn, principal, limit(str(d["principal_name"]), 64))
	} else {
		var state, lastFP string
		var t int64
		if err = tx.QueryRowContext(ctx, "SELECT state,started,request_fingerprint FROM turns WHERE id=?", last).Scan(&state, &t, &lastFP); err != nil {
			return nil, nil, err
		}
		if turnState(state, t, lastFP) == "running" {
			return nil, nil, fail(409, "此会话有正在执行的消息")
		}
		if source == "web" {
			rows, e := tx.QueryContext(ctx, "SELECT "+turnFields+" FROM turns t WHERE chat_id=? ORDER BY started DESC,rowid DESC LIMIT 6", chat)
			if e != nil {
				return nil, nil, e
			}
			defer rows.Close()
			for rows.Next() {
				item, e := publicTurn(rows)
				if e != nil {
					return nil, nil, e
				}
				history = append(history, Object{"role": "assistant", "content": historyAnswer(item)}, Object{"role": "user", "content": item["message"]})
			}
			if e = rows.Err(); e != nil {
				return nil, nil, e
			}
			slices.Reverse(history)
		}
		_, err = tx.ExecContext(ctx, "UPDATE chats SET updated=?,last_turn=? WHERE id=?", start, turn, chat)
	}
	if err != nil {
		return nil, nil, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO turns(id,chat_id,started,state,message,request_fingerprint) VALUES(?,?,?,'running',?,?)", turn, chat, start, msg, fp); err != nil {
		return nil, nil, err
	}
	return nil, history, tx.Commit()
}
func (c *Chats) Event(ctx context.Context, turn string, event Object) error {
	if event == nil {
		return fail(400, "缺少执行事件")
	}
	data := maps.Clone(event)
	data["at"] = now()
	payload, e := json.Marshal(data)
	if e != nil {
		return e
	}
	_, e = c.db.ExecContext(ctx, "UPDATE turns SET events=json_insert(events,'$[#]',json(?)) WHERE id=? AND state='running' AND json_array_length(events)<192", string(payload), turn)
	return e
}
func (c *Chats) SaveFrame(ctx context.Context, turn string, frame Object, image string) (bool, error) {
	id := str(frame["id"])
	if !framePattern.MatchString(id) || len(image) > 6<<20 || strings.ContainsAny(image, "\r\n") {
		return false, nil
	}
	png, e := base64.StdEncoding.DecodeString(image)
	if e != nil || !bytes.HasPrefix(png, []byte("\x89PNG\r\n\x1a\n")) {
		return false, nil
	}
	_, e = c.db.ExecContext(ctx, `INSERT OR IGNORE INTO replay_frames(turn_id,frame_id,png)
 SELECT id,?,? FROM turns WHERE id=? AND state='running'
 AND COALESCE((SELECT SUM(length(png)) FROM replay_frames WHERE turn_id=turns.id),0)+?<=?`, id, png, turn, len(png), 24<<20)
	if e != nil {
		return false, e
	}
	var found bool
	e = c.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM replay_frames WHERE turn_id=? AND frame_id=?)", turn, id).Scan(&found)
	return found, e
}
func (c *Chats) Frame(ctx context.Context, chat, turn, frame, principal string) ([]byte, error) {
	if !framePattern.MatchString(frame) {
		return nil, fail(404, "找不到回放截图")
	}
	if e := CheckID(chat, turn); e != nil {
		return nil, e
	}
	var png []byte
	e := c.db.QueryRowContext(ctx, `SELECT f.png FROM replay_frames f JOIN turns t ON t.id=f.turn_id JOIN chats c ON c.id=t.chat_id
 WHERE t.chat_id=? AND t.id=? AND f.frame_id=? AND (?='' OR c.principal=?)`, chat, turn, frame, principal, principal).Scan(&png)
	if errors.Is(e, sql.ErrNoRows) {
		e = fail(404, "找不到回放截图")
	}
	return png, e
}

// ReplaySteps merges each tool's start and finish in first-seen order.
// The comparison evidence and the replay API must use identical numbering.
func ReplaySteps(events []Object) []Object {
	steps := []Object{}
	indexes := map[string]int{}
	for _, ev := range events {
		step := fmt.Sprintf("%T:%v", ev["step"], ev["step"])
		if pos, ok := indexes[step]; ok {
			steps[pos] = ev
		} else {
			indexes[step] = len(steps)
			steps = append(steps, ev)
		}
	}
	return steps
}

func (c *Chats) Turn(ctx context.Context, chat, turn string) (Object, error) {
	_, v, e := c.WithSource(ctx, chat, turn, "")
	return v, e
}
func (c *Chats) WithSource(ctx context.Context, chat, turn, principal string) (string, Object, error) {
	if e := CheckID(chat, turn); e != nil {
		return "", nil, e
	}
	var src string
	v, e := publicTurn(c.db.QueryRowContext(ctx, "SELECT "+turnFields+",c.source FROM turns t JOIN chats c ON c.id=t.chat_id WHERE c.id=? AND t.id=? AND (?='' OR c.principal=?)", chat, turn, principal, principal), &src)
	if errors.Is(e, sql.ErrNoRows) {
		e = fail(404, "找不到执行步骤")
	}
	return src, v, e
}
func (c *Chats) VisualTurn(ctx context.Context, chat, turn, serial, actor string) (Object, error) {
	if e := CheckID(chat, turn); e != nil {
		return nil, e
	}
	v, e := publicTurn(c.db.QueryRowContext(ctx, "SELECT "+turnFields+" FROM turns t JOIN chats c ON c.id=t.chat_id WHERE c.id=? AND t.id=? AND c.source='visual' AND c.board=?", chat, turn, serial+":"+actor))
	if errors.Is(e, sql.ErrNoRows) {
		e = fail(404, "找不到图形测试回放")
	}
	return v, e
}
func (c *Chats) Principal(ctx context.Context, chat, turn string) (string, error) {
	q, id := "SELECT principal FROM chats WHERE id=?", chat
	if chat == "" {
		q, id = "SELECT c.principal FROM chats c JOIN turns t ON t.chat_id=c.id WHERE t.id=?", turn
	}
	if e := CheckID(id); e != nil {
		return "", e
	}
	var p string
	e := c.db.QueryRowContext(ctx, q, id).Scan(&p)
	if errors.Is(e, sql.ErrNoRows) {
		return "", nil
	}
	return p, e
}
func (c *Chats) Partial(ctx context.Context, turn, ans string) error {
	_, e := c.db.ExecContext(ctx, "UPDATE turns SET answer=? WHERE id=? AND state='running'", limit(ans, 16000), turn)
	return e
}
func (c *Chats) Finish(ctx context.Context, turn string, res Object, status int) error {
	state := "completed"
	if status >= 400 {
		state = "failed"
	}
	_, e := c.db.ExecContext(ctx, "UPDATE turns SET state=?,answer=?,completed=?,desktop_closed=?,verdict=? WHERE id=? AND state='running'", state, limit(first(res["answer"], res["error"]), 16000), now(), res["desktop_cleanup_confirmed"], res["verdict"], turn)
	return e
}

const pageSize = 40

func (c *Chats) List(ctx context.Context, before, search, source, principal string) (Object, error) {
	if !slices.Contains([]string{"", "web", "visual", "diagnostics"}, source) {
		return nil, fail(400, "无效的会话类型")
	}
	q := `SELECT c.id,c.title,c.source,c.target,c.updated,c.principal,c.principal_name,t.state,t.started,t.request_fingerprint
 FROM chats c JOIN turns t ON t.id=c.last_turn WHERE (?='' OR c.principal=?) AND (?='' OR c.source=?) AND instr(lower(c.title || ' ' || c.target),lower(?))>0`
	args := []any{principal, principal, source, source, limit(search, 100)}
	if before != "" {
		ts, id, _ := strings.Cut(before, ":")
		if !cursorPattern.MatchString(ts) || CheckID(id) != nil {
			return nil, fail(400, "无效的会话列表游标")
		}
		t, _ := strconv.ParseInt(ts, 10, 64)
		q += " AND (c.updated,c.id)<(?,?)"
		args = append(args, t, id)
	}
	rows, e := c.db.QueryContext(ctx, q+" ORDER BY c.updated DESC,c.id DESC LIMIT ?", append(args, pageSize+1)...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	items := []Object{}
	next := ""
	for rows.Next() {
		if len(items) == pageSize {
			last := items[pageSize-1]
			next = fmt.Sprint(last["updated"], ":", last["id"])
			break
		}
		var id, title, src, target, owner, name, state, fp string
		var t, a int64
		if e = rows.Scan(&id, &title, &src, &target, &t, &owner, &name, &state, &a, &fp); e != nil {
			return nil, e
		}
		items = append(items, Object{"id": id, "title": title, "source": src, "target": target, "updated": t, "principal": owner, "principal_name": name, "state": turnState(state, a, fp), "started": a})
	}
	return Object{"chats": items, "next": next}, rows.Err()
}
func (c *Chats) Detail(ctx context.Context, chat, before, principal string) (Object, error) {
	if e := CheckID(chat); e != nil {
		return nil, e
	}
	var title, src, target, board, owner, name string
	var updated int64
	e := c.db.QueryRowContext(ctx, "SELECT title,source,target,updated,board,principal,principal_name FROM chats WHERE id=? AND (?='' OR principal=?)", chat, principal, principal).Scan(&title, &src, &target, &updated, &board, &owner, &name)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, fail(404, "会话不存在")
	}
	if e != nil {
		return nil, e
	}
	q := "SELECT " + turnFields + " FROM turns t WHERE chat_id=?"
	args := []any{chat}
	if before != "" {
		if e = CheckID(before); e != nil {
			return nil, e
		}
		q += " AND (started,id)<(SELECT started,id FROM turns WHERE chat_id=? AND id=?)"
		args = append(args, chat, before)
	}
	rows, e := c.db.QueryContext(ctx, q+" ORDER BY started DESC,id DESC LIMIT ?", append(args, pageSize+1)...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	items := []Object{}
	previous := ""
	for rows.Next() {
		if len(items) == pageSize {
			previous = str(items[pageSize-1]["id"])
			break
		}
		v, e := publicTurn(rows)
		if e != nil {
			return nil, e
		}
		items = append(items, v)
	}
	slices.Reverse(items)
	return Object{"chat": Object{"id": chat, "title": title, "source": src, "target": target, "board": board, "updated": updated, "principal": owner, "principal_name": name}, "turns": items, "previous": previous}, rows.Err()
}
