//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationlink"
	"decklab/mcp-gateway/internal/stationtask"
)

// An active session is never reconstructed from a database row. The row
// reserves the interface, the live process owns it, and the original caller
// alone can send actions through the open handle.
type activeLink struct {
	spec        stationlink.Spec
	lease       stationtask.LinkLease
	observation linkObservation
	caller      string
	grant       int64
	driver      *stationlink.Session
	operation   sync.Mutex
	deadline    atomic.Pointer[time.Time]
	closing     atomic.Bool
	closeOnce   sync.Once
	closeErr    error
}

func (s *Station) linkLease(r request, spec stationlink.Spec, o linkObservation) (stationtask.LinkLease, view, error) {
	ref := s.links.reference(spec, o)
	l := stationtask.LinkLease{Actor: r.actor, ClientID: r.client, Channel: spec.ID, Resource: spec.Resource, Mode: spec.Mode,
		BoardPolicy: spec.BoardPolicy, Conflicts: spec.Conflicts, Serial: ref, Generation: o.generation()}
	if !r.permitsLink(spec, ref) {
		return l, view{}, problem(403, "没有这条通路的权限")
	}
	if ref == "" && spec.Binding != "standalone" {
		return l, view{}, problem(409, "请先核对通路绑定的设备")
	}
	v, err := s.linkDevice(ref)
	l.ConnectionID = linkConnection(v)
	return l, v, err
}

func linkDeadline(r request) time.Time {
	ttl, _ := intField(r.data, "ttl", 300, 30, 3600)
	return time.Now().Add(time.Duration(ttl) * time.Second)
}

func (s *Station) reserveLink(r request, spec stationlink.Spec, o linkObservation) (*activeLink, error) {
	lm := s.links
	lm.wiring.Lock()
	defer lm.wiring.Unlock()
	current, ok := lm.channel(spec.ID)
	if !ok || spec.Revision != current.Revision || o.revision != spec.Revision || o.generation() == "" || o.generation() != text(r.data, "generation") {
		return nil, problem(409, "通路或探头连接已变化，请刷新后重新选择")
	}
	l, v, err := s.linkLease(r, spec, o)
	if err != nil {
		return nil, err
	}
	if text(r.data, "serial") != v.serial() || text(r.data, "connection_id") != l.ConnectionID {
		return nil, problem(409, "设备或接线已变化，请重新核对")
	}
	if err := s.grants.CheckActor(r.ctx, r.actor, r.generation); err != nil {
		return nil, err
	}
	l.ID = randomID()
	deadline := linkDeadline(r)
	l.Expires = float64(deadline.UnixNano()) / 1e9
	// Bound concurrent long-lived child processes, including in shared mode.
	lm.mu.Lock()
	full := len(lm.sessions) >= 128
	lm.mu.Unlock()
	if full {
		return nil, problem(429, "通路会话数已达工位上限")
	}
	release, e := s.guardLinkAcquisition(r.ctx, l)
	if e != nil {
		return nil, e
	}
	defer release()
	if e = s.registry.AcquireLink(r.ctx, l); e != nil {
		return nil, e
	}
	a := &activeLink{spec: spec, lease: l, observation: o, caller: r.linkCaller(), grant: r.generation}
	a.deadline.Store(&deadline)
	// Only publish fully initialized handles for calls. A nil driver reserves
	// the session against recovery while the process is still starting.
	lm.mu.Lock()
	lm.sessions[l.ID] = a
	lm.mu.Unlock()
	return a, nil
}

func (s *Station) openLink(r request, out object) error {
	lm := s.links
	spec, ok := lm.channel(text(r.data, "channel"))
	if !ok || !r.managesLinks() && !spec.AllowAgent {
		return problem(404, "未找到可用通路")
	}
	if spec.Revision != text(r.data, "revision") {
		return problem(409, "通路配置已变化，请刷新后重新选择")
	}
	if spec.Binding != "auto" && !r.permitsLink(spec, lm.reference(spec, linkObservation{})) {
		return problem(403, "没有这条通路的权限")
	}
	o := lm.observe(r.ctx, spec)
	if o.err != nil {
		return problem(409, "未能核实通路或探头连接，请重新检测")
	}
	a, err := s.reserveLink(r, spec, o)
	if err != nil {
		return err
	}
	out["session_id"] = a.lease.ID
	ctx, cancel := context.WithDeadline(r.ctx, *a.deadline.Load())
	defer cancel()
	if err = s.checkLink(ctx, a); err != nil {
		s.finishLink(a, false)
		return err
	}
	driver, e := spec.Open(ctx, o.identity, a.lease.ID)
	if e != nil {
		if closeErr := s.finishLink(a, errors.Is(e, stationlink.ErrCleanup)); closeErr != nil {
			out["state"] = "unknown"
			return closeErr
		}
		return problem(409, "打开通路失败，请核对探头和驱动")
	}
	// Recheck after the potentially slow open. Do not hand an expired,
	// replaced or revoked session to a client.
	if e = s.checkLink(ctx, a); e != nil {
		cleanup := driver.Close()
		if closeErr := s.finishLink(a, cleanup != nil); closeErr != nil {
			out["state"] = "unknown"
			return closeErr
		}
		return e
	}
	lm.mu.Lock()
	a.driver = driver
	lm.mu.Unlock()
	lm.requests.Go(func() { s.watchLink(a) })
	out["expires"] = a.lease.Expires
	return nil
}

