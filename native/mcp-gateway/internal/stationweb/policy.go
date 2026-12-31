//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"decklab/mcp-gateway/internal/stationaccess"
)

type problem struct {
	status        int
	message, code string
}

func denied(message string) *problem { return &problem{403, message, ""} }

var (
	forbidden = denied("当前访问凭证无权执行此操作")
	missing   = &problem{404, "not found", ""}
	noKey     = denied("此令牌需要指定设备 key")
	clientID  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
	channel   = regexp.MustCompile(`^(?:adb|ssh)[0-9a-f]+$`)
)

func one(value string, list ...string) bool { return slices.Contains(list, value) }
func mediaJSON(r *http.Request) bool {
	media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(media), "application/json")
}

// One grant decision is used by both the public API and MCP. The actor,
// generation and board selection always come from the resolved principal.
type invocation struct {
	principal
	name            string
	post            bool
	q               url.Values
	payload         object
	headers         http.Header
	task, flashList bool
	window          string
}

func (s *Server) webOwnerAccess(r *http.Request, p principal) bool {
	_, demo := s.cfg.Backend.transport.(demoTransport)
	return p.owner && p.ticket == nil && !demo && r.Header.Get("Authorization") == "" &&
		(s.admin() != "" || privateStationRequest(r, s.cfg.Agent.Base))
}

