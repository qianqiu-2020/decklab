//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationlink"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

type linkManager struct {
	// wiring orders open admission against manual rewiring only. No driver
	// execution, polling, or HTTP response runs under this lock.
	wiring      sync.Mutex
	mu          sync.Mutex
	stopping    bool
	scanning    bool
	scanned     time.Time
	requests    sync.WaitGroup
	definitions map[string]string
	bindings    map[string]stationtask.LinkBinding
	specs       map[string]stationlink.Spec
	seen        map[string]linkObservation
	sessions    map[string]*activeLink
	readers     chan struct{}
	inspecting  map[string]chan struct{}
	disabled    bool
	usb         func(context.Context, string) string
}

func (s *Station) initLinks(ctx context.Context) error {
	if s.config.simulated {
		return nil
	}
	specs, loadErr := stationlink.Load(s.config.ChannelPlugins)
	held, err := s.registry.LinkLeases(ctx)
	if err != nil {
		return err
	}
	if len(specs) == 0 && len(held) == 0 && loadErr == nil {
		return nil
	}
	lm := &linkManager{
		definitions: map[string]string{}, specs: map[string]stationlink.Spec{},
		seen: map[string]linkObservation{}, sessions: map[string]*activeLink{},
		readers: make(chan struct{}, 4), inspecting: map[string]chan struct{}{},
		disabled: loadErr != nil, usb: s.channelUSBInstance,
	}
	if lm.bindings, err = s.registry.LinkBindings(ctx); err != nil {
		return err
	}
	// Treat every protocol of a physical resource as a single piece of
	// wiring. A plugin upgrade or policy change invalidates old assignments.
	groups := map[string]map[string]string{}
	for _, spec := range specs {
		if groups[spec.Resource] == nil {
			groups[spec.Resource] = map[string]string{}
		}
		groups[spec.Resource][spec.ID] = spec.Revision
		lm.specs[spec.ID] = spec
	}
	for resource, aliases := range groups {
		lm.definitions[resource] = stationconfig.Digest(aliases)
		if b, ok := lm.bindings[resource]; ok && b.Definition != lm.definitions[resource] {
			delete(lm.bindings, resource)
		}
	}
	s.links = lm
	s.workers.Go(func() {
		<-s.ctx.Done()
		lm.mu.Lock()
		lm.stopping = true
		lm.mu.Unlock()
		lm.requests.Wait()
	})
	return nil
}

func (lm *linkManager) begin() bool {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	if lm.stopping {
		return false
	}
	lm.requests.Add(1)
	return true
}

func (lm *linkManager) channel(id string) (stationlink.Spec, bool) {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	return lm.channelLocked(id)
}

func (lm *linkManager) channelLocked(id string) (stationlink.Spec, bool) {
	spec, ok := lm.specs[id]
	if !ok {
		return spec, false
	}
	if spec.Binding == "manual" {
		b, exists := lm.bindings[spec.Resource]
		if exists {
			spec.Display = b.Display
			spec.Serial = b.Serial
			if stationtask.IsPortControlKey(b.Serial) {
				spec.Serial = ""
				spec.PortMode = true
			}
		}
		spec.Revision = stationconfig.Digest([]string{lm.definitions[spec.Resource], spec.ID, b.Revision})
	}
	return spec, true
}

type linkObservation struct {
	identity stationlink.Identity
	instance string
	revision string
	at       time.Time
	err      error
}

// USB positions can be reused. Pin the host enumeration as well as the
// driver's generation. A remembered path by itself is never a capability.
func (o linkObservation) generation() string {
	if o.err != nil || o.identity.Generation == "" {
		return ""
	}
	if o.identity.USBPath == "" {
		return o.identity.Generation
	}
	return stationconfig.Digest([]string{o.identity.Resource, o.identity.Generation, o.identity.USBPath, o.instance})
}

func (lm *linkManager) last(spec stationlink.Spec) linkObservation {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	o := lm.seen[spec.ID]
	if o.revision != spec.Revision {
		return linkObservation{}
	}
	return o
}

