//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationshell"
)

const (
	supportLogHeader   = "X-DeckLab-Support-Log"
	supportAfterHeader = "X-DeckLab-Support-After"
)

// Only the issuing administrator selects sources. The two sources may be
// independent (e.g. a USB-only flash and an as yet unidentified UART).
type supportLogs struct {
	Task       string `json:"task_id,omitempty"`
	Serial     string `json:"serial,omitempty"`
	Connection string `json:"connection_id,omitempty"`
	File       string `json:"file,omitempty"`
}

var supportFileName = regexp.MustCompile(`^(?:[0-9a-f]{12}(?:[0-9a-f]{12})?-)*serial-(?:[a-zA-Z0-9_.-]+-)?[0-9]{8}\.log$`)

func supportSelection(raw any) (supportLogs, bool) {
	m, _ := raw.(object)
	for k, v := range m {
		if _, ok := v.(string); !ok || str(m, k) == "" || !one(k, "task_id", "serial", "connection_id", "file") {
			return supportLogs{}, false
		}
	}
	l := supportLogs{Task: str(m, "task_id"), Serial: str(m, "serial"), Connection: str(m, "connection_id"), File: str(m, "file")}
	if l.Task != "" && !supportTaskID.MatchString(l.Task) ||
		l.Serial != "" && !stationaccess.ValidCaseSerial(l.Serial) ||
		l.Connection != "" && (!supportTaskID.MatchString(l.Connection) || l.Serial != "") {
		return supportLogs{}, false
	}
	if l.File == "" {
		return l, l.Task != "" && l.Connection == ""
	}
	return l, len(l.File) <= 255 && supportFileName.MatchString(l.File) && (l.Connection != "" || l.Serial != "")
}

func (s *Server) shareSupportLogs(w http.ResponseWriter, r *http.Request, origin, session string, raw any) {
	logs, ok := supportSelection(raw)
	if !ok {
		failure(w, 400, "invalid support logs", "")
		return
	}
	a := &s.support
	a.mu.Lock()
	existing := a.current(origin)
	if origin == "" || existing != nil || a.pending != nil {
		a.mu.Unlock()
		if existing != nil && existing.logs == logs {
			reply(w, 200, existing.state(true))
			return
		}
		failure(w, 409, "请核对当前链接，停止共享后再更改日志范围。", "support-changed")
		return
	}
	// Reserve the one grant slot while resolving the original receipts. Do
	// not publish the capability or silently downgrade a missing selection.
	x := newSupportLink(origin, session)
	x.logs = logs
	a.pending = x
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	code := s.prepareSupportLogs(ctx, x)
	origin = s.supportOrigin()
	a.mu.Lock()
	if x.revoked || a.pending != x || origin != x.origin || ctx.Err() != nil {
		code = 409
	}
	if a.pending == x {
		a.pending = nil
	}
	if code == 200 {
		a.active = x
	}
	a.mu.Unlock()
	if code != 200 {
		failure(w, code, "无法共享所选日志，请核对任务、串口连接和归档。", "support-log-unavailable")
		return
	}
	reply(w, 200, x.state(true))
}

func (s *Server) prepareSupportLogs(ctx context.Context, x *supportLink) int {
	l := x.logs
	if l.Task != "" {
		if _, code := s.supportFlashPage(ctx, l.Task, 0); code != 200 {
			return code
		}
	}
	if l.Serial == "" && l.Connection == "" {
		return 200
	}
	q := url.Values{}
	if l.Serial != "" {
		q.Set("serial", l.Serial)
	} else {
		q.Set("connection_id", l.Connection)
	}
	if l.File != "" {
		q.Set("file", l.File)
	} else {
		q.Set("task", l.Task)
	}
	data, code := s.supportSerialQuery(ctx, q)
	if code != 200 {
		return code
	}
	x.archive = str(data, "handle")
	if !supportTaskID.MatchString(x.archive) {
		return 503
	}
	return 200
}

func (s *Server) supportSerialQuery(ctx context.Context, q url.Values) (object, int) {
	h := http.Header{}
	h.Set("X-DeckLab-Actor", "web")
	h.Set("X-DeckLab-Owner", "1")
	data, code, err := s.cfg.Backend.query(ctx, "/api/support-serial", q, h)
	if err != nil || code != 200 {
		if code == 404 || code == 400 {
			return nil, 404
		}
		return nil, 503
	}
	return data, 200
}

func (s *Server) serveSupportLog(w http.ResponseWriter, r *http.Request, x *supportLink) {
	kind, cursor := r.Header.Get(supportLogHeader), r.Header.Get(supportAfterHeader)
	after, err := strconv.ParseUint(cursor, 10, 53)
	deny := func() { failure(w, 403, "诊断链接不可用或已失效", "support-unavailable") }
	if err != nil || strconv.FormatUint(after, 10) != cursor ||
		len(r.Header.Values(supportLogHeader)) != 1 || len(r.Header.Values(supportAfterHeader)) != 1 ||
		!(kind == "flash" && x.logs.Task != "" || kind == "serial" && x.archive != "") {
		deny()
		return
	}
	a := &s.support
	a.mu.Lock()
	busy := &x.readingFlash
	if kind == "serial" {
		busy = &x.readingSerial
	}
	if a.current(s.supportOrigin()) != x {
		a.mu.Unlock()
		deny()
		return
	}
	if *busy {
		a.mu.Unlock()
		failure(w, 429, "正在读取日志，请稍后重试", "support-busy")
		return
	}
	*busy = true
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var out object
	var code int
	if kind == "flash" {
		out, code = s.supportFlashPage(ctx, x.logs.Task, int64(after))
	} else {
		var data object
		data, code = s.supportSerialQuery(ctx, url.Values{"handle": {x.archive}, "after": {cursor}})
		if code == 200 {
			text, valid := data["data"].(string)
			more, flag := data["more"].(bool)
			next := supportCursor(data["next"])
			if !valid || !flag || next < int64(after) || next == int64(after) && (more || text != "") {
				code = 503
			} else {
				out = object{"data": text, "next": next, "more": more}
			}
		}
	}
	a.mu.Lock()
	*busy = false
	valid := a.current(s.supportOrigin()) == x
	a.mu.Unlock()
	if !valid {
		deny()
		return
	}
	if ctx.Err() != nil {
		code = 503
	}
	if code != 200 {
		failure(w, code, "原日志不可用", "support-log-unavailable")
		return
	}
	out["kind"], out["after"] = kind, after
	reply(w, 200, out)
}

