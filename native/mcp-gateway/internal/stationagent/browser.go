//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"crypto/subtle"
	"maps"
	"sync"
	"time"
)

// BrowserTurns advances exactly one model call or one tool per browser step.
// Keep the previous response for retransmits, including a lost final reply.
type BrowserTurns struct {
	mu      sync.Mutex
	active  map[string]*browserTurn
	stopped bool
}
type browserTurn struct {
	mu               sync.Mutex
	turn             *Turn
	principal, token string
	step             int
	previous         int
	method           string
	status           int
	cases            bool
	lastApproval     string
	declined         bool
	reply            Object
	timer            *time.Timer
	finish           func(Object, int) Object
	forget           func()
}

func (t *browserTurn) state() Object {
	if t.turn == nil {
		return maps.Clone(t.reply)
	}
	state := Object{"browser_token": t.token, "browser_step": t.step, "browser_method": t.turn.Method()}
	if flow := t.turn.Cases; flow != nil {
		state["allow_case_tools"] = true
		if flow.waiting != nil {
			state["case_approval"] = flow.waiting
		}
	}
	return state
}
func (r *BrowserTurns) Start(t *Turn, principal string, finish func(Object, int) Object) (Object, error) {
	id := t.TurnID
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		r.active = map[string]*browserTurn{}
	}
	if r.stopped || r.active[id] != nil {
		return nil, fail(409, "设备助手步骤已变化")
	}
	b := &browserTurn{turn: t, cases: t.Cases != nil, principal: principal, token: NewID(), previous: -1, finish: finish}
	b.forget = func() { r.mu.Lock(); defer r.mu.Unlock(); delete(r.active, id) }
	state := b.state()
	b.mu.Lock()
	b.timer = time.AfterFunc(time.Until(t.Deadline), b.expire)
	r.active[id] = b
	b.mu.Unlock()
	return state, nil
}
func (r *BrowserTurns) get(id, principal string) *browserTurn {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.active[id]
	if b == nil || b.principal != principal && principal != "web" {
		return nil
	}
	return b
}
func (r *BrowserTurns) Resume(id, principal string) Object {
	b := r.get(id, principal)
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state()
}
func (r *BrowserTurns) Advance(ctx context.Context, id, principal, token, method string, step int) (Object, int, error) {
	return r.AdvanceBrowser(ctx, id, principal, token, method, step, false, "", false)
}
func (r *BrowserTurns) AdvanceBrowser(ctx context.Context, id, principal, token, method string, step int, cases bool, approval string, decline bool) (Object, int, error) {
	b := r.get(id, principal)
	if b == nil {
		return nil, 404, fail(404, "本轮已结束，请查看原会话")
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(b.token)) != 1 {
		return nil, 403, fail(403, "此浏览器未启动该设备助手会话")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if cases != b.cases || !cases && (approval != "" || decline) || cases && (principal != "web" || b.principal != "web") {
		return nil, 409, fail(409, "请使用原会话的用例权限")
	}
	if b.previous == step && b.method == method {
		if approval != b.lastApproval || decline != b.declined {
			return nil, 409, fail(409, "本次确认与已处理的步骤不一致，请读取原会话")
		}
		return maps.Clone(b.reply), b.status, nil
	}
	if b.turn == nil || b.step != step || b.turn.Method() != method {
		return nil, 409, fail(409, "设备助手步骤已变化，请查看原会话")
	}
	flow := b.turn.Cases
	if cases && (decline && flow.waiting == nil || !flow.confirm(approval)) {
		return nil, 409, fail(409, "请核对本轮用例助手待确认的操作")
	}
	b.lastApproval, b.declined = approval, decline
	if decline {
		name := str(flow.approved["tool"])
		event := Object{"phase": "tool-end", "tool": name, "step": len(b.turn.events), "connection_id": b.turn.ConnectionID, "outcome": "not-issued", "confirmation": "declined", "ok": false, "error": "用户未确认，已停止本轮操作"}
		b.turn.remember(event)
		_ = b.turn.event(ctx, event)
		b.previous, b.method = step, method
		b.complete(Object{"tools": b.turn.events, "answer": "已停止，未执行这项操作。"}, 200)
		return maps.Clone(b.reply), b.status, nil
	}
	v, e := b.turn.Advance(ctx, method)
	status := 200
	b.previous, b.method = step, method
	if e != nil {
		v, status = b.turn.Failure(e)
	}
	if v != nil {
		b.complete(v, status)
	} else {
		b.step++
		b.reply, b.status = b.state(), 200
	}
	return maps.Clone(b.reply), b.status, nil
}
func (b *browserTurn) complete(result Object, status int) {
	b.timer.Stop()
	b.turn.Close()
	b.turn = nil
	b.reply, b.status = b.finish(result, status), status
	b.finish = nil
	b.timer = time.AfterFunc(30*time.Second, b.forget)
}
func (b *browserTurn) expire() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.turn != nil {
		b.complete(Object{"error": "网页已停止推进本轮设备助手"}, 504)
	}
}

// Idle includes turns waiting for the browser's next step. Completed
// responses cached briefly for retransmission do not own a device.
func (r *BrowserTurns) Idle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.active {
		if !b.mu.TryLock() {
			return false
		}
		running := b.turn != nil
		b.mu.Unlock()
		if running {
			return false
		}
	}
	return !r.stopped
}

func (r *BrowserTurns) Close() {
	r.mu.Lock()
	r.stopped = true
	all := r.active
	r.active = nil
	r.mu.Unlock()
	for _, b := range all {
		b.expire()
		b.mu.Lock()
		b.timer.Stop()
		b.mu.Unlock()
	}
}
