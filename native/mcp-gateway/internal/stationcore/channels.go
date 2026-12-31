//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationlink"
	"decklab/mcp-gateway/internal/stationtask"
)

var (
	linkRevision   = regexp.MustCompile("^[0-9a-f]{64}$")
	linkSessionID  = regexp.MustCompile("^[0-9a-f]{24}$")
	linkIdentifier = regexp.MustCompile("^[a-z][a-z0-9_-]{0,47}$")
)

func (r request) managesLinks() bool {
	return r.owner && !r.channelAgent && !r.scoped && r.principal == nil && r.actor == "web"
}

// The proxy supplies the actual grant scope independently of the JSON body.
// A board token must never become access to an unassigned or port-mode probe.
func (r request) linkAccess() bool {
	if r.member != nil || r.share != "" || r.connection != "" || r.caseAuthor || r.caseDebug != nil || r.temporary != nil {
		return false
	}
	if r.owner {
		return r.actor == "web" && r.principal == nil && !r.scoped
	}
	if !r.channelAgent || r.principal == nil || !r.scoped || r.principal.actor != r.actor || !caseAgent.MatchString(r.actor) {
		return false
	}
	if r.maintainerScope == "all" {
		return r.principal.serial == ""
	}
	return r.maintainLabel && r.principal.serial != "" && !stationtask.IsPortControlKey(r.principal.serial) && text(r.data, "serial") == r.principal.serial
}

func (r request) permitsLink(spec stationlink.Spec, ref string) bool {
	if !r.managesLinks() && !spec.AllowAgent {
		return false
	}
	if r.owner {
		return true
	}
	if ref == "" {
		return false
	}
	if r.maintainerScope == "all" {
		return true
	}
	return r.principal != nil && r.principal.serial == ref && !stationtask.IsPortControlKey(ref)
}

func (r request) linkCaller() string {
	scope := ""
	if r.principal != nil {
		scope = r.principal.serial
	}
	return stationconfig.Digest([]any{r.actor, r.client, r.generation, r.owner, r.channelAgent, r.maintainerScope, scope})
}

func (r request) validateLinkRequest() error {
	m := r.data
	bad := problem(400, "invalid channel request")
	if m == nil || len(r.q) != 0 {
		return bad
	}
	op := text(m, "action")
	allowed := []string{"actor", "client_id", "action", "serial"}
	if op != "list" {
		allowed = append(allowed, "request_id")
		if !requestPattern.MatchString(text(m, "request_id")) {
			return bad
		}
	}
	switch op {
	case "list":
		allowed = append(allowed, "channel", "connection_id")
	case "open":
		allowed = append(allowed, "channel", "revision", "generation", "connection_id", "ttl")
		if text(m, "generation") == "" || len(text(m, "generation")) > 128 {
			return bad
		}
	case "call":
		allowed = append(allowed, "session_id", "operation", "params")
		if !linkIdentifier.MatchString(text(m, "operation")) {
			return bad
		}
		if params, ok := m["params"]; ok {
			if _, valid := params.(object); !valid {
				return bad
			}
		}
	case "renew":
		allowed = append(allowed, "session_id", "ttl")
	case "close":
		allowed = append(allowed, "session_id")
	case "status":
	case "bind":
		if !r.managesLinks() {
			return problem(403, "只有工位主用户可以修改接线")
		}
		allowed = append(allowed, "channel", "revision", "display", "connection_id")
		if _, given := m["serial"]; !given && text(m, "connection_id") == "" {
			return bad
		}
		if x, ok := m["display"]; ok && x != "device" && x != "station" {
			return bad
		}
	case "recover":
		if !r.managesLinks() {
			return problem(403, "只有工位主用户可以解除恢复占用")
		}
		if m["process_stopped_confirmed"] != true || m["serial"] != nil {
			return bad
		}
		allowed = append(allowed, "session_id", "process_stopped_confirmed")
	default:
		return bad
	}
	if op == "open" || op == "bind" {
		if !linkRevision.MatchString(text(m, "revision")) || !linkIdentifier.MatchString(text(m, "channel")) {
			return bad
		}
	}
	if slices.Contains(allowed, "session_id") && !linkSessionID.MatchString(text(m, "session_id")) {
		return bad
	}
	for key, v := range m {
		if !slices.Contains(allowed, key) {
			return bad
		}
		switch key {
		case "params", "process_stopped_confirmed":
		case "ttl":
			if _, e := intField(m, "ttl", 300, 30, 3600); e != nil {
				return e
			}
		case "serial":
			if _, ok := v.(string); !ok || len(text(m, key)) > 400 || stationtask.IsPortControlKey(text(m, key)) {
				return bad
			}
		case "connection_id":
			if !linkSessionID.MatchString(text(m, key)) {
				return bad
			}
		case "channel":
			if !linkIdentifier.MatchString(text(m, key)) {
				return bad
			}
		default:
			if _, ok := v.(string); !ok {
				return bad
			}
		}
	}
	return nil
}

