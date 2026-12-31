//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationdesktop"
	"decklab/mcp-gateway/internal/stationtask"
)

func desktopContract() object {
	return object{
		"availability_endpoint": "/api/desktop/sessions", "discovery_endpoint": "/api/desktop/discover", "discovery_scope": "known-board-ips-and-fixed-ports",
		"configuration_endpoint": "/api/desktop/configure", "configuration_owner_only": true, "configuration_storage": "existing-web-settings-desktop-document",
		"automatic_connection": object{"endpoint": "/api/desktop/quick-open", "owner_only": false, "device_maintainer": true, "availability_field": "setup.quick_connect", "login_stage_endpoint": "/api/desktop/login-stage"},
		"automatic_detection":  object{"availability_field": "setup.auto_detect", "owner_only": true, "requires_current_connection": true, "order": []string{"adb", "serial-ssh"}},
		"spectator":            object{"endpoint": "/api/desktop/preview", "owner_only": true, "requires_current_connection": true},
		"providers":            []string{"helper", "vnc", "rdp"}, "capture": "png", "input_actions": []string{"click", "drag", "scroll", "key", "text"},
		"requires_identified_board": true, "requires_configuration": false, "fresh_frame_required": true, "continuous_browser_stream": true,
		"stream_endpoint": "/api/desktop/stream", "stream_subprotocol": "decklab-desktop-v1", "view_stream_subprotocol": "decklab-desktop-view-v1",
		"stream_providers": []string{"vnc", "rdp"}, "server_credentials_only": true, "stream_input": []string{"pointer", "key", "wheel", "text", "clipboard", "clipboard-read", "release_all"},
		"clipboard":                object{"endpoint": "/api/desktop/clipboard", "owner_only": true, "requires_current_connection": true, "requires_fresh_frame": true, "actions": []string{"read", "write"}, "write_task_kind": "desktop-input"},
		"cross_platform_exclusive": false,
	}
}

// The pool lock serializes reservations and configuration changes, never
// network I/O. Each board has exactly one entry, including while opening.
type desktopPool struct {
	mu        sync.Mutex
	closing   bool
	boards    map[string]*desktopSession
	discovery stationdesktop.Discovery
	active    atomic.Pointer[object]
	adbPath   func() string // isolated desktop tests supply their own ADB peer
}
type desktopSession struct {
	s                                     *Station
	id, serial, connection, actor, client string
	member                                object
	created                               float64
	ctx                                   context.Context
	cancel                                context.CancelFunc
	mu, stageMu                           sync.Mutex
	closed, systemLogin, autoUSB          bool
	autoDetect                            bool
	usesADB                               atomic.Bool
	serialLink                            *desktopSerialLink
	config                                object
	stage, usbBoot                        string
	initialUser                           *initialDesktop
	worker                                *stationdesktop.Worker
	releaseTransport                      func()
	streamDone                            chan struct{}
	streamViewOnly                        bool
	control                               *desktopInputOwner
	frame                                 desktopFrame
	preview                               string
	previewAt                             time.Time
}
type desktopFrame struct {
	id   string
	mode stationdesktop.Mode
	at   time.Time
}

// Keep only the last successfully opened, lease-bound agent session on
// this attachment. Never retain the lease token, worker or desktop settings.
type desktopLeaseIdentity struct {
	sid, actor, serial, lease string
	generation                int64
}

func (s *Station) leasedDesktopIdentity(r request, v view, sid string) (desktopLeaseIdentity, error) {
	if !strings.HasPrefix(r.actor, "shared-agent/") || r.reservedDesktop() || sid == "" ||
		!v.live() || text(r.data, "serial") != v.serial() || text(r.data, "connection_id") != v.connection() {
		return desktopLeaseIdentity{}, nil
	}
	proof, err := r.proof()
	if err != nil || proof == nil {
		return desktopLeaseIdentity{}, err
	}
	if _, err := s.registry.Lease(r.ctx, stationtask.LeaseRequest{Action: "check", Required: true, Serial: v.serial(),
		Actor: r.actor, ClientID: r.client, Proof: proof}); err != nil {
		return desktopLeaseIdentity{}, err
	}
	return desktopLeaseIdentity{sid: sid, actor: r.actor, serial: v.serial(), lease: proof.ID, generation: proof.Generation}, nil
}

func (s *Station) desktopAlreadyClosed(r request, v view, sid string) bool {
	id, err := s.leasedDesktopIdentity(r, v, sid)
	if err != nil || id.sid == "" || !s.current(v) || s.grants.CheckActor(r.ctx, r.actor, r.generation) != nil {
		return false
	}
	// The worker exits when the board reboots. close removes the pool
	// entry only after stopping the stream, worker and input owner. Any
	// subsequent open invalidates this receipt, even if that open fails.
	p := &s.desktops
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.closing && p.boards[v.serial()] == nil && v.a.leasedDesktop == id
}

func (p *desktopPool) get(serial string) *desktopSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.boards[serial]
}
func (p *desktopPool) close(actor string) {
	p.mu.Lock()
	if actor == "" {
		p.closing = true
	}
	var sessions []*desktopSession
	for _, d := range p.boards {
		if actor == "" || d.actor == actor {
			sessions = append(sessions, d)
			d.cancel()
		}
	}
	p.mu.Unlock()
	for _, d := range sessions {
		d.close()
	}
}

// Published once per keyboard handoff. A lease only owns a control
// acquired with that exact proof, never a viewer or an older controller.
type desktopInputOwner struct {
	session    *desktopSession
	target     *attachment
	leaseID    string
	generation int64
}

// The session's actor, client and membership already identify its only
// controller. Control lasts until confirmed key-up or close, independently
// of terminal ownership. Never clear a replacement session's control.
func (d *desktopSession) release() {
	if c := d.control; c != nil {
		c.target.desktopInput.CompareAndSwap(c, nil)
		d.control = nil
	}
}