func (s *Server) plan(r *http.Request, p principal, m object) (*invocation, *problem) {
	n := strings.TrimPrefix(r.URL.Path, "/api/")
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return nil, &problem{400, "bad query", ""}
	}
	c := &invocation{principal: p, name: n, post: r.Method == "POST", q: q, payload: m, headers: http.Header{}}
	if one(n, "devices", "usb-topology") && !s.webOwnerAccess(r, p) {
		c.headers.Set("X-DeckLab-Channel-Agent", "1")
	}
	if n == "image-workspace" && (m["action"] == "usage" || m["action"] == "clear-cache") && !s.webOwnerAccess(r, p) {
		return nil, forbidden
	}
	if p.ticket != nil {
		if !p.ticket.accepts(r, n, m) {
			return nil, forbidden
		}
		if p.owner && c.post {
			m["actor"] = "web"
		}
	}
	if one(n, "case-plan-journal", "backend-settings", "settings-health", "settings-activate", "local-update-lease", "agent-revoke", "agent-grants", "agent-share", "collaborators", "access-password", "share-link", "support-serial") || strings.HasPrefix(n, "desktop/reserved-") {
		return nil, missing
	}
	if g := p.grant; g != nil && g.Scope == stationaccess.CaseScope {
		if r.Context().Value(verifiedOrigin{}) != s || !caseEndpoint(g, r.Method, r.URL.Path) || c.post != (m != nil) || c.post && !mediaJSON(r) {
			return nil, forbidden
		}
		if d := g.DebugBinding(); d != nil {
			if !d.Valid() {
				return nil, forbidden
			}
			switch n {
			case "team-test-cases", "task-start":
				if !d.Allows(n, q, m) {
					if n == "task-start" && m["serial"] == d.Serial && m["kind"] == "board-test" && m["source"] == "titanx" &&
						m["script_sha256"] != nil && (d.PCScriptSHA256 == "" || m["script_sha256"] != d.PCScriptSHA256) {
						return nil, denied("请先用 get_team_test_case 核对 target。板端用例（board）不要传 script_sha256。上位机用例（pc）需要主用户授权同一编号、同一版本的脚本。")
					}
					return nil, forbidden
				}
				if n == "task-start" {
					if issue := s.bindAction(r, c, false); issue != nil {
						return nil, issue
					}
				} else if c.post {
					m["actor"] = g.Actor
				}
				c.headers.Set("X-DeckLab-Case-Debug", headerJSON(object{"serial": d.Serial, "case_code": d.CaseCode, "pc_script_sha256": d.PCScriptSHA256}))
			case "task":
				q.Del("lookup_actor")
				q.Set("serial", d.Serial)
			case "devices", "capabilities":
			default:
				return nil, forbidden
			}
			c.deriveHeaders(r)
			return c, nil
		}
		if !stationaccess.CaseRequest(q, m) {
			return nil, forbidden
		}
		if c.post {
			m["actor"] = g.Actor
		}
		c.deriveHeaders(r)
		c.headers.Set("X-DeckLab-Case-Author", "1")
		return c, nil
	}
	if !p.allows(r.Method, r.URL.Path, m) {
		return nil, &problem{403, "此操作超出当前角色权限", "collaboration-permission-required"}
	}
	g := p.grant
	// Only the local Edge can report PC support or redeem a script. The
	// collector additionally matches the actual provisioned worker.
	if one(n, "team-pc-script", "team-pc-worker") && (!c.post || g == nil || g.Scope != "all" || g.Role != "maintainer" ||
		g.Issuer != "" || g.Fleet != nil || !direct(r) || !mediaJSON(r)) {
		return nil, forbidden
	}
	device := p.boardMaintainer()
	desktop := strings.HasPrefix(n, "desktop/")
	private := p.owner && (s.admin() != "" || direct(r))
	if one(n, "plugins/board-control", "plugins/serial-preview") {
		if !p.owner {
			return nil, &problem{403, "请先登录工位管理账号", "owner-sign-in-required"}
		}
		if s.admin() == "" && !privateStationRequest(r, s.cfg.Agent.Base) {
			return nil, &problem{403, "远程安装插件前，请先设置并应用主访问密码。", "owner-password-required"}
		}
	}
	named := p.member != nil
	metadata := one(n, "label", "log-alias")
	library := one(n, "team-test-cases", "board-test-cases")
	if p.maintainer() && (library || n == "case-plans" || n == "task-start" && m["kind"] == "board-test") &&
		(q.Has("serial") && !slices.Equal(q["serial"], []string{g.Serial}) || has(m, "serial") && m["serial"] != g.Serial) {
		return nil, forbidden
	}
	if library && (c.post || q.Get("view") == "authoring") {
		if !p.managesCases() || r.Header.Get("Sec-Fetch-Site") == "cross-site" || c.post && (!mediaJSON(r) || m == nil) {
			return nil, forbidden
		}
		if p.maintainer() && n == "team-test-cases" && m["action"] == "submit_script" && m["board_sn"] != g.Serial {
			return nil, denied("单板维护者只能在授权的个人板上送验脚本")
		}
	}
	config := one(n, "plugins/board-control", "plugins/serial-preview", "device-preferences", "control-slots", "port-aliases") || c.post && one(n, "identify-batch", "usb-download-resolve")
	if !p.owner && (config || one(n, "usb-topology", "usb-throughput", "flash-calibrate", "desktop/configure") || metadata && !device || library && !p.managesCases() && !device && !(n == "board-test-cases" && p.portMaintainer())) {
		return nil, forbidden
	}
	if c.post && (metadata || config) && !mediaJSON(r) {
		return nil, &problem{400, "需要 application/json 请求", ""}
	}
	if c.post && one(n, "switch-mode", "probe-settings") && (!p.owner && !p.allMaintainer() || !mediaJSON(r)) {
		return nil, forbidden
	}
	if n == "probe-settings" && !p.owner && (!device || c.post && (m["mode"] != "linux" && m["mode"] != "manual" || str(m, "command") != "")) {
		return nil, forbidden
	}
	if p.actor != "" && c.post && one(n, "rescue", "ssh-enable", "flash-calibrate") {
		return nil, forbidden
	}
	if n == "port-history" && !p.owner {
		if g == nil || g.Scope == "all" || len(q["serial"]) != 1 || q.Get("serial") == "" || g.Scope == "device" && q.Get("serial") != g.Serial {
			return nil, forbidden
		}
		for k := range q {
			if !one(k, "serial", "limit") {
				return nil, forbidden
			}
		}
	}
	if one(n, "desktop/quick-open", "desktop/login-stage") && !p.owner && !device && !named || n == "desktop/preview" && !private && !device && !named {
		return nil, forbidden
	}
	if n == "desktop/clipboard" && (!(device || p.actor == "" && (private || named)) || r.Header.Get("Sec-Fetch-Site") == "cross-site" || c.post && !mediaJSON(r)) {
		return nil, forbidden
	}
	c.flashList = p.maintainer() && n == "flash-discover"
	if !c.post && n == "task" && p.actor != "" && q.Get("request_id") != "" {
		// CLI and MCP clients may only know their generic actor name.
		// Resolve their own requests using the authenticated actor header.
		q.Del("lookup_actor")
	}
	if g != nil && g.Scope != "all" {
		if one(n, "health", "diagnostics") || g.Scope == "connection" && (desktop || one(n, "image-download", "image-catalog", "image-library", "boot-compare")) {
			return nil, forbidden
		}
		if n == "flash-discover" && !c.flashList {
			return nil, &problem{403, "当前 MCP 授权无法列出未核实的 USB 设备。请让同事核对板号后复制 USB 目标信息。", "usb-discovery-scope-required"}
		}
		if !c.post {
			if issue := c.bindQuery(); issue != nil {
				return nil, issue
			}
		}
	}
	// PTY controllers and named leases can share a web principal. Retain
	// the opening client's identity on reads as well as on writes.
	readController := one(n, "session", "session-events") || n == "input-owner" && q.Get("scope") == "channel"
	if (c.post || readController && !q.Has("client_id")) && (p.actor == "" || p.fleet || n == "channels") {
		if vs := r.Header.Values("X-DeckLab-Client-Id"); len(vs) > 0 {
			if len(vs) != 1 || !clientID.MatchString(vs[0]) {
				return nil, &problem{400, "invalid X-DeckLab-Client-Id", ""}
			}
			c.headers.Set("X-DeckLab-Client-Id", vs[0])
		}
	}
	if c.post {
		if p.member != nil && (r.Header.Get("Sec-Fetch-Site") == "cross-site" || !mediaJSON(r)) {
			return nil, forbidden
		}
		if issue := s.bindAction(r, c, private); issue != nil {
			return nil, issue
		}
	}
	c.deriveHeaders(r)
	return c, nil
}