func (s *Station) channels(r request) (object, error) {
	if !r.linkAccess() || s.config.simulated {
		return nil, problem(403, "没有通路访问权限")
	}
	if e := r.validateLinkRequest(); e != nil {
		return nil, e
	}
	action := text(r.data, "action")
	rec := stationtask.LinkRecord{Caller: r.linkCaller(), RequestID: text(r.data, "request_id")}
	if action == "status" {
		return s.linkStatus(r, rec)
	}
	if s.links == nil {
		if action == "list" {
			return object{"channels": []object{}, "can_manage": r.managesLinks()}, nil
		}
		return nil, problem(404, "工位未启用扩展通路")
	}
	lm := s.links
	if !lm.begin() {
		return nil, problem(503, "工位正在停止")
	}
	defer lm.requests.Done()
	ctx, cancel := context.WithCancel(r.ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	defer cancel()
	r.ctx = ctx
	if action == "list" {
		return s.listLinks(r)
	}
	rec.Digest = stationconfig.Digest(r.data)
	out := object{"request_id": rec.RequestID, "action": action}
	for _, key := range []string{"channel", "operation", "session_id"} {
		if v := text(r.data, key); v != "" {
			out[key] = v
		}
	}
	rec.Receipt, _ = json.Marshal(out)
	accepted, err := s.registry.StartLinkRequest(ctx, rec)
	if err != nil {
		return nil, err
	}
	if !accepted {
		return s.linkStatus(r, rec)
	}
	switch action {
	case "open":
		err = s.openLink(r, out)
	case "bind":
		err = s.bindLink(r, out)
	case "recover":
		err = s.recoverLink(r, out)
	default:
		err = s.useLink(r, out)
	}
	rec.State = "completed"
	if err != nil {
		var q *stationtask.QueueFailure
		if !errors.As(err, &q) {
			q = &stationtask.QueueFailure{Status: 503, Detail: "通路服务暂不可用"}
			if errors.Is(err, stationaccess.ErrDenied) {
				q = &stationtask.QueueFailure{Status: 403, Detail: "通路授权已失效"}
			}
			err = q
		}
		rec.State = "failed"
		if out["state"] == "unknown" {
			rec.State = "unknown"
		}
		out["error"], out["http_status"] = q.Detail, q.Status
	}
	out["state"] = rec.State
	rec.Receipt, _ = json.Marshal(out)
	// The operation may already have reached the adapter. Commit its result
	// independently of a cancelled tab or transport. Never invoke it twice.
	done, finish := context.WithTimeout(context.Background(), 10*time.Second)
	defer finish()
	if e := s.registry.CompleteLinkRequest(done, rec); e != nil {
		return object{"state": "unknown", "request_id": rec.RequestID}, problem(503, "未确认操作结果，请按原请求编号查询")
	}
	return out, err
}

func (s *Station) linkStatus(r request, q stationtask.LinkRecord) (object, error) {
	record, err := s.registry.LinkRequest(r.ctx, q.Caller, q.RequestID)
	if err != nil {
		return nil, err
	}
	if record.RequestID == "" {
		return nil, problem(404, "没有此请求的记录")
	}
	if q.Digest != "" && q.Digest != record.Digest {
		return nil, problem(409, "请求编号已经用于其他通路操作")
	}
	var out object
	d := json.NewDecoder(bytes.NewReader(record.Receipt))
	d.UseNumber()
	if err = d.Decode(&out); err != nil || out == nil {
		return nil, problem(503, "无法读取通路操作记录")
	}
	if id := text(out, "channel"); id != "" && !r.managesLinks() {
		if s.links == nil {
			return nil, problem(403, "通路授权已变化")
		}
		spec, ok := s.links.channel(id)
		if !ok || !spec.AllowAgent {
			return nil, problem(403, "通路授权已变化")
		}
	}
	out["state"], out["created"], out["updated"] = record.State, record.Created, record.Updated
	if record.State == "unknown" && out["error"] == nil {
		out["error"] = "采集器意外中断，操作结果未知，请先核对设备"
	}
	if q.Digest != "" {
		if code, e := intField(out, "http_status", 200, 200, 599); e == nil && code >= 400 {
			return out, problem(int(code), text(out, "error"))
		}
	}
	return out, nil
}