func (r request) checkDesktopInput(a *attachment) error {
	if c := a.desktopInput.Load(); c != nil && !c.session.controls(r) {
		return problem(423, "desktop input is controlled by another client")
	}
	return nil
}

func (d *desktopSession) close() {
	d.cancel()
	d.mu.Lock()
	if live := d.streamDone; live != nil {
		d.mu.Unlock()
		<-live
		d.mu.Lock()
	}
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.closed = true
	if d.worker != nil {
		d.worker.Close()
		if d.transport() == "usb" {
			d.log("desktop-adb", "USB 桌面通道已关闭")
		}
	}
	if d.releaseTransport != nil {
		d.releaseTransport()
	}
	d.release()
	p := &d.s.desktops
	p.mu.Lock()
	if p.boards[d.serial] == d {
		delete(p.boards, d.serial)
	}
	p.mu.Unlock()
}
func (d *desktopSession) log(action, detail string) {
	_ = d.s.registry.DesktopActivity(context.Background(), d.serial, d.actor, action, detail)
}

// A stream and an input handoff are separate. An observer never acquires
// the keyboard. Avoid waiting on an RDP or VNC operation in the directory.
func (d *desktopSession) activity() object {
	status := object{"mode": "busy", "actor": d.actor, "client_id": d.client}
	if !d.mu.TryLock() {
		return status
	}
	defer d.mu.Unlock()
	if d.closed || d.worker == nil || d.ctx.Err() != nil {
		return status
	}
	status["transport"] = d.transport()
	if provider := text(d.config, "provider"); provider == "rdp" || provider == "vnc" {
		status["provider"] = provider
	}
	switch {
	case d.control != nil:
		status["mode"] = "control"
	case d.streamDone != nil && d.streamViewOnly:
		status["mode"] = "view"
	default:
		status["mode"] = "connected"
	}
	return status
}

func (d *desktopSession) controls(r request) bool {
	return d.actor == r.actor && d.client == r.client && (r.actor != "web" || text(d.member, "id") == text(r.member, "id"))
}
func (d *desktopSession) transport() string {
	if d.config["provider"] == "helper" {
		return "helper"
	}
	if d.config["transport"] == "usb" {
		return "usb"
	}
	return "network"
}
func (d *desktopSession) clipboard() object {
	if d.worker == nil {
		return nil
	}
	clip, _ := d.worker.Capabilities()["clipboard"].(object)
	return clip
}
func (d *desktopSession) public(r request) object {
	c := d.config
	m := object{"id": d.id, "serial": d.serial, "connection_id": d.connection, "actor": d.actor, "display": c["display"], "display_kind": c["display_kind"], "created": d.created, "provider": c["provider"], "transport": d.transport(), "login_stage": d.stage, "scale": 1, "needs_observation": d.frame.id == ""}
	if d.member != nil {
		m["collaborator"] = d.member
	}
	if c["scale"] != nil {
		m["scale"] = c["scale"]
	}
	if d.controls(r) {
		m["client_id"] = d.client
		if d.autoUSB {
			m["auto_usb"] = true
		}
		if d.autoDetect {
			m["auto_detect"], m["identified_via"] = true, "adb"
			if d.serialLink != nil {
				m["identified_via"] = "serial-ssh"
			}
		}
		if d.usbBoot != "" && d.worker != nil && r.reservedDesktop() {
			m["boot_id"] = d.usbBoot
		}
		if clip := d.clipboard(); !reservedDesktop.MatchString(d.id) && clip != nil && (r.actor == "web" || r.boardMaintainer()) {
			m["clipboard"] = object{"read": clip["read"] == true, "write": clip["discrete_write"] == true, "encoding": clip["encoding"]}
		}
	}
	return m
}
func (s *Station) desktopTarget(r request) (view, error) {
	if r.connection != "" && !r.reservedDesktop() || r.share != "" {
		return view{}, problem(403, "desktop requires a registered board grant")
	}
	v, e := r.target(s)
	if e != nil {
		return view{}, e
	}
	if v.serial() == "" {
		return view{}, problem(409, "图形操作需要已识别的板卡")
	}
	if conflict, e := s.registry.DesktopConflict(r.ctx, v.serial()); e != nil {
		return view{}, e
	} else if conflict {
		return view{}, problem(409, "请先处理板卡身份冲突")
	}
	return v, nil
}
func (s *Station) desktopConfig(serial string) (object, string, error) {
	boards, revision, err := s.desktopConfigs()
	return stationconfig.ObjectAt(boards, serial), revision, err
}

func (s *Station) desktopConfigs() (object, string, error) {
	snapshot, e := stationconfig.Load(s.settingsPath())
	if e != nil {
		return nil, "", e
	}
	// The general settings editor stages its changes for activation. Only
	// desktop/configure makes one board's settings immediately effective.
	active := s.desktops.active.Load()
	if active == nil {
		docs := snapshot.Documents
		if s.config.Settings != nil {
			docs = s.config.Settings.Documents()
			if docs == nil {
				return nil, "", problem(409, "桌面配置无效")
			}
		}
		doc := stationconfig.ObjectAt(docs, "desktop")
		if _, ok := docs["desktop"]; ok && stationdesktop.Validate(doc) != nil {
			return nil, "", problem(409, "桌面配置无效")
		}
		boards := stationconfig.ObjectAt(doc, "boards")
		if boards == nil {
			boards = object{}
		}
		s.desktops.active.CompareAndSwap(nil, &boards)
		active = s.desktops.active.Load()
	}
	return *active, snapshot.Revision, nil
}

// Expose only the active per-board policy. Inspecting it must not start a
// worker, discover hosts, or return any part of the desktop connection.
func (s *Station) describeDesktopAccess(rows []object) {
	boards, _, err := s.desktopConfigs()
	if err != nil {
		return
	}
	for _, row := range rows {
		sn := text(row, "serial")
		if sn == "" {
			continue
		}
		row["desktop_access"] = desktopAccess(stationconfig.ObjectAt(boards, sn))
	}
}