func (c *invocation) bindQuery() *problem {
	n, g, q := c.name, c.grant, c.q
	if q.Has("archive_key") {
		return forbidden
	}
	// Shared definitions have no physical target. Board-specific
	// reads below still require the exact attachment, including personal logs.
	if c.managesCases() && !q.Has("key") && (n == "team-test-cases" && one(q.Get("view"), "authoring", "cases", "detail") ||
		n == "board-test-cases" && q.Get("view") == "") {
		if q.Has("serial") || q.Has("connection_id") {
			return forbidden
		}
		return nil
	}
	if c.flashList || one(n, "devices", "capabilities", "port-history") {
		return nil
	}
	if n == "boot-compare" {
		if !slices.Equal(q["left_serial"], []string{g.Serial}) || !slices.Equal(q["right_serial"], []string{g.Serial}) {
			return forbidden
		}
		return nil
	}
	if q.Get("key") == "" && !one(n, "task", "tasks", "flash-events", "artifact", "artifact-download", "image-catalog", "image-library") && !(g.Scope == "device" && q.Get("target_id") != "") {
		return noKey
	}
	binding := n == "hardware" && (slices.Contains(q["adb_binding"], "1") || slices.Contains(q["adb_discovery"], "start"))
	if binding && (g.Scope != "device" || !slices.Equal(q["serial"], []string{g.Serial})) {
		return forbidden
	}
	pinned := one(n, "session", "session-events", "sessions", "desktop/preview", "hardware") || n == "input-owner" && slices.Contains(q["scope"], "serial") || n == "activity" && slices.Contains(q["capture"], "1")
	if !binding && !one(n, "team-test-cases", "board-test-cases", "probe-settings") && !(pinned && g.Scope == "device") {
		q.Del("connection_id")
	}
	q.Del("serial")
	if g.Scope == "device" {
		q.Set("serial", g.Serial)
	} else {
		q.Set("connection_id", g.Connection)
	}
	return nil
}

// Only board operators may select a configured custom action. A shared
// link, port-only grant or center allocation carries no such permission.
// The collector checks the live binding and allow_agent independently.
func (p principal) driverAccess() bool {
	if p.fleet || p.share != "" || p.ticket != nil {
		return false
	}
	if p.owner {
		return true
	}
	if p.member != nil {
		return p.member.Revoked == nil && one(p.member.Role, "operator", "maintainer")
	}
	g := p.grant
	if g == nil || g.Fleet != nil || !one(g.Scope, "all", "device") || g.Scope == "device" && g.Serial == "" {
		return false
	}
	// Legacy station-issued board grants and the built-in assistant have
	// no collaborator role. A delegated grant must carry its actual role.
	return one(g.Role, "operator", "maintainer") || g.Role == "" && g.Issuer == ""
}

