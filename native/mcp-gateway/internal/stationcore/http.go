//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationlease"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/strictjson"
)

// Only the authenticated Web service and local administration tools have
// access to this private listener. It never accepts actor headers from the
// public network.
type request struct {
	temporary                                     *stationlease.Proof
	member                                        object
	share                                         string
	principal                                     *principal
	path, actor, client, connection               string
	maintainerScope                               string
	initialRun                                    string
	caseMember                                    bool
	supportHolds                                  bool
	channelAgent                                  bool
	caseSerial                                    string
	generation                                    int64
	owner, scoped, maintainLabel, flashMaintainer bool
	allFlash, desktopMaintainer, caseAuthor       bool
	caseDebug                                     *stationaccess.CaseDebug
	q                                             url.Values
	data                                          object
	ctx                                           context.Context
}

func (r request) boardMaintainer() bool {
	return r.maintainLabel || r.maintainerScope == "all"
}
func (r request) portMaintainer() bool {
	return r.maintainerScope == "all" || r.maintainerScope == "connection"
}

func text(m object, k string) string { v, _ := m[k].(string); return v }
func problem(status int, message string) error {
	return &stationtask.QueueFailure{Status: status, Detail: message}
}
func respond(w http.ResponseWriter, status int, value object, err error) {
	if err != nil {
		var failure *stationtask.QueueFailure
		switch {
		case errors.As(err, &failure):
			status = failure.Status
			if value == nil {
				value = object{}
			}
			value["error"], value["ok"] = failure.Detail, false
			var disk *stationtask.StorageUnavailable
			if errors.As(err, &disk) {
				value["code"], value["available"] = disk.Code, disk.Available
			}
		case errors.Is(err, stationaccess.ErrDenied):
			status, value = 403, object{"ok": false, "error": "agent authorization revoked", "code": "forbidden"}
		default:
			status, value = 503, object{"ok": false, "error": "station registry unavailable", "code": "registry-unavailable"}
		}
	}
	if value == nil {
		value = object{}
	}
	if _, ok := value["ok"]; !ok {
		value["ok"] = status < 400
	}
	data, e := marshalHTTPResponse(value)
	if e != nil {
		status, data = 500, []byte(`{"ok":false,"error":"invalid response"}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
func number(v string, def, min, max int64) (int64, error) {
	if v == "" {
		return def, nil
	}
	n, e := strconv.ParseInt(v, 10, 64)
	if e != nil || n < min || n > max {
		return 0, problem(400, "invalid integer")
	}
	return n, nil
}
func intField(m object, key string, def, min, max int64) (int64, error) {
	v, ok := m[key]
	if !ok {
		return def, nil
	}
	n, ok := v.(json.Number)
	if !ok {
		return 0, problem(400, "invalid "+key)
	}
	return number(string(n), def, min, max)
}
func parseRequest(r *http.Request) (request, error) {
	path := r.URL.Path
	bad := problem(400, "invalid collector request")
	// The local Web service supplies exactly one identity. Reject ambiguous
	// headers rather than falling back to a default principal.
	for _, key := range []string{"Actor", "Connection", "Grant-Generation", "Desktop-Origin", "Owner", "Case-Author", "Case-Debug", "Case-Maintainer", "Maintainer-Scope", "Device-Maintainer", "Recovery-Maintainer", "Channel-Agent"} {
		if len(r.Header.Values("X-DeckLab-"+key)) > 1 || len(r.Header.Values("X-Seriald-"+key)) != 0 {
			return request{}, bad
		}
	}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil || len(r.URL.RawQuery) > 65536 {
		return request{}, bad
	}
	for _, v := range q {
		if len(v) != 1 {
			return request{}, bad
		}
	}
	req := request{path: strings.TrimPrefix(path, "/api/"), ctx: r.Context(), q: q, actor: r.Header.Get("X-DeckLab-Actor"), connection: r.Header.Get("X-DeckLab-Connection")}
	if mark := r.Header.Values("X-DeckLab-Channel-Agent"); len(mark) != 0 {
		if mark[0] != "1" {
			return req, bad
		}
		req.channelAgent = true
	}
	if !strings.HasPrefix(path, "/api/") {
		return req, problem(404, "not found")
	}
	if generation := r.Header.Get("X-DeckLab-Grant-Generation"); generation != "" {
		req.generation, e = strconv.ParseInt(generation, 10, 64)
		if e != nil || req.generation < 0 {
			return req, bad
		}
	}
	if r.Method == http.MethodPost {
		body, e := io.ReadAll(io.LimitReader(r.Body, 2<<20+1))
		if e != nil || len(body) > 2<<20 {
			return req, bad
		}
		if req.path == "settings-activate" || req.path == "channels" {
			if _, err := strictjson.Decode(body); err != nil {
				return req, bad
			}
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.UseNumber()
		if decoder.Decode(&req.data) != nil || req.data == nil || decoder.Decode(new(any)) != io.EOF {
			return req, bad
		}
		if actor := text(req.data, "actor"); actor != "" {
			if req.actor != "" && req.actor != actor {
				return req, problem(403, "actor mismatch")
			}
			req.actor = actor
		}
		req.client = text(req.data, "client_id")
	} else if r.Method == http.MethodGet {
		req.client = q.Get("client_id")
	} else {
		return req, problem(405, "method not allowed")
	}
	if req.actor == "" {
		req.actor = "web"
	}
	if tabs := r.Header.Values("X-DeckLab-Client-Id"); len(tabs) != 0 {
		if len(tabs) != 1 || tabs[0] == "" || !clientPattern.MatchString(tabs[0]) {
			return req, bad
		}
		req.client = tabs[0]
	}
	if !clientPattern.MatchString(req.client) {
		return req, bad
	}
	if e = req.attribution(r.Header.Get("X-DeckLab-Collaborator"), r.Header.Get("X-DeckLab-ADB-Share-Creator")); e != nil {
		return req, e
	}
	if len(req.actor) > 80 || len(req.client) > 80 {
		return req, bad
	}
	if req.actor != "web" && req.path != "channels" {
		req.client = ""
	}
	req.flashMaintainer = r.Header.Get("X-DeckLab-Flash-Maintainer") == "1"
	req.desktopMaintainer = r.Header.Get("X-DeckLab-Desktop-Maintainer") == "1"
	if req.reservedDesktop() {
		req.initialRun = r.Header.Get("X-DeckLab-Initial-User")
	}
	req.maintainLabel = r.Header.Get("X-DeckLab-Device-Maintainer") == "1"
	req.allFlash = req.flashMaintainer && !req.maintainLabel && req.connection == "" && r.Header.Get("X-DeckLab-Flash-All") == "1"
	req.scoped = r.Header.Get("X-DeckLab-Owner") == "0"
	req.owner = req.member == nil && req.share == "" && req.actor == "web" && req.connection == "" && r.Header.Get("X-DeckLab-Grant-Generation") == "" && r.Header.Get("X-DeckLab-Owner") == "1"
	// Only the internal report request asks for holds. Regular health
	// checks, including those proxied from a browser, keep their old scope.
	req.supportHolds = req.path == "health" && r.Header.Get("X-DeckLab-Support-Holds") == "1" &&
		req.actor == "web" && req.member == nil && req.share == "" && req.connection == "" &&
		r.Header.Get("X-DeckLab-Grant-Generation") == "" && r.Header.Get("X-DeckLab-Owner") == ""
	if scope := r.Header.Get("X-DeckLab-Maintainer-Scope"); scope != "" {
		if !caseAgent.MatchString(req.actor) || req.actor != r.Header.Get("X-DeckLab-Actor") || req.maintainLabel ||
			r.Header.Get("X-DeckLab-Grant-Generation") == "" || r.Header.Get("X-DeckLab-Owner") == "1" ||
			req.member != nil || req.share != "" || r.Header.Get("X-DeckLab-Case-Author") != "" || r.Header.Get("X-DeckLab-Case-Debug") != "" ||
			(scope != "all" && scope != "connection") || (scope == "connection") != (req.connection != "") {
			return req, bad
		}
		req.maintainerScope = scope
	}
	if value := r.Header.Get("X-DeckLab-Case-Author"); value != "" {
		if value != "1" || req.path != "team-test-cases" || !req.scoped || !caseAgent.MatchString(req.actor) || req.connection != "" ||
			r.Header.Get("X-DeckLab-Grant-Generation") == "" || req.member != nil || req.share != "" || req.flashMaintainer || req.desktopMaintainer || req.maintainLabel ||
			!stationaccess.CaseRequest(req.q, req.data) {
			return req, bad
		}
		req.caseAuthor = true
	}
	if value := r.Header.Get("X-DeckLab-Case-Debug"); value != "" {
		var d stationaccess.CaseDebug
		if req.caseAuthor || !req.scoped || !caseAgent.MatchString(req.actor) || req.connection != "" ||
			r.Header.Get("X-DeckLab-Grant-Generation") == "" || req.member != nil || req.share != "" ||
			req.flashMaintainer || req.desktopMaintainer || req.maintainLabel ||
			json.Unmarshal([]byte(value), &d) != nil || !d.Allows(req.path, req.q, req.data) {
			return req, bad
		}
		req.caseDebug = &d
	}
	if raw := r.Header.Get("X-DeckLab-Case-Maintainer"); raw != "" {
		// Only Web can assert a named collaborator's role or bind a
		// single-board maintainer. This grants no other station operations.
		var scope object
		if !req.scoped || req.connection != "" || req.share != "" || req.maintainerScope != "" || req.caseDebug != nil || req.caseAuthor ||
			!(req.path == "case-plan-journal" || req.path == "board-test-cases" || req.path == "team-test-cases" ||
				req.path == "task-start" && (req.data["kind"] == "board-test" || req.data["kind"] == "serial-command" && req.data["serial_case"] != nil)) ||
			json.Unmarshal([]byte(raw), &scope) != nil || len(scope) != 1 {
			return req, bad
		}
		serial, ok := scope["serial"].(string)
		switch {
		case ok && serial == "" && req.actor == "web" && req.member != nil && !req.maintainLabel && r.Header.Get("X-DeckLab-Grant-Generation") == "":
			req.caseMember = true
		case ok && stationaccess.ValidCaseSerial(serial) && req.maintainLabel && req.member == nil &&
			caseAgent.MatchString(req.actor) && req.actor == r.Header.Get("X-DeckLab-Actor") && r.Header.Get("X-DeckLab-Grant-Generation") != "":
			if (req.path == "task-start" || req.path == "case-plan-journal") && req.data["serial"] != serial || req.q.Has("key") && req.q.Get("serial") != serial {
				return req, bad
			}
			req.caseSerial = serial
		default:
			return req, bad
		}
	}
	if e = req.readPrincipal(r.Header.Get("X-DeckLab-Recovery-Maintainer")); e != nil {
		return req, e
	}
	if e = req.parseFleet(r.Header); e != nil {
		return req, e
	}
	return req, nil
}
func (r request) metadataActor() string {
	if r.actor == "web" {
		return ""
	}
	return r.actor
}
func (r request) target(s *Station) (view, error) {
	key, serial, id := r.q.Get("key"), r.q.Get("serial"), r.q.Get("connection_id")
	if r.data != nil {
		key, serial, id = text(r.data, "key"), text(r.data, "serial"), text(r.data, "connection_id")
	}
	if r.connection != "" {
		if id != "" && id != r.connection {
			return view{}, problem(404, "device connection changed")
		}
		id = r.connection
	}
	v, err := s.selectView(key, serial, id)
	// A managed interface keeps its name when the operator changes boards.
	// A write prepared before that change must never follow the name alone.
	if err == nil && v.byPort() && r.data != nil && id == "" {
		return view{}, problem(409, "请刷新并确认当前接口连接后再操作")
	}
	return v, err
}

func (s *Station) ServeHTTP(w http.ResponseWriter, raw *http.Request) {
	r, e := parseRequest(raw)
	if e != nil {
		respond(w, 400, nil, e)
		return
	}
	if s.config.simulated && s.serveDemo(w, r) {
		return
	}
	if s.serveUpdateLease(w, raw, r) {
		return
	}
	if s.serveSettings(w, raw, r) {
		return
	}
	if r.data != nil {
		if !s.config.Settings.BeginWrite() {
			respond(w, 423, nil, problem(423, "正在应用配置"))
			return
		}
		defer s.config.Settings.EndWrite()
	}
	if r.path == "agent-revoke" && r.data != nil {
		reply, e := s.revoke(r)
		respond(w, 200, reply, e)
		return
	}
	if s.ctx.Err() != nil {
		respond(w, 503, nil, stationtask.ErrRegistryLost)
		return
	}
	// No extra database write is needed to track an in-flight grant. The
	// post-check also drops a reply that raced revocation.
	finish, e := s.grants.Begin(r.ctx, r.actor, r.generation)
	if e != nil {
		respond(w, 403, nil, e)
		return
	}
	defer finish()
	if r.path == "desktop/stream" && r.data == nil {
		s.desktopStream(w, raw, r)
		return
	}
	if r.data == nil && r.path == "artifact-download" {
		if e = s.downloadArtifact(w, raw, r); e != nil {
			respond(w, 404, nil, e)
		}
		return
	}
	if r.data == nil && r.path == "log" && r.q.Get("download") == "1" && r.q.Get("view") == "" {
		if e = s.downloadLog(w, r); e != nil {
			respond(w, 404, nil, e)
		}
		return
	}
	if r.data == nil && r.path == "session-events" {
		e = s.events(w, raw, r)
		if e != nil {
			respond(w, 400, nil, e)
		}
		return
	}
	if r.path == "task" || r.path == "tasks" || r.path == "task-cancel" || r.path == "task-recovery" || r.path == "flash-recovery" {
		w.Header().Set("X-DeckLab-Task-Scope", "2")
	}
	key := r.deviceReplyKey()
	status, data, e := s.handle(r)
	if after := finish(); after != nil {
		data, e = nil, after
	} else if key != "" && !(r.path == "team-test-cases" && data["configured"] == false) {
		var failure *stationtask.QueueFailure
		if e == nil || errors.As(e, &failure) && failure.Status != http.StatusForbidden {
			if data == nil {
				data = object{}
			}
			data["key"] = key
		}
	}
	respond(w, status, data, e)
}

// A device reply echoes the requested key, even across a rename or a stale
// connection. This is a correlation field, never a substitute for authorization
// or a result's device_key. A global query may also take a key as a filter.
func (r request) deviceReplyKey() string {
	if r.data == nil {
		key := r.q.Get("key")
		switch r.path {
		case "hardware", "probe-settings", "board-usage-history", "desktop/sessions", "desktop/frame", "desktop/preview",
			"sessions", "session", "serial", "input-owner", "operation", "commands", "activity", "logs", "log", "boot-log", "boot-search":
			return key
		case "flash-capabilities":
			if r.q.Get("target_id") == "" {
				return key
			}
		case "board-test-cases":
			if !r.owner || r.q.Get("view") == "round" {
				return key
			}
		case "team-test-cases":
			if r.q.Get("view") == "round" || r.teamDeviceScope() {
				return key
			}
		}
		return ""
	}
	if text(r.data, "target_id") != "" {
		return ""
	}
	switch r.path {
	case "input-claim", "input-release", "input-renew", "team-pc-script", "session-send", "send", "probe", "session-resize", "session-close",
		"session-release", "session-result", "session-takeover", "ssh-connect", "adb-connect", "ssh-enable",
		"probe-settings", "operation-cancel", "switch-mode", "label", "log-alias",
		"task-start", "image-download", "artifact-create", "flash-plan", "flash-selection", "flash-recovery",
		"file-transfer/start", "file-transfer/chunk", "file-transfer/batch", "file-transfer/finish", "file-transfer/abort":
		return text(r.data, "key")
	}
	if strings.HasPrefix(r.path, "desktop/") && r.path != "desktop/reserved-close" {
		return text(r.data, "key")
	}
	return ""
}

func (s *Station) handle(r request) (int, object, error) {
	if r.path == "channels" {
		data, e := s.channels(r)
		return 200, data, e
	}
	if r.path == "case-plan-journal" && r.data != nil {
		return s.casePlanJournal(r)
	}
	if r.path == "team-pc-worker" && r.data != nil {
		return 200, nil, s.reportPCWorker(r)
	}
	if r.path == "team-pc-script" && r.data != nil {
		reply, err := s.personalPCScript(r)
		return 200, reply, caseError(err)
	}
	if r.path == "board-test-cases" || r.path == "team-test-cases" {
		return s.cases(r)
	}
	if r.path == "plugins/serial-preview" {
		return previewSerialDriver(r)
	}
	if r.path == "plugins/board-control" {
		return s.boardPlugins(r)
	}
	if strings.HasPrefix(r.path, "desktop/") {
		return s.desktop(r)
	}
	if r.path == "device-preferences" || r.path == "probe-settings" {
		data, err := s.preferences(r)
		return 200, data, err
	}
	if r.path == "identify-batch" && r.data != nil {
		d, e := s.identifyBatch(r)
		return 200, d, e
	}
	if r.path == "control-slots" && r.data != nil {
		d, e := s.slots(r)
		return 200, d, e
	}
	if r.path == "port-aliases" {
		return s.aliases(r)
	}
	if r.data == nil {
		switch r.path {
		case "support-serial":
			if !r.owner {
				return 403, nil, problem(403, "owner required")
			}
			data, e := s.supportSerial(r)
			return 200, data, logError(e)
		case "usb-topology", "usb-throughput":
			if !r.owner {
				return 403, nil, problem(403, "USB 诊断仅限主访问")
			}
			data, e := s.usbStatus(r)
			if e == nil && r.path == "usb-topology" && s.links != nil && r.managesLinks() {
				s.addTopologyLinks(r.ctx, data)
			}
			return 200, data, e
		case "image-library", "image-catalog":
			data, e := s.imageIndex(r)
			return 200, data, e
		case "flash-discover":
			d, e := s.discoverFlash(r)
			return 200, d, e
		case "flash-capabilities":
			d, e := s.flashCapabilities(r)
			return 200, d, e
		case "health":
			health := s.health()
			if r.supportHolds {
				if holds, err := s.registry.SupportHolds(r.ctx); err == nil {
					health["holds"] = holds
				}
			}
			return 200, health, nil
		case "diagnostics":
			return 200, s.settingsDiagnostics(), nil
		case "board-usage-history":
			return s.usageHistory(r)
		case "devices":
			return 200, s.serialDirectory(r), nil
		case "hardware":
			v, e := r.target(s)
			if e != nil {
				return 404, nil, e
			}
			d, e := s.hardware(r, v)
			return 200, d, e
		case "capabilities":
			return 200, s.capabilities(), nil
		case "artifact":
			return s.handleArtifact(r)
		case "tasks", "task", "flash-events":
			data, e := s.tasks(r)
			return 200, data, e
		case "port-history":
			data, e := s.portHistory(r)
			return 200, data, e
		case "boot-compare":
			data, e := s.compare(r)
			return 200, data, e
		case "sessions", "session", "serial", "input-owner", "operation", "commands", "activity", "logs", "log", "boot-log", "boot-search":
			v, e := r.target(s)
			if e != nil {
				return 0, nil, e
			}
			data, e := s.readTerminal(r, v)
			if e == nil && !s.current(v) {
				return 0, nil, problem(404, "device connection changed")
			}
			if data != nil {
				data["key"] = v.key()
			}
			return 200, data, e
		}
	} else {
		if s.degrading() {
			return 0, nil, stationtask.ErrRegistryLost
		}
		switch r.path {
		case "usb-download-resolve":
			return s.usbOnly(r)
		case "flash-target":
			return s.handleFlashTarget(r)
		case "artifact-create", "artifact-append", "artifact-seal", "artifact-delete":
			return s.handleArtifact(r)
		case "rescue":
			return s.reconnect(r)
		case "identify":
			return s.legacyIdentify(r)
		case "ssh-connect", "adb-connect", "ssh-enable":
			if r.data["kind"] != nil {
				return 400, nil, problem(400, "invalid terminal request")
			}
			v, e := r.target(s)
			if e != nil {
				return 404, nil, e
			}
			r.data["kind"], r.data["serial"], r.data["connection_id"] = r.path, v.serial(), v.connection()
			if r.path == "ssh-enable" {
				return s.submitAndWait(r, 270*time.Second)
			}
			return s.submitAndWait(r, time.Minute)
		case "image-workspace":
			return s.imageWorkspace(r)
		case "image-prepare":
			return s.startImagePreparation(r)
		case "image-download":
			return s.startImageDownload(r)
		case "flash-stream":
			return s.startStream(r)
		case "flash-calibrate":
			return s.startCalibration(r)
		case "flash-plan":
			return s.startPreview(r)
		case "flash-selection":
			if r.data["action"] == "skip-verification" {
				return s.skipVerification(r)
			}
			if r.data["action"] == "boot-priority" {
				return s.startPriority(r)
			}
			return s.selectFlash(r)
		case "task-start":
			if text(r.data, "kind") == "flash" {
				return s.executeFlash(r)
			}
			if text(r.data, "kind") == "ram-boot" {
				return s.startRAM(r)
			}
			if text(r.data, "kind") == "nor-backup" {
				return s.startStorage(r)
			}
			data, e := s.submit(r)
			return 202, data, e
		case "file-transfer/start", "file-transfer/chunk", "file-transfer/batch", "file-transfer/finish", "file-transfer/abort":
			data, e := s.transferFile(r)
			return 200, data, e
		case "operation-cancel":
			data, e := s.cancelOperation(r)
			return 200, data, e
		case "flash-recovery":
			data, e := s.recoverFlash(r)
			return 200, data, e
		case "task-recovery":
			data, e := s.recoverJob(r)
			return 200, data, e
		case "task-cancel":
			data, e := s.cancelTask(r)
			return 200, data, e
		case "switch-mode":
			data, err := s.prepareSwitch(r)
			// An unbound USB hold may belong to a different board. Only
			// the station owner can inspect that task without board scope.
			if r.owner && err != nil {
				if id := stationtask.BlockingTask(err); id != "" {
					data = object{"blocking_task_id": id}
				}
			}
			return 200, data, err
		case "label":
			data, err := s.rename(r)
			return 200, data, err
		case "log-alias":
			v, e := r.target(s)
			if e != nil {
				return 0, nil, e
			}
			data, e := s.logAlias(r, v)
			return 200, data, e
		case "input-claim", "input-release", "input-renew", "session-send", "send", "probe", "session-resize", "session-close", "session-release", "session-result", "session-takeover":
			v, e := r.target(s)
			if e != nil {
				return 0, nil, e
			}
			if r.path == "session-close" || r.path == "session-takeover" || r.path == "session-release" || r.path == "session-result" || (r.path == "session-resize" || r.path == "session-send") && remoteSID(text(r.data, "sid")) {
				data, e := s.shellControl(r, v)
				return 200, data, e
			}
			data, e := s.control(r, v)
			if data != nil {
				data["key"] = v.key()
			}
			return 200, data, e
		}
	}
	return 404, nil, problem(404, "not found")
}

func (s *Station) health() object {
	rows, _ := s.directoryViews(true)
	online, pending := 0, 0
	failures := []object{}
	for _, v := range rows {
		if v.live() {
			if v.b != nil || v.byPort() {
				online++
			} else {
				pending++
			}
		}
		if v.a != nil && v.a.failCount > 0 {
			pending++
		}
		if v.a != nil && v.a.log.snapshot().Error != "" {
			failures = append(failures, object{"key": v.key(), "kind": "serial", "error": "serial archive write failed"})
		}
	}
	registry := "ok"
	if s.degrading() {
		registry = "degraded"
	}
	store := s.storage()
	health := object{"role": "collector", "pid": os.Getpid(), "registry_owner": "go", "registry": object{"state": registry}, "version": s.config.Version, "started": float64(s.started.UnixNano()) / 1e9, "uptime": time.Since(s.started).Seconds(), "devices": len(rows), "online": online, "pending": pending, "offline": len(rows) - pending - online, "disk_total": store["total"], "disk_free": store["free"], "storage": store, "retention": s.retentionStatus(), "logging_ok": len(failures) == 0, "log_errors": failures}
	if issue := s.registry.InputAuditIssue(); issue != "" {
		health["input_audit_issue"] = issue
	}
	return health
}

func (s *Station) revoke(r request) (object, error) {
	generation, e := intField(r.data, "revocation_generation", 1, 1, 1<<63-1)
	if e != nil || !strings.HasPrefix(r.actor, "shared-agent/") {
		return nil, problem(400, "invalid revocation")
	}
	n, e := s.grants.Block(r.ctx, r.actor, generation)
	if e != nil {
		return nil, e
	}
	s.jobs.abortActor(r.actor)
	s.desktops.close(r.actor)
	stopped, e := s.registry.StopActor(r.ctx, r.actor)
	if e != nil {
		return nil, e
	}
	rows, _ := s.views()
	for _, v := range rows {
		if v.a != nil {
			v.a.input.drop(r.actor)
			v.a.commandSSH.Drop(r.actor)
			if d := v.a.transfer.Load(); d != nil && d.actor == r.actor {
				d.cancel()
				stopped = false
			}
			for _, h := range v.a.shells.all() {
				if !h.revoke(r.ctx, r.actor) {
					stopped = false
				}
			}
		}
	}
	return object{"actor": r.actor, "revocation_generation": n, "sessions_closed": stopped && s.grants.Idle(r.actor)}, nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
func (s *Station) tasks(r request) (object, error) {
	p := r.q.Get
	q := stationtask.ReceiptQuery{Actor: r.actor, HideBatches: !r.owner, Serial: optional(p("serial")), ConnectionID: optional(p("connection_id")), TargetSerial: optional(p("target_serial")), TargetID: optional(p("target_id")), ConnectionScope: r.connection != ""}
	if r.connection != "" {
		q.ConnectionID = &r.connection
	}
	if r.path == "flash-events" {
		after, e := number(p("after"), 0, 0, 1<<63-1)
		if e != nil {
			return nil, problem(400, "invalid flash event cursor")
		}
		q.TaskID = optional(p("id"))
		q.FlashEventsAfter = &after
		if q.TaskID == nil {
			return nil, problem(404, "flash task not found")
		}
	} else if r.path == "task" {
		q.TaskID = optional(p("id"))
		q.RequestID = optional(p("request_id"))
		if r.q.Has("commands_after") || r.q.Has("commands_limit") {
			after, e := number(p("commands_after"), 0, 0, 1<<63-1)
			limit, f := number(p("commands_limit"), 20, 1, 100)
			if e != nil || f != nil || q.TaskID == nil || r.q.Has("stdout_offset") || r.q.Has("stderr_offset") {
				return nil, problem(400, "use a session task ID and valid command pagination")
			}
			q.CommandsAfter, q.CommandsLimit = &after, int(limit)
		}
		if (q.TaskID == nil) == (q.RequestID == nil) {
			return nil, problem(400, "choose a task ID or a request ID")
		}
		if actor := p("lookup_actor"); actor != "" && actor != r.actor {
			if q.RequestID == nil || r.actor != "web" || len(actor) > 80 {
				return nil, problem(404, "task not found")
			}
			q.Actor = actor
		}
	} else {
		// The browser restores up to 100 tasks. MCP enforces its own smaller page size.
		limit, e := number(p("limit"), 20, 1, 100)
		if e != nil {
			return nil, problem(400, "invalid task pagination")
		}
		q.Limit = int(limit)
		q.Offset, e = number(p("offset"), 0, 0, 1<<63-1)
		if e != nil {
			return nil, problem(400, "invalid task pagination")
		}
		q.FlashHistory = p("history") == "flash" || p("category") == "flashing"
		q.CaseHistory = p("history") == "cases" || p("category") == "cases"
		q.ActiveCases = q.CaseHistory && p("status") == "running"
		q.FileTransferHistory = p("history") == "file-transfer" || p("category") == "file-transfer"
	}
	result, e := s.registry.Receipt(r.ctx, q)
	if e != nil {
		return nil, e
	}
	if q.FlashEventsAfter == nil && result.Status == 404 && q.TaskID != nil && r.principal != nil && r.actor != "web" && (r.principal.serial == "" || r.principal.serial == p("serial")) {
		q.Actor = "web"
		q.HideBatches = true
		other, err := s.registry.Receipt(r.ctx, q)
		if err != nil {
			return nil, err
		}
		if other.Status == 200 && pendingRecovery(other.Task) && r.principal.covers(other.Task.BoardTargets) {
			result = other
		}
	}
	if result.Status != 200 {
		return nil, problem(result.Status, result.Detail)
	}
	if q.FlashEventsAfter != nil {
		page := result.FlashEvents
		if page == nil || result.Task == nil {
			return nil, problem(404, "flash task not found")
		}
		raw, e := strictjson.Decode(result.Task.Flash)
		details, err := publicFlash(raw, result.Task.RequestID)
		if e != nil || err != nil {
			return nil, problem(503, "invalid flash task details")
		}
		reply := object{"events": page.Events, "next_cursor": page.Next, "has_more": page.More, "gap": page.Gap, "details": details, "next_after": page.Next, "truncated_before": page.Gap}
		// The journal already checked the task and attachment for this page.
		// Avoid a second poll that could observe a later task state.
		if p("include_task") == "1" {
			task := result.Task
			reply["task_id"], reply["state"] = task.ID, task.State
			reply["outcome"], reply["error"] = task.Outcome, task.Error
		}
		return reply, nil
	}
	if q.TaskID != nil || q.RequestID != nil {
		reply := object{"task": result.Task}
		if result.CommandPage != nil {
			reply["command_page"] = result.CommandPage
		}
		if (result.Task.Kind == "team-plan" || result.Task.Kind == "board-test") && (r.managesCases() || r.boardMaintainer() || r.actor == "web") {
			if site, err := s.casePlatform(nil); err == nil && site != nil {
				if link := site.ReceiptPlanURL(decodeCase(result.Task.Result)); link != "" {
					reply["plan_url"] = link
				}
			}
		}
		if r.path == "task" && (r.q.Has("stdout_offset") || r.q.Has("stderr_offset")) {
			output, err := s.taskOutput(r, result.Task)
			if err != nil {
				return nil, err
			}
			reply["command_output"] = output
		}
		return reply, nil
	}
	if q.CaseHistory && p("summary") == "1" && result.Tasks != nil {
		return s.caseSummaries(*result.Tasks, r.managesCases() || r.boardMaintainer() || r.actor == "web"), nil
	}
	return object{"tasks": result.Tasks}, nil
}

// Advertise only the operations handled by the selected collector build.
// The same discovery document is used by the Web, CLI and MCP adapters.
func (s *Station) capabilities() object {
	return s.executionContract(runtime.GOOS)
}