func desktopAccess(c object) string {
	if stationdesktop.AgentAllowed(c) {
		return "allowed"
	}
	return "disabled"
}

func (s *Station) desktop(r request) (int, object, error) {
	status, data, e := s.desktopRoute(r)
	if e != nil {
		if data == nil {
			data = object{}
		}
		if data["code"] == nil {
			data["code"] = "desktop-error"
		}
		switch {
		case errors.Is(e, stationdesktop.ErrWorker):
			e = problem(502, "远程桌面不可用，请检查服务端连接")
		case errors.Is(e, stationdesktop.ErrReservation), errors.Is(e, stationdesktop.ErrActivity):
			e = problem(423, e.Error())
		case errors.Is(e, stationconfig.ErrRevision):
			e = problem(409, "配置已改变，请重新加载")
		}
	}
	return status, data, e
}
func (s *Station) desktopRoute(r request) (int, object, error) {
	route := strings.TrimPrefix(r.path, "desktop/")
	get := route == "sessions" || route == "frame" || route == "preview"
	if get != (r.data == nil) {
		return 405, nil, problem(405, "method not allowed")
	}
	if r.reservedDesktop() {
		return s.reservedRoute(r, route)
	}
	v, e := s.desktopTarget(r)
	if e != nil {
		return 400, nil, e
	}
	sn := v.serial()
	c, rev, e := s.desktopConfig(sn)
	if e != nil {
		return 503, nil, e
	}
	allowed := r.actor == "web" || stationdesktop.AgentAllowed(c)
	if _, set := r.data["auto_detect"]; set {
		if route != "quick-open" || r.data["auto_detect"] != true || !r.only("auto_detect", "revision") {
			return 400, nil, problem(400, "自动识别仅用于独立的桌面快速连接")
		}
		if !desktopAutoOwner(r) {
			return 403, nil, problem(403, "只有工位主用户可以使用串口识别桌面")
		}
		if !desktopAutoAvailable(r, v, c) || text(r.data, "serial") != sn || text(r.data, "connection_id") != v.connection() || rev == "" || text(r.data, "revision") != rev {
			return 409, nil, problem(409, "板卡或桌面设置已改变，请重新打开桌面")
		}
	}
	switch route {
	case "sessions":
		data, e := s.desktopList(r, v, c, rev)
		return 200, data, e
	case "discover":
		if s.missingMacDesktop() {
			return 409, object{"code": "desktop-component-missing"}, problem(409, "此工位尚未安装桌面组件")
		}
		if !r.owner && (r.data["host"] != nil || r.data["provider"] != nil || r.data["port"] != nil) {
			return 403, nil, problem(403, "只能检测该设备已识别的 IP 和固定端口")
		}
		data, e := s.desktops.discovery.Scan(r.ctx, sn, v.connection(), stationdesktop.Hosts(v.b.info), r.data)
		if errors.Is(e, stationdesktop.ErrBusy) {
			return 429, nil, problem(429, e.Error())
		}
		if e != nil {
			return 400, nil, problem(400, e.Error())
		}
		if !s.current(v) {
			return 409, nil, problem(409, "设备身份或地址已改变，请重新检测")
		}
		return 200, maps.Clone(data), nil
	case "configure":
		data, e := s.configureDesktop(r, v)
		return 200, data, e
	}
	if !allowed {
		return 404, nil, problem(404, "此设备未向 AI 开放桌面")
	}
	if route == "preview" {
		if r.actor != "web" && !r.boardMaintainer() {
			return 403, nil, problem(403, "旁观桌面需要网页协作权限或板卡维护授权")
		}
		if r.q.Get("serial") == "" || r.q.Get("connection_id") == "" || !v.live() {
			return 409, nil, problem(409, "旁观桌面需要确认板号和当前连接")
		}
		data, e := s.previewDesktop(r, v)
		return 200, data, e
	}
	if route == "quick-open" || route == "login-stage" {
		if r.actor != "web" && (!r.boardMaintainer() || text(r.data, "connection_id") == "") {
			return 403, nil, problem(403, "自动连接需要板卡维护授权和当前连接")
		}
	}
	if route == "open" || route == "quick-open" {
		data, e := s.openDesktop(r, v, c, route == "quick-open")
		return 200, data, e
	}
	sid := r.q.Get("sid")
	if !get {
		sid = text(r.data, "sid")
	}
	d := s.desktops.get(sn)
	if route == "close" && d == nil && s.desktopAlreadyClosed(r, v, sid) {
		return 200, object{"ok": true, "already_closed": true, "sid": sid, "serial": sn, "connection_id": v.connection()}, nil
	}
	if d == nil || sid != d.id || r.actor != "web" && d.actor != r.actor {
		return 404, nil, problem(404, "desktop session not found")
	}
	if route == "close" {
		takeover := !d.controls(r)
		if takeover && (!r.owner || r.data["takeover"] != true) {
			return 403, nil, problem(403, "其他页面或 Agent 的桌面连接需要人工明确断开")
		}
		d.close()
		if takeover {
			_ = s.registry.DesktopActivity(r.ctx, sn, r.actor, "desktop-disconnect-previous", sid)
		}
		return 200, object{"ok": true}, nil
	}
	if reservedDesktop.MatchString(d.id) || !d.controls(r) {
		return 403, nil, problem(403, "此桌面属于其他操作者，请使用旁观桌面")
	}
	if d.connection != v.connection() {
		return 409, nil, problem(409, "板卡接线已变化，请关闭原会话后重新打开桌面")
	}
	switch route {
	case "frame":
		data, e := d.capture(r, v)
		return 200, data, e
	case "login-stage":
		return d.loginStage(r, v, c)
	case "input", "clipboard":
		return d.input(r, v, route == "clipboard")
	}
	return 404, nil, problem(404, "unknown desktop route")
}