func supportCursor(n any) int64 {
	number, ok := n.(json.Number)
	v, err := number.Int64()
	if !ok || err != nil || v < 0 || v >= 1<<53 {
		return -1
	}
	return v
}

// The existing flash-events reader enforces flash task kinds and retention.
// Project the same event fields used by the workstation's history viewer,
// never private execution plans, command arguments or arbitrary task results.
func (s *Server) supportFlashPage(ctx context.Context, id string, after int64) (object, int) {
	h := http.Header{}
	h.Set("X-DeckLab-Actor", "web")
	q := url.Values{"id": {id}, "after": {strconv.FormatInt(after, 10)}, "include_task": {"1"}}
	page, code, err := s.cfg.Backend.query(ctx, "/api/flash-events", q, h)
	if code == 404 {
		return nil, 404
	}
	rows, ok := page["events"].([]any)
	if err != nil || code != 200 || str(page, "task_id") != id || !ok {
		return nil, 503
	}
	more, flag := page["has_more"].(bool)
	gap, valid := page["gap"].(bool)
	if !flag || !valid || more && len(rows) == 0 {
		return nil, 503
	}
	prev := after
	events := make([]object, 0, len(rows))
	for _, raw := range rows {
		e, ok := raw.(object)
		cursor := supportCursor(e["cursor"])
		if !ok || cursor <= prev {
			return nil, 503
		}
		gap = gap || cursor != prev+1
		prev = cursor
		row := supportFields(e, `cursor redacted seq event type phase command operation status
			storage partition message done total received_ms elapsed_ms invocation decklab_version
			usb_port usb_address vendor_id product_id usb_link_speed usb_speed_policy usb_observation
			executor_sha256 image_sha256 fsbl_sha256 uboot_sha256 diagnostic_id boundary code
			exit_status step step_kind step_elapsed_ms reply error`)
		// A remote browser may be in another time zone. Match the archive's
		// station-local wall clock, including the offset at the time of the event.
		if ms := supportCursor(e["received_ms"]); ms >= 0 {
			row["station_time"] = time.UnixMilli(ms).Format(time.DateTime + ".000 -07:00")
		}
		for key, fields := range map[string]string{
			"selector": "usb_address port_path", "observed_selector": "usb_address port_path",
			"expected": "product_id stage version_ic seconds", "artifact": "name size sha256",
		} {
			if obj, ok := e[key].(object); ok {
				row[key] = supportFields(obj, fields)
			}
		}
		if ports, ok := e["watched_usb_ports"].([]any); ok {
			var names []string
			for _, raw := range ports {
				if p, ok := raw.(string); ok && !stationshell.SensitiveLogLine(p) {
					names = append(names, p)
				}
			}
			row["watched_usb_ports"] = names
		}
		events = append(events, row)
	}
	if supportCursor(page["next_cursor"]) != prev {
		return nil, 503
	}
	out := supportFields(page, "task_id state error outcome")
	out["events"], out["next"], out["more"], out["gap"] = events, prev, more, gap
	if details, ok := page["details"].(object); ok {
		out["details"] = supportFlashDetails(details)
	}
	return out, 200
}

func supportFlashDetails(d object) object {
	out := supportFields(d, `operation target_id target_generation generation board_serial serial
		request_serial resolved_serial error_code diagnostic_id mode verify phase system_disk
		verification_scope readback_bytes verified_bytes ec_result write_result verify_result boot_result`)
	for _, k := range []string{"ec_result", "write_result", "verify_result", "boot_result"} {
		if result, ok := d[k].(object); ok {
			out[k] = supportFields(result, "status message")
		}
	}
	for _, field := range []string{"component_results", "media_written"} {
		data, ok := d[field].(object)
		if !ok {
			continue
		}
		results := object{}
		for _, medium := range []string{"system", "nor"} {
			if part, ok := data[medium].(object); ok {
				results[medium] = supportFields(part, "target partition_table write_result verify_result boot_result")
			}
		}
		out[field] = results
	}
	return out
}

func supportFields(m object, names string) object {
	out := object{}
	for _, k := range strings.Fields(names) {
		switch v := m[k].(type) {
		case string:
			if stationshell.SensitiveLogLine(v) || strings.Contains(v, "://") {
				v = stationshell.HiddenSupportLine
			}
			out[k] = v
		case json.Number, bool:
			out[k] = v
		case []any:
			if k == "port_path" {
				path := []json.Number{}
				for _, part := range v {
					if n, ok := part.(json.Number); ok {
						path = append(path, n)
					}
				}
				out[k] = path
			}
		}
	}
	return out
}