func (s *Server) bindAction(r *http.Request, c *invocation, private bool) *problem {
	m, n, g := c.payload, c.name, c.grant
	kind, action, sid := str(m, "kind"), str(m, "action"), str(m, "sid")
	device := c.boardMaintainer()
	if n == "channels" {
		return s.bindChannelAction(r, c)
	}
	if n == "task-start" && kind == "hardware-driver" {
		if !c.driverAccess() || g != nil && g.Scope == "device" && m["serial"] != g.Serial {
			return forbidden
		}
		if !mediaJSON(r) || str(m, "serial") == "" || str(m, "connection_id") == "" || str(m, "request_id") == "" {
			return &problem{400, "自定义动作需要指定板号、当前连接和请求编号", ""}
		}
	}
	preset := n == "flash-target" && one(action, "sequence-save", "sequence-list", "sequence-delete")
	if n == "desktop/input" && action == "secret" && !private {
		return forbidden
	}
	if !c.owner {
		if n == "desktop/discover" && (has(m, "host") || has(m, "port") || has(m, "provider")) {
			return forbidden
		}
		if n == "flash-target" {
			memberRead := c.member != nil && c.member.Role == "maintainer" && !has(m, "serial") && !has(m, "expected_serial")
			// Only an all-device grant can ask the collector to resolve an
			// unbound USB attachment. Never discard a caller's board constraint.
			unbound := !has(m, "serial") && !has(m, "execution_lease") && str(m, "target_id") != "" && str(m, "target_generation") != ""
			boardRead := c.maintainer() || c.allMaintainer() && !has(m, "expected_serial") && (str(m, "serial") != "" || unbound)
			if action == "eeprom-save" || action == "eeprom-read" && !memberRead && !boardRead || (preset || action == "sequence-run") && !c.recovery() {
				return forbidden
			}
		}
		if one(n, "task-recovery", "flash-recovery") && !c.recovery() || n == "input-release" && one(str(m, "scope"), "board", "channel") && m["execution_lease"] == nil && !c.recovery() {
			return forbidden
		}
		if n == "task-start" {
			if kind == "identify" && (!device || g.Fleet != nil || str(m, "connection_id") == "" || has(m, "association") || has(m, "init_boot_marker") || has(m, "login_os") && !c.allMaintainer()) {
				return forbidden
			}
			if has(m, "serial_case") && (kind != "serial-command" || !(c.portMaintainer() || c.member != nil && c.managesCases()) || m["serial"] != "" || str(m, "connection_id") == "" || has(m, "command") || has(m, "execution_lease")) {
				return forbidden
			}
			if kind == "board-test" && (has(m, "retry") || !(c.managesCases() || g != nil && g.Scope != "connection" && m["source"] == "titanx" || device && m["source"] == nil)) {
				return forbidden
			}
			if kind == "adb-connect" && has(m, "recover_from") || one(kind, "adb-command", "ssh-command", "serial-command", "adb-connect") && g == nil && c.member == nil && !(kind == "adb-connect" && c.share != "") {
				return forbidden
			}
		}
	}
	if c.share != "" && n == "adb-connect" {
		return forbidden
	}
	handoff := one(n, "session-takeover", "session-release")
	terminal := handoff || one(n, "send", "session-send", "session-resize", "session-close")
	if terminal && g != nil && handoff {
		revision, _ := m["control_revision"].(json.Number)
		v, e := revision.Int64()
		if !device || e != nil || v < 0 || v >= 1<<53 || str(m, "connection_id") == "" || !channel.MatchString(sid) {
			return forbidden
		}
	}
	adb := terminal && strings.HasPrefix(sid, "adb")
	if c.share != "" && (n == "task-start" && kind == "adb-connect" || adb && n != "session-takeover") {
		tab := c.headers.Get("X-DeckLab-Client-Id")
		if tab == "" {
			tab = str(m, "client_id")
		}
		if !clientID.MatchString(tab) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			return forbidden
		}
		c.headers.Set("X-DeckLab-ADB-Share-Creator", sign(s.admin(), c.share+"\x00"+tab)[:16])
	} else if c.member == nil && !c.owner && (n == "session-release" && g == nil || adb && (g == nil || g.Scope == "connection")) {
		return forbidden
	}
	if c.member != nil {
		m["actor"] = "web"
	}
	if c.actor == "" {
		return nil
	}
	if one(n, "identify", "task-start") && has(m, "association") || n == "flash-selection" && action == "skip-verification" && !device {
		return forbidden
	}
	m["actor"] = c.actor
	if g == nil || c.managesCases() && one(n, "board-test-cases", "team-test-cases") {
		return nil
	}
	if n == "task-start" && (kind == "ssh-enable" || kind == "file-copy" && g.Scope != "all") || one(n, "task-start", "identify") && m["init_boot_marker"] != nil && m["init_boot_marker"] != false && m["init_boot_marker"] != "" {
		return forbidden
	}
	noTarget := one(n, "task-cancel", "artifact-append", "artifact-seal", "artifact-delete")
	switch g.Scope {
	case "device":
		workspace := device && one(n, "image-workspace", "image-prepare")
		if !preset && !workspace && str(m, "key") == "" && str(m, "target_id") == "" && !noTarget && n != "task-recovery" {
			return noKey
		}
		if !preset || action == "sequence-save" && has(m, "example_id") {
			m["serial"] = g.Serial
		}
	case "connection":
		if one(n, "adb-connect", "ssh-connect") || n == "task-start" && one(kind, "adb-connect", "ssh-connect") {
			return &problem{403, "建立 SSH 或 ADB 会话需要板卡授权。请在设备页生成板卡授权。", "board-grant-required"}
		}
		serialCase := n == "task-start" && kind == "serial-command" && has(m, "serial_case") && c.portMaintainer() && m["connection_id"] == g.Connection
		if str(m, "target_id") != "" || one(n, "flash-plan", "flash-selection", "flash-stream") || n == "task-start" && (m["resolve_flash_target"] == true || kind == "serial-command" && !serialCase || one(kind, "ssh-command", "adb-command", "flash", "nor-backup", "ram-boot") ||
			one(kind, "file-upload", "file-download") && has(m, "channel") && m["channel"] != "serial") {
			return forbidden
		}
		if !noTarget && str(m, "key") == "" {
			return noKey
		}
		if !serialCase {
			delete(m, "serial")
		}
		m["connection_id"] = g.Connection
	}
	if g.Fleet != nil && g.Fleet.Allocation != "" {
		if n == "input-renew" || one(n, "input-claim", "input-release") && one(str(m, "scope"), "board", "channel") {
			return &problem{409, "中心已为本次分配占用板卡。请在中心续租或释放。", "maintenance-lease-managed-by-center"}
		}
		missingLease := &problem{503, "工位无法确认当前中心租约", "maintenance-lease-unavailable"}
		if s.cfg.Lease == nil {
			return missingLease
		}
		lease, e := s.cfg.Lease(r.Context(), *g)
		if issue := fleetLeaseProblem(e); issue != nil {
			return issue
		}
		if e != nil || str(lease, "lease_id") == "" || str(lease, "token") == "" || str(lease, "binding") == "" || lease["generation"] == nil {
			return missingLease
		}
		if key := str(m, "key"); key != "" {
			if key != str(lease, "key") || str(m, "connection_id") != "" && str(m, "connection_id") != str(lease, "binding") {
				return &problem{409, "板卡连接与中心分配不一致", "maintenance-binding-changed"}
			}
			m["connection_id"] = lease["binding"]
		}
		m["execution_lease"] = object{"id": lease["lease_id"], "generation": lease["generation"], "token": lease["token"], "delegate": c.actor}
		c.headers.Set("X-DeckLab-Fleet-Delegate", "1")
	}
	return nil
}