// Only a complete Mac bundle can start a new desktop. Always leave
// session lookup and closing available, even during a component change.
func (s *Station) missingMacDesktop() bool {
	return runtime.GOOS == "darwin" && s.config.DesktopWorker == "" &&
		s.config.DesktopWorkerResolver == nil && stationdesktop.MacExecutable(s.config.BundleRoot) == ""
}

// The client has to match the currently available tools. A tool that appeared
// after startup cannot revive a client created without ADB. Keep the owner's
// separate serial fallback available even when USB is not ready.
func (s *Station) desktopADB() string {
	if !s.config.ADB.Ready() {
		return ""
	}
	if path := s.desktops.adbPath; path != nil {
		return path()
	}
	return stationadb.Executable()
}

func (s *Station) desktopSetup(r request, v view, c object, rev string) (object, error) {
	hosts := stationdesktop.Hosts(v.b.info)
	usb := s.desktopUSBAvailable(v, c)
	m := object{"revision": rev, "connection": stationdesktop.Fields(c), "hosts": hosts, "os_family": "", "suggested_user": "", "protocols": []string{"vnc", "rdp"}, "quick_connect": usb && stationdesktop.Eligible(c, hosts)}
	m["usb_recovery"] = r.owner && usb
	m["auto_detect"] = rev != "" && desktopAutoAvailable(r, v, c)
	if m["auto_detect"] == true && (c == nil || c["transport"] == "auto") {
		m["quick_connect"] = true
	}
	if v.live() {
		meta, e := s.sshMetadata(r.ctx, v)
		if e != nil {
			return nil, e
		}
		m["os_family"] = text(meta, "os_family")
		if m["os_family"] == "" && meta["saved"] == true {
			m["suggested_user"] = meta["user"]
		}
	}
	return m, nil
}

func (s *Station) desktopList(r request, v view, c object, rev string) (object, error) {
	data := object{"supported": false, "sessions": []object{}}
	display := c
	if r.actor == "web" {
		setup, e := s.desktopSetup(r, v, c, rev)
		if e != nil {
			return nil, e
		}
		data["setup"] = setup
	}
	if r.actor != "web" && !stationdesktop.AgentAllowed(c) {
		data["reason"] = "此设备未向 AI 开放桌面"
		return data, nil
	}
	if d := s.desktops.get(v.serial()); d != nil && (r.actor == "web" || d.actor == r.actor) {
		d.mu.Lock()
		if !d.closed && d.worker != nil {
			data["sessions"] = []object{d.public(r)}
			// A different image may now be running on the same board.
			// Only report its live display here, keeping setup and access
			// decisions bound to the saved configuration.
			display = d.config
			if c == nil {
				c = d.config
			}
		}
		d.mu.Unlock()
	}
	if s.missingMacDesktop() && len(data["sessions"].([]object)) == 0 {
		data["code"] = "desktop-component-missing"
		data["reason"] = "此工位尚未安装桌面组件"
		if setup, ok := data["setup"].(object); ok {
			setup["quick_connect"], setup["auto_detect"], setup["usb_recovery"] = false, false, false
		}
		return data, nil
	}
	if c == nil && r.actor != "web" {
		// Capability only. Do not start ADB or infer an endpoint from a cached IP.
		available := s.desktopUSBAvailable(v, nil)
		data["supported"], data["transport"] = available, "usb"
		if r.boardMaintainer() {
			data["quick_connect"] = available
		}
		if !available {
			data["reason"] = "请确认板卡在线并连接 USB ADB，或由主用户配置网络桌面"
		}
		return data, nil
	}
	if c == nil {
		data["reason"] = "此设备未配置可用的图形接入"
		return data, nil
	}
	data["supported"], data["reservation"] = true, "local-only"
	if c["reservation"] != nil {
		data["reservation"] = "console-check-required"
	}
	for _, k := range []string{"provider", "display", "display_kind"} {
		data[k] = display[k]
	}
	if r.actor != "web" && r.boardMaintainer() {
		data["quick_connect"] = s.desktopUSBAvailable(v, c) && stationdesktop.Eligible(c, stationdesktop.Hosts(v.b.info))
	}
	return data, nil
}

func (s *Station) configureDesktop(r request, v view) (object, error) {
	if !r.owner {
		return nil, problem(403, "只有主操作者可以配置桌面连接")
	}
	if r.data["transport"] == "auto" && (!desktopAutoOwner(r) || !v.live() || text(r.data, "connection_id") != v.connection() || text(r.data, "serial") != v.serial()) {
		return nil, problem(409, "保存自动识别需要确认当前在线板卡")
	}
	rev := text(r.data, "revision")
	if rev == "" {
		return nil, stationconfig.ErrRevision
	}
	p := &s.desktops
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.boards[v.serial()] != nil {
		return nil, problem(423, "请先断开该设备的现有桌面连接，再修改设置")
	}
	tx, e := stationconfig.Begin(s.settingsPath(), rev)
	if e != nil {
		return nil, e
	}
	defer tx.Close()
	doc := stationconfig.Clone(stationconfig.ObjectAt(tx.Documents, "desktop"))
	if doc == nil {
		doc = object{}
	}
	boards := stationconfig.ObjectAt(doc, "boards")
	if boards == nil {
		boards = object{}
		doc["boards"] = boards
	}
	active := maps.Clone(*p.active.Load())
	old := stationconfig.ObjectAt(boards, v.serial())
	previous := stationconfig.ObjectAt(active, v.serial())
	if old == nil {
		old = previous
	}
	if r.data["transport"] == "auto" && !desktopAutoAvailable(r, v, previous) {
		return nil, problem(409, "当前设备不支持自动识别")
	}
	c, e := p.discovery.Configure(v.serial(), v.connection(), stationdesktop.Hosts(v.b.info), old, r.data)
	if e != nil {
		status := 400
		if errors.Is(e, stationdesktop.ErrChanged) {
			status = 409
		}
		return nil, problem(status, e.Error())
	}
	if previous["reservation"] != nil {
		c["reservation"] = previous["reservation"]
	}
	boards[v.serial()] = c
	if stationdesktop.Validate(doc) != nil || len(stationconfig.Canonical(doc)) > 65536 {
		return nil, problem(400, "桌面连接设置无效或过长")
	}
	saved := stationconfig.Clone(tx.Saved)
	stationconfig.ObjectAt(saved, "documents")["desktop"] = doc
	if e = tx.Commit(saved, func() error {
		if !s.current(v) || s.ctx.Err() != nil {
			return problem(409, "设备身份已改变，请重新加载")
		}
		return r.ctx.Err()
	}); e != nil {
		return nil, e
	}
	active[v.serial()] = c
	p.active.Store(&active)
	_, revision, e := s.desktopConfig(v.serial())
	if e != nil {
		return nil, e
	}
	setup, e := s.desktopSetup(r, v, c, revision)
	return object{"state": "configured", "setup": setup}, e
}