// Coalesce simultaneous refreshes. A probe must never open a control session.
// A busy browser cannot create a process per device per inventory update.
func (lm *linkManager) observe(ctx context.Context, spec stationlink.Spec) linkObservation {
	lm.mu.Lock()
	if pending := lm.inspecting[spec.ID]; pending != nil {
		lm.mu.Unlock()
		select {
		case <-ctx.Done():
			return linkObservation{err: ctx.Err()}
		case <-pending:
			return lm.last(spec)
		}
	}
	wait := make(chan struct{})
	lm.inspecting[spec.ID] = wait
	lm.mu.Unlock()
	defer func() { lm.mu.Lock(); delete(lm.inspecting, spec.ID); close(wait); lm.mu.Unlock() }()
	select {
	case <-ctx.Done():
		return linkObservation{err: ctx.Err()}
	case lm.readers <- struct{}{}:
	}
	defer func() { <-lm.readers }()
	identity, err := spec.Discover(ctx)
	o := linkObservation{identity: identity, revision: spec.Revision, at: time.Now(), err: err}
	if err == nil && identity.USBPath != "" {
		o.instance = lm.usb(ctx, identity.USBPath)
		if o.instance == "" {
			o.err = stationlink.ErrIdentity
		}
	}
	if ctx.Err() == nil {
		lm.mu.Lock()
		// A slow discovery can overlap a new manual binding. Only cache
		// observations taken against the current wiring.
		if current, ok := lm.channelLocked(spec.ID); ok && current.Revision == spec.Revision {
			lm.seen[spec.ID] = o
		} else {
			o.err = stationlink.ErrIdentity
		}
		lm.mu.Unlock()
	}
	return o
}

func (lm *linkManager) reference(spec stationlink.Spec, o linkObservation) string {
	if spec.PortMode {
		lm.mu.Lock()
		defer lm.mu.Unlock()
		if current, ok := lm.channelLocked(spec.ID); ok && current.PortMode && spec.Revision == current.Revision {
			return lm.bindings[spec.Resource].Serial
		}
		return ""
	}
	if spec.Binding == "auto" {
		return o.identity.Serial
	}
	return spec.Serial
}

func (s *Station) linkDevice(ref string) (view, error) {
	if ref == "" {
		return view{}, nil
	}
	if stationtask.IsPortControlKey(ref) {
		rows, _ := s.views()
		for _, v := range rows {
			if v.live() && v.byPort() && v.controlKey() == ref && s.current(v) {
				return v, nil
			}
		}
		return view{}, problem(409, "接口设备已断开或管理模式已变化")
	}
	v, e := s.selectView("", ref, "")
	if e != nil || v.b == nil || v.byPort() || !s.current(v) {
		return view{}, problem(409, "未找到唯一匹配的已登记板卡")
	}
	return v, nil
}

func linkConnection(v view) string {
	if v.live() {
		return v.connection()
	}
	return ""
}

func (s *Station) bindLink(r request, out object) error {
	m := r.data
	lm := s.links
	lm.wiring.Lock()
	defer lm.wiring.Unlock()
	spec, ok := lm.channel(text(m, "channel"))
	if !ok || spec.Binding != "manual" {
		return problem(400, "仅手动通路可修改接线")
	}
	if spec.Revision != text(m, "revision") {
		return problem(409, "接线已变化，请刷新通路列表")
	}
	sn, conn := text(m, "serial"), text(m, "connection_id")
	if sn != "" {
		if !stationuart.UsableSerial(sn) {
			return problem(400, "请输入有效的已登记板号")
		}
		v, err := s.linkDevice(sn)
		if err != nil {
			return err
		}
		if conn != "" && conn != linkConnection(v) {
			return problem(409, "板卡连接已变化")
		}
	} else if conn != "" {
		v, err := s.selectView("", "", conn)
		if err != nil || !v.byPort() || !v.live() || !s.current(v) {
			return problem(409, "请选择接口模式下的当前设备")
		}
		sn = v.controlKey()
	}
	display := text(m, "display")
	if display == "" {
		display = spec.Display
	}
	b := stationtask.LinkBinding{Resource: spec.Resource, Definition: lm.definitions[spec.Resource], Revision: randomID(), Serial: sn, Display: display}
	if err := s.registry.SetLinkBinding(r.ctx, b, conn); err != nil {
		return err
	}
	lm.mu.Lock()
	lm.bindings[b.Resource] = b
	lm.mu.Unlock()
	next, _ := lm.channel(spec.ID)
	out["result"] = object{"revision": next.Revision, "display": display, "bound": sn != ""}
	return nil
}

func (s *Station) recoverLink(r request, out object) error {
	lm := s.links
	id := text(r.data, "session_id")
	lm.wiring.Lock()
	defer lm.wiring.Unlock()
	held, e := s.registry.LinkLeases(r.ctx)
	if e != nil {
		return e
	}
	for _, l := range held {
		if l.ID != id {
			continue
		}
		lm.mu.Lock()
		running := lm.sessions[id] != nil
		lm.mu.Unlock()
		if running || l.State != "recovery" {
			return problem(423, "通路仍在运行或正在关闭")
		}
		out["channel"] = l.Channel
		return s.registry.ReleaseLink(r.ctx, id)
	}
	return problem(404, "没有对应的恢复占用")
}

func (lm *linkManager) ids() []string { return slices.Sorted(maps.Keys(lm.specs)) }
func (o linkObservation) state() string {
	switch {
	case o.at.IsZero():
		return "configured"
	case errors.Is(o.err, stationlink.ErrIdentity):
		return "changed"
	case o.err != nil:
		return "offline"
	default:
		return "available"
	}
}