// Older collectors parse HTTP headers as Latin-1. Escape non-ASCII strings
// in attribution headers while keeping UTF-8 unchanged in JSON bodies.
func headerJSON(m object) string {
	raw, _ := json.Marshal(m)
	var out strings.Builder
	for _, ch := range string(raw) {
		if ch < 128 {
			out.WriteRune(ch)
			continue
		}
		for _, v := range utf16.Encode([]rune{ch}) {
			h := strconv.FormatUint(uint64(v), 16)
			out.WriteString(`\u` + strings.Repeat("0", 4-len(h)) + h)
		}
	}
	return out.String()
}
func (c *invocation) deriveHeaders(r *http.Request) {
	h, g, n := c.headers, c.grant, c.name
	if n == "logs" {
		c.window = c.q.Get("task_window")
	}
	c.task = c.window != "" || one(n, "tasks", "task", "task-cancel", "task-recovery", "flash-recovery", "flash-events")
	flash := one(n, "image-prepare", "image-workspace", "flash-target", "flash-capabilities", "flash-discover", "image-library", "image-download", "artifact-create", "flash-plan", "flash-selection", "flash-stream", "flash-recovery", "flash-calibrate") || n == "task-start" && str(c.payload, "target_id") != ""
	// The collector also requires the authenticated all-device scope for
	// unbound identity reads. Flash-All by itself includes Web collaborators.
	if flash && (g != nil && g.Scope == "all" && g.Role == "maintainer" || c.member != nil && c.member.Role == "maintainer") {
		h.Set("X-DeckLab-Flash-All", "1")
	}
	// The collector can identify a blocking pending-UART task only for
	// the authenticated owner. Never trust a client-supplied owner flag.
	serialInput := one(n, "session-send", "send", "probe") && one(str(c.payload, "sid"), "", "serial")
	if c.task || flash || serialInput || strings.HasPrefix(n, "desktop/") || one(n, "plugins/board-control", "plugins/serial-preview", "case-plans", "board-test-cases", "team-test-cases", "devices", "task-start", "ssh-connect", "rescue", "identify", "port-history", "identify-batch", "usb-download-resolve", "port-aliases", "switch-mode", "control-slots", "hardware", "channels", "usb-topology", "usb-throughput") {
		bit := "0"
		if c.owner {
			bit = "1"
		}
		h.Set("X-DeckLab-Owner", bit)
	}
	if c.actor != "" {
		h.Set("X-DeckLab-Actor", c.actor)
	} else if c.task || strings.HasPrefix(n, "desktop/") || one(n, "devices", "artifact", "artifact-download", "hardware", "channels", "board-test-cases", "team-test-cases", "flash-capabilities", "image-catalog", "image-library", "port-history", "identify-batch", "usb-download-resolve") {
		h.Set("X-DeckLab-Actor", "web")
	}
	if g != nil {
		h.Set("X-DeckLab-Grant-Generation", strconv.FormatInt(g.Generation, 10))
		if g.Scope == "connection" {
			h.Set("X-DeckLab-Connection", g.Connection)
		} else if g.Role == "maintainer" {
			h.Set("X-DeckLab-Flash-Maintainer", "1")
			if n == "desktop/open" {
				h.Set("X-DeckLab-Desktop-Maintainer", "1")
			}
		}
		if c.maintainer() {
			h.Set("X-DeckLab-Device-Maintainer", "1")
		}
		if c.portMaintainer() {
			h.Set("X-DeckLab-Maintainer-Scope", g.Scope)
		}
		if c.fleet && n != "task-start" && c.post && !one(n, "board-test-cases", "team-test-cases") {
			h.Set("X-DeckLab-Collaborator", headerJSON(object{"id": g.ID, "name": g.Name}))
		}
	}
	caseRequest := one(n, "case-plans", "team-test-cases", "board-test-cases") ||
		n == "task-start" && (str(c.payload, "kind") == "board-test" || has(c.payload, "serial_case"))
	if caseRequest && c.managesCases() && (c.member != nil || c.maintainer()) {
		serial := ""
		if g != nil {
			serial = g.Serial
		}
		h.Set("X-DeckLab-Case-Maintainer", headerJSON(object{"serial": serial}))
	}
	if m := c.member; m != nil {
		permitted := flash && m.Role == "maintainer"
		if c.post || permitted || caseRequest || strings.HasPrefix(n, "desktop/") {
			h.Set("X-DeckLab-Collaborator", headerJSON(object{"id": m.ID, "name": m.Name}))
		}
		if permitted {
			h.Set("X-DeckLab-Flash-Maintainer", "1")
		}
	}
	if c.recovery() && (!c.post && n == "task" || c.post && one(n, "task-recovery", "input-release", "flash-recovery", "image-prepare", "channels")) {
		actor, serial := c.actor, ""
		if g != nil {
			serial = g.Serial
		} else {
			actor = "collaborator/" + c.member.ID
		}
		h.Set("X-DeckLab-Recovery-Maintainer", headerJSON(object{"actor": actor, "serial": serial}))
	}
	if n == "artifact-download" && r.Header.Get("Range") != "" {
		h.Set("Range", r.Header.Get("Range"))
	}
	if n == "session-events" && r.Header.Get("Last-Event-ID") != "" {
		h.Set("Last-Event-ID", r.Header.Get("Last-Event-ID"))
	}
}