func (s *Station) desktopUSBAvailable(v view, saved object) bool {
	return v.live() && saved["provider"] != "helper" && s.desktopADB() != ""
}

// A stage poll may wait for ADB or SSH while the user is still typing
// in first-run setup. Serialize only the polls, never frame/input/close.
func (d *desktopSession) loginStage(r request, v view, saved object) (int, object, error) {
	if !d.stageMu.TryLock() {
		return 409, nil, problem(409, "正在检查桌面登录状态")
	}
	defer d.stageMu.Unlock()
	d.mu.Lock()
	initial := !d.closed && d.ctx.Err() == nil && (d.stage == "initial" || d.stage == "finishing")
	link := d.serialLink
	d.mu.Unlock()
	if !initial {
		return 403, nil, problem(403, "仅首次设置的当前操作者可以查询登录状态")
	}

	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	detach := context.AfterFunc(d.ctx, cancel)
	defer detach()
	r.ctx = ctx
	var stage string
	var err error
	if link != nil {
		// Do not type on the UART. Keep address selection private to
		// the poll, without changing the running desktop's endpoint.
		probe := *link
		_, stage, err = probe.login(r, d.s, v, true)
	} else {
		_, stage, err = d.quickConfig(r, v, saved, true, false)
	}
	if d.ctx.Err() != nil || ctx.Err() != nil || !d.s.current(v) {
		return 409, nil, problem(409, "桌面连接已变化，本次登录状态已丢弃")
	}
	if err != nil {
		if link != nil {
			info, failure := link.failure(err)
			return 409, info, failure
		}
		return 409, nil, err
	}
	return 200, object{"login_stage": stage}, nil
}

func (d *desktopSession) quickConfig(r request, v view, saved object, stageOnly, system bool) (object, string, error) {
	hosts := stationdesktop.Hosts(v.b.info)
	initial := r.reservedDesktop() && r.data["initial_setup"] == true
	binding := saved
	if d.autoUSB || d.autoDetect || stageOnly || saved == nil && r.actor != "web" {
		// Use the verified USB attachment only. Never reuse a previous
		// image's address, credentials, certificate or explicit protocol.
		binding, hosts = nil, nil
	} else if !system && !initial && !stationdesktop.Eligible(saved, hosts) {
		return nil, "", nil
	}
	path := d.s.desktopADB()
	if !v.live() || path == "" {
		return nil, "usb-unavailable", nil
	}
	ctx, cancel := context.WithTimeout(r.ctx, 15*time.Second)
	defer cancel()
	automatic := d.autoDetect && !stageOnly && !system && !initial
	release, e := d.s.borrowTransport(ctx, v, "adb")
	if e != nil {
		return nil, "", e
	}
	defer release()
	adb, e := d.s.searchADB(ctx, v, stationadb.Search{GuardPort: automatic})
	if e != nil || adb.Serial != v.serial() || !stationadb.ValidBoot(adb.BootID) {
		d.log("desktop-adb", "无法建立已核实的 USB ADB 连接")
		if d.autoDetect && !stageOnly && !desktopADBUnavailable(e) {
			return nil, "", problem(409, "USB 板卡身份或接线无法确认，请核对后重新连接")
		}
		return nil, "usb-unavailable", nil
	}
	channel, e := d.s.config.ADB.Prepare(ctx, adb)
	if e != nil {
		if d.autoDetect && !stageOnly {
			return nil, "", problem(409, "USB 连接已变化，请重新打开桌面")
		}
		return nil, "usb-unavailable", nil
	}
	defer channel.Close()
	if !d.s.current(v) || !d.s.config.ADB.Ready() || !d.s.config.ADB.Verify(adb) {
		return nil, "", problem(409, "板卡接线已变化")
	}
	requiredStage := ""
	if system {
		requiredStage = "login"
	} else if initial {
		requiredStage = "initial"
	}
	var c object
	var stage string
	if automatic {
		c, stage, e = stationdesktop.LoginAutomatic(ctx, channel, adb, path)
	} else {
		c, stage, e = stationdesktop.Login(ctx, channel, adb, path, hosts, binding, stageOnly, requiredStage)
	}
	if !d.s.current(v) || !d.s.config.ADB.Ready() || !d.s.config.ADB.Verify(adb) {
		return nil, "", problem(409, "板卡接线已变化，结果已丢弃")
	}
	if e != nil {
		if automatic && ctx.Err() == nil && errors.Is(e, stationdesktop.ErrDesktopAccessLimited) {
			d.usbBoot = adb.BootID
			d.log("desktop-adb", "ADB 无权读取桌面入口，将通过串口核对同次启动")
			return nil, "usb-restricted", nil
		}
		d.log("desktop-adb", "读取桌面登录状态失败")
		if ctx.Err() != nil && !d.autoDetect {
			return nil, "usb-unavailable", nil
		}
		return nil, "", nil
	}
	d.log("desktop-adb", "USB ADB · "+adb.Port+" · 登录阶段 "+stage)
	if !stageOnly && c != nil && c["transport"] == "usb" && r.reservedDesktop() {
		d.usbBoot = adb.BootID
		if r.initialRun != "" && stage == "initial" {
			d.initialUser.device = adb
		}
	}
	return c, stage, nil
}