func (s *Station) checkLink(ctx context.Context, a *activeLink) error {
	l := a.lease
	if a.closing.Load() || !a.deadline.Load().After(time.Now()) {
		return problem(409, "通路会话已结束")
	}
	if err := s.grants.CheckActor(ctx, l.Actor, a.grant); err != nil {
		return err
	}
	v, err := s.linkDevice(l.Serial)
	if err != nil || linkConnection(v) != l.ConnectionID {
		return problem(409, "设备连接已变化，请重新检测通路")
	}
	o := a.observation
	if p := o.identity.USBPath; p != "" && s.links.usb(ctx, p) != o.instance {
		return problem(409, "USB 已重新枚举，请重新检测通路")
	}
	return s.registry.CheckLink(ctx, l.ID)
}

func (s *Station) useLink(r request, out object) error {
	lm := s.links
	lm.mu.Lock()
	a := lm.sessions[text(r.data, "session_id")]
	ready := a != nil && a.driver != nil
	lm.mu.Unlock()
	if !ready || a.caller != r.linkCaller() || !r.permitsLink(a.spec, a.lease.Serial) {
		return problem(404, "未找到当前客户端的通路会话")
	}
	if sn := text(r.data, "serial"); sn != "" && sn != a.lease.Serial {
		return problem(403, "板号与通路会话不符")
	}
	out["channel"] = a.spec.ID
	if text(r.data, "action") == "close" {
		return s.finishLink(a, false)
	}
	if !a.operation.TryLock() {
		return problem(423, "该通路正在执行操作")
	}
	defer a.operation.Unlock()
	op := text(r.data, "operation")
	params, _ := r.data["params"].(object)
	if r.data["action"] == "call" && a.spec.Validate(op, params) != nil {
		return problem(400, "通路不支持该操作或参数")
	}
	ctx, cancel := context.WithDeadline(r.ctx, *a.deadline.Load())
	defer cancel()
	if err := s.checkLink(ctx, a); err != nil {
		s.finishLink(a, false)
		return err
	}
	if err := a.driver.Verify(ctx); err != nil {
		s.finishLink(a, false)
		return problem(409, "驱动或探头身份已变化，请重新打开通路")
	}
	if err := s.checkLink(ctx, a); err != nil {
		s.finishLink(a, false)
		return err
	}
	if r.data["action"] == "renew" {
		next := linkDeadline(r)
		expires := float64(next.UnixNano()) / 1e9
		if e := s.registry.RenewLink(ctx, a.lease.ID, expires); e != nil {
			s.finishLink(a, false)
			return e
		}
		a.deadline.Store(&next)
		if a.closing.Load() {
			return problem(409, "通路会话已结束")
		}
		out["expires"] = expires
		return nil
	}
	result, e := a.driver.Call(ctx, text(r.data, "request_id"), op, params)
	if e != nil {
		if errors.Is(e, stationlink.ErrParams) {
			return problem(400, "通路不支持该操作或参数")
		}
		s.finishLink(a, false)
		out["state"] = "unknown"
		return problem(502, "驱动未能确认执行结果，请先核对设备，不要重复发送操作")
	}
	out["result"] = result
	return nil
}

// An expired write reservation must not keep unrelated routes occupied.
// Close the real handle first, then release exactly this reservation. Only
// unconfirmed cleanup (or an interrupted collector) needs manual recovery.
func (s *Station) finishLink(a *activeLink, uncertain bool) error {
	a.closeOnce.Do(func() {
		a.closing.Store(true)
		if a.driver != nil && a.driver.Close() != nil {
			uncertain = true
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if !uncertain {
			a.closeErr = s.registry.ReleaseLink(ctx, a.lease.ID)
		}
		if uncertain || a.closeErr != nil {
			_ = s.registry.FenceLink(ctx, a.lease.ID)
			a.closeErr = problem(503, "未能确认驱动已停止或资源已释放，请在扩展通路中核对")
		}
		s.links.mu.Lock()
		delete(s.links.sessions, a.lease.ID)
		s.links.mu.Unlock()
	})
	return a.closeErr
}

func (s *Station) watchLink(a *activeLink) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	defer s.finishLink(a, false)
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-a.driver.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
			err := s.checkLink(ctx, a)
			cancel()
			if err != nil {
				return
			}
		}
	}
}