func (s *Station) openDesktop(r request, v view, saved object, quick bool) (object, error) {
	autoDetect := r.data["auto_detect"] == true
	if autoDetect && (!quick || !desktopAutoAvailable(r, v, saved) || r.path != "desktop/quick-open") {
		return nil, problem(403, "串口识别仅供工位主用户在网页快速连接时使用")
	}
	system, ok := r.data["system_login"].(bool)
	initial := r.reservedDesktop() && r.data["initial_setup"] == true
	if _, set := r.data["system_login"]; set && (!ok || !quick && !r.reservedDesktop()) {
		return nil, problem(400, "system_login 必须为布尔值且仅限快速连接")
	}
	autoUSB, valid := r.data["auto_usb"].(bool)
	reservedUSB := r.path == "desktop/reserved-open" && (initial || system)
	if _, set := r.data["auto_usb"]; set && (!valid || !quick || (system || r.reservedDesktop()) && !reservedUSB) {
		return nil, problem(400, "auto_usb 仅用于单次 USB 自动连接")
	}
	if autoUSB {
		// Only the authenticated case runner can assert maintenance scope on
		// a reserved open. Manual quick-connect remains owner-only.
		if reservedUSB {
			if !r.desktopMaintainer || !stationdesktop.AgentAllowed(saved) {
				return nil, problem(403, "指定 USB 桌面需要板卡维护权限和 AI 桌面授权")
			}
		} else if !r.owner {
			return nil, problem(403, "只有主操作者可以临时切换桌面入口")
		}
		if text(r.data, "connection_id") != v.connection() || !s.desktopUSBAvailable(v, saved) {
			return nil, problem(409, "请确认当前板卡和 USB ADB 连接")
		}
	}
	implicitUSB := saved == nil && r.actor != "web"
	if implicitUSB && !r.reservedDesktop() && text(r.data, "connection_id") == "" {
		return nil, problem(409, "自动连接需要确认当前板卡连接")
	}
	usb := stationdesktop.Automatic(saved) || autoUSB || implicitUSB
	quick = quick || usb || r.actor != "web" && saved["certificate_policy"] == "accept" && stationdesktop.Fields(saved)["port"] == 3389 && stationdesktop.Eligible(saved, stationdesktop.Hosts(v.b.info))
	if !quick && saved == nil {
		return nil, problem(404, "此设备未配置可用的图形接入")
	}
	if e := stationdesktop.CheckReservation(r.ctx, saved); e != nil {
		return nil, e
	}
	p := &s.desktops
	p.mu.Lock()
	if p.closing || s.ctx.Err() != nil {
		p.mu.Unlock()
		return nil, problem(503, "collector is stopping")
	}
	if old := p.boards[v.serial()]; old != nil {
		p.mu.Unlock()
		old.mu.Lock()
		defer old.mu.Unlock()
		if !r.reservedDesktop() && !reservedDesktop.MatchString(old.id) && !old.closed && old.worker != nil && old.controls(r) && (!system || old.stage == "login") && (!autoUSB || old.autoUSB) && (!autoDetect || old.autoDetect) {
			if old.connection != v.connection() {
				return nil, problem(409, "板卡接线已变化，请关闭原会话后重新打开桌面")
			}
			return object{"session": old.public(r)}, nil
		}
		return nil, problem(423, "该设备已有桌面会话，请协调原操作者关闭")
	}
	if len(p.boards) >= 32 {
		p.mu.Unlock()
		return nil, problem(429, "桌面会话数已达上限，请关闭不用的连接")
	}
	if p.boards == nil {
		p.boards = map[string]*desktopSession{}
	}
	ctx, cancel := context.WithCancel(s.ctx)
	d := &desktopSession{s: s, id: "desktop-" + randomID(), serial: v.serial(), connection: v.connection(), actor: r.actor, client: r.client, member: r.member, created: epoch(), ctx: ctx, cancel: cancel, config: saved}
	// Publish the ADB dependency before checking for a concurrent adbd
	// recovery. A quick probe may later select a network-only endpoint.
	d.usesADB.Store(quick)
	d.autoUSB = autoUSB
	d.autoDetect = autoDetect
	if r.reservedDesktop() {
		d.id = text(r.data, "sid")
		d.systemLogin = system
		if r.initialRun != "" {
			d.initialUser = &initialDesktop{run: r.initialRun}
		}
	}
	d.mu.Lock()
	if v.a != nil {
		v.a.leasedDesktop = desktopLeaseIdentity{}
	}
	p.boards[d.serial] = d
	p.mu.Unlock()
	ready := false
	var failedOpen object
	defer func() {
		d.mu.Unlock()
		if !ready {
			d.close()
			// Only attest to this reserved open after the worker has stopped
			// and its session has been removed from the pool.
			if failedOpen != nil && r.reservedDesktop() {
				failedOpen["closed_sid"] = d.id
			}
		}
	}()
	openCtx, stop := context.WithCancel(r.ctx)
	defer stop()
	detach := context.AfterFunc(d.ctx, stop)
	defer detach()
	r.ctx = openCtx
	check := func() error {
		if e := s.checkReserved(r, v); e != nil {
			return e
		}
		if e := s.grants.CheckActor(r.ctx, r.actor, r.generation); e != nil {
			return e
		}
		if !s.current(v) || d.ctx.Err() != nil {
			return problem(409, "板卡接线已变化，请重新打开桌面")
		}
		current, revision, e := s.desktopConfig(v.serial())
		if e != nil {
			return e
		}
		if stationconfig.Digest(current) != stationconfig.Digest(saved) || autoDetect && revision != text(r.data, "revision") {
			return problem(409, "桌面连接设置已改变，请重新连接")
		}
		return nil
	}
	if e := check(); e != nil {
		return nil, e
	}
	if s.missingMacDesktop() {
		failedOpen = object{"code": "desktop-component-missing"}
		return failedOpen, problem(409, "此工位尚未安装桌面组件")
	}
	savedEntry := saved != nil && saved["provider"] == "rdp" && !usb
	if quick {
		if !v.live() {
			return nil, problem(409, "自动连接需要在线板卡")
		}
		if e := s.remoteAccess(r.ctx, r, v, "desktop"); e != nil {
			return nil, e
		}
		c, stage, e := d.quickConfig(r, v, saved, false, system)
		if e != nil {
			return nil, e
		}
		if autoDetect && c == nil && (stage == "usb-unavailable" || stage == "usb-restricted") {
			if err := check(); err != nil {
				return nil, err
			}
			var issue object
			c, stage, issue, e = d.serialConfig(r, v)
			if e != nil {
				if issue != nil {
					d.log("desktop-serial", "桌面自动识别未完成 · "+text(issue, "code"))
				}
				return issue, e
			}
		}
		if c != nil && (autoUSB || autoDetect) {
			for _, k := range []string{"allow_agent", "reservation", "scale", "width", "height"} {
				if value, ok := saved[k]; ok {
					c[k] = value
				}
			}
		}
		if d.initialUser != nil {
			if c == nil || stage != "initial" || d.initialUser.device.BootID == "" {
				return nil, problem(409, "未找到可用的首次设置桌面")
			}
			// Constrain the disposable virtual monitor only. Do not edit
			// the board's display settings or the saved desktop profile.
			c["width"], c["height"], c["scale"] = 1280, 800, 1
		}
		d.stage = stage
		if initial && stage != "usb-unavailable" && (c == nil || stage != "initial") {
			return object{"login_stage": stage}, problem(409, "未找到经过 USB 核验的 GNOME 首次设置桌面")
		}
		if c == nil {
			d.log("desktop-connection", "自动连接未就绪 · "+stage)
			if stage == "lxqt-not-installed" {
				return object{"code": "desktop-not-installed", "login_stage": stage}, problem(409, "当前 Bianbu 系统未检测到图形桌面，请使用串口终端")
			}
			if autoDetect {
				return object{"code": "desktop-auto-unavailable", "login_stage": stage}, problem(409, "当前系统的桌面入口尚未就绪，可在连接设置中手动配置")
			}
			if stage == "usb-unavailable" && (usb || system || initial) {
				return object{"code": "desktop-usb-unavailable", "login_stage": stage}, problem(409, "USB ADB 未就绪，无法核对板卡的桌面入口")
			}
			if system || usb {
				issue := object{"login_stage": stage}
				if usb && !system && desktopAutoOwner(r) && (stage == "login" || stage == "initial" || stage == "finishing") {
					// A verified boot can still lack a usable GNOME entry.
					// Offer the owner an alternative, without opening it.
					issue["code"] = "desktop-usb-unavailable"
				}
				return issue, problem(409, "未找到经过 USB 核验的桌面入口")
			}
			if saved == nil || stage == "no-user" || stage == "initial" || stage == "finishing" || stage == "lxqt-unavailable" {
				if r.actor != "web" {
					return nil, problem(409, "请先在设备页确认桌面服务已就绪")
				}
				return object{"manual": true, "login_stage": stage}, nil
			}
		} else {
			d.config = c
			savedEntry = false
		}
	}
	if e := check(); e != nil {
		return nil, e
	}
	if reservedUSB && autoUSB && (d.transport() != "usb" || d.config["provider"] != "rdp" || d.usbBoot == "" ||
		system && d.stage != "login" || initial && d.stage != "initial") {
		return nil, problem(409, "无法核实所选的 USB 桌面，已停止连接")
	}
	workerPath := s.config.DesktopWorker
	if resolve := s.config.DesktopWorkerResolver; resolve != nil && d.config["provider"] != "helper" {
		workerPath = resolve()
		if workerPath == "" {
			return object{"code": "desktop-component-missing"}, problem(409, "此工位尚未安装桌面组件")
		}
		if e := check(); e != nil {
			return nil, e
		}
	}
	var worker *stationdesktop.Worker
	var details object
	var e error
	if link := d.serialLink; link != nil && d.config["provider"] == "vnc" {
		d.releaseTransport, e = s.borrowTransport(r.ctx, v, "ssh")
		if e != nil {
			return nil, e
		}
		channel, err := link.connect(r, s, v)
		if err != nil {
			return link.failure(err)
		}
		if err := check(); err != nil {
			channel.Close()
			return nil, err
		}
		worker, details, e = stationdesktop.OpenWayVNC(r.ctx, d.ctx, workerPath, d.config, link.device, channel)
	} else {
		if d.transport() == "usb" {
			d.releaseTransport, e = s.borrowTransport(r.ctx, v, "adb")
			if e != nil {
				return nil, e
			}
		}
		worker, details, e = stationdesktop.Open(r.ctx, workerPath, d.config)
	}
	if e != nil {
		if errors.Is(e, stationdesktop.ErrMissing) {
			return object{"code": "desktop-component-missing"}, problem(409, "此工位尚未安装桌面组件")
		}
		if details == nil {
			details = object{"stage": "connect", "code": "desktop-connection-failed", "provider": d.config["provider"]}
		}
		d.log("desktop-connection", text(d.config, "provider")+" · 连接失败 · "+text(details, "code"))
		// A failed saved network endpoint says nothing about the installed
		// image. Attach a read-only diagnosis, preserving the original error.
		diagnose := r.owner || r.desktopMaintainer && r.actor != "web" && stationdesktop.AgentAllowed(saved) && !r.reservedDesktop()
		if diagnose && !usb && d.stage == "" && text(r.data, "connection_id") != "" && s.desktopUSBAvailable(v, saved) &&
			slices.Contains([]string{"desktop-network-failed", "desktop-connection-failed", "desktop-connection-refused", "desktop-connection-timeout"}, text(details, "code")) &&
			s.remoteAccess(r.ctx, r, v, "desktop") == nil {
			probe := r
			ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
			defer cancel()
			probe.ctx = ctx
			_, stage, err := d.quickConfig(probe, v, saved, true, false)
			if err != nil {
				return nil, err
			}
			if err := check(); err != nil {
				return nil, err
			}
			d.stage = stage
		}
		failedOpen = object{"code": details["code"], "details": details, "login_stage": d.stage}
		if details["code"] == "desktop-authentication-failed" && r.owner && r.actor == "web" {
			failedOpen["saved_entry"] = savedEntry
		}
		if details["code"] == "desktop-connection-timeout" {
			return failedOpen, problem(502, "远程桌面连接超时")
		}
		return failedOpen, problem(502, "远程桌面连接失败")
	}
	d.worker = worker
	d.usesADB.Store(d.transport() == "usb")
	if e = check(); e != nil {
		return nil, e
	}
	identity, e := s.leasedDesktopIdentity(r, v, d.id)
	if e != nil {
		return nil, e
	}
	if identity.sid != "" {
		p.mu.Lock()
		v.a.leasedDesktop = identity
		p.mu.Unlock()
	}
	d.log("desktop-connection", text(d.config, "provider")+" · "+d.transport()+" · 连接已建立 · "+d.stage)
	if d.member != nil {
		d.log("desktop-connection", text(d.member, "name")+" · "+d.id)
	}
	ready = true
	go func() {
		select {
		case <-worker.Done():
			// Initial Setup normally ends the remote connection during
			// handover. Retain only the pinned USB observation until the
			// reserved close. Explicit close and shutdown still cancel.
			if d.initialUser != nil && d.initialUser.submitting.Load() {
				select {
				case <-d.ctx.Done():
				case <-time.After(75 * time.Second):
				}
			}
		case <-d.ctx.Done():
		}
		d.close()
	}()
	return object{"session": d.public(r)}, nil
}

func (d *desktopSession) check(r request, v view) error {
	if d.closed || d.ctx.Err() != nil || d.worker == nil {
		return problem(409, "desktop session closed")
	}
	if !d.s.current(v) || v.connection() != d.connection || v.serial() != d.serial {
		return problem(409, "设备连接已变化，请重新截图")
	}
	if e := d.s.grants.CheckActor(r.ctx, r.actor, r.generation); e != nil {
		return e
	}
	if e := d.s.checkReserved(r, v); e != nil {
		return e
	}
	if conflict, e := d.s.registry.DesktopConflict(r.ctx, d.serial); e != nil {
		return e
	} else if conflict {
		return problem(409, "请先处理板卡身份冲突")
	}
	return r.ctx.Err()
}
func (d *desktopSession) shot(ctx context.Context) (object, stationdesktop.Mode, error) {
	result, e := d.worker.Call(ctx, object{"action": "screenshot"})
	if e != nil {
		return nil, stationdesktop.Mode{}, e
	}
	mode, e := stationdesktop.CheckPNG(result, false)
	return result, mode, e
}
func (d *desktopSession) capture(r request, v view) (object, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.initialUser != nil {
		return nil, problem(409, "首次建号期间不提供远程画面")
	}
	if e := d.check(r, v); e != nil {
		return nil, e
	}
	if e := stationdesktop.CheckReservation(r.ctx, d.config); e != nil {
		return nil, e
	}
	result, mode, e := d.shot(r.ctx)
	if e != nil {
		return nil, e
	}
	if e = d.check(r, v); e != nil {
		return nil, e
	}
	d.frame = desktopFrame{randomID(), mode, time.Now()}
	if d.config["reservation"] == nil {
		d.preview, d.previewAt = text(result, "png_base64"), d.frame.at
	}
	session := d.public(r)
	frame := object{"id": d.frame.id, "display": session["display"], "display_kind": session["display_kind"], "width": mode.Width, "height": mode.Height, "scale": session["scale"], "captured_at": epoch(), "source_updated_at": result["source_updated_at"], "mime_type": "image/png"}
	return object{"session": session, "frame": frame, "png_base64": result["png_base64"]}, nil
}
func (s *Station) previewDesktop(r request, v view) (object, error) {
	d := s.desktops.get(v.serial())
	if d == nil || d.connection != v.connection() {
		return object{"state": "waiting"}, nil
	}
	if !d.mu.TryLock() {
		return object{"state": "busy"}, nil
	}
	defer d.mu.Unlock()
	if d.closed || d.worker == nil || d.initialUser != nil {
		return object{"state": "waiting"}, nil
	}
	if e := d.check(r, v); e != nil {
		return nil, e
	}
	pixels := d.preview
	if pixels == "" || time.Since(d.previewAt) >= time.Second {
		if e := stationdesktop.CheckReservation(r.ctx, d.config); e != nil {
			return nil, e
		}
		result, _, e := d.shot(r.ctx)
		if e != nil {
			return nil, e
		}
		if e = d.check(r, v); e != nil {
			return nil, e
		}
		pixels = text(result, "png_base64")
		if d.config["reservation"] == nil {
			d.preview, d.previewAt = pixels, time.Now()
		}
	}
	return object{"state": "watching", "png_base64": pixels, "provider": d.config["provider"], "transport": d.transport()}, nil
}
