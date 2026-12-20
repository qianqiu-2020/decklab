//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"decklab/mcp-gateway/internal/stationapi"
)

var planRequestID = regexp.MustCompile(`^[A-Za-z0-9_-]{8,100}$`)

// Keep the caller's proof in memory for this plan only. Resolve it on each
// call, including reads, and retain the ordinary per-route grant checks.
// Never copy the original body or arbitrary caller-supplied headers.
func (s *Server) planSession(r *http.Request, p principal) *stationapi.Session {
	host, remote, secure := r.Host, r.RemoteAddr, r.TLS
	headers := http.Header{}
	for _, k := range []string{"Authorization", "Cookie", "Origin", "Referer", "Sec-Fetch-Site"} {
		for _, v := range r.Header.Values(k) {
			headers.Add(k, v)
		}
	}
	local := r.Context().Value(http.LocalAddrContextKey)
	verified := r.Context().Value(verifiedOrigin{}) == s
	return stationapi.PlanSession(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		req.Host, req.RemoteAddr, req.TLS = host, remote, secure
		ctx := req.Context()
		if local != nil {
			ctx = context.WithValue(ctx, http.LocalAddrContextKey, local)
		}
		if verified {
			ctx = context.WithValue(ctx, verifiedOrigin{}, s)
		}
		req = req.WithContext(ctx)
		for k, vs := range headers {
			req.Header[k] = vs
		}
		if !s.current(req, p) {
			failure(w, 403, "计划发起人的授权已变化", "")
			return
		}
		s.ServeHTTP(w, req)
	}), p.grant != nil, r.Header.Get("X-DeckLab-Client-Id"))
}

func (s *Server) planJournal(ctx context.Context, h http.Header, m object) (object, int) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	data, e := json.Marshal(m)
	if e == nil {
		response, err := s.cfg.Backend.send(ctx, http.MethodPost, "/api/case-plan-journal", nil, h, data)
		if err == nil {
			defer response.Body.Close()
			if out, err := readObject(response.Body, 8192); err == nil {
				return out, response.StatusCode
			}
		}
	}
	return object{"error": "计划回执未确认，请按原请求编号查询"}, 503
}

func (s *Server) casePlan(w http.ResponseWriter, r *http.Request, c *invocation) {
	m := c.payload
	if !c.post || !c.managesCases() || !mediaJSON(r) || !one(str(m, "action"), "preview", "start") {
		failure(w, 400, "请选择预检或执行测试计划", "")
		return
	}
	for k := range m {
		if !one(k, "key", "serial", "connection_id", "actor", "request_id", "action", "plan", "review", "confirm_flash") {
			failure(w, 400, "未知的计划字段", "")
			return
		}
	}
	if m["action"] == "start" && !planRequestID.MatchString(str(m, "request_id")) {
		failure(w, 400, "请提供唯一请求编号", "")
		return
	}
	plan, err := stationapi.ParseCasePlan(m["plan"])
	if err != nil {
		failure(w, 400, err.Error(), "invalid-plan")
		return
	}
	client := s.planSession(r, c.principal)
	a, err := client.Select(r.Context(), str(m, "key"))
	if err != nil || a.Key == "" || a.Key != m["key"] || a.Serial == "" || a.Serial != m["serial"] ||
		a.Connection == "" || a.Connection != m["connection_id"] || a.Row["alive"] != true || a.Row["management_mode"] == "port" {
		failure(w, 409, "请选择已识别板卡并确认当前连接", "stale-connection")
		return
	}
	reviewed, err := client.ReviewPlan(r.Context(), a, plan)
	if err != nil {
		failure(w, 409, err.Error(), "plan-review-required")
		return
	}
	stamp := sign(s.marker, c.actor+"|"+reviewed.Fingerprint(plan, a))
	if m["action"] == "preview" {
		reply(w, 200, object{"key": a.Key, "serial": a.Serial, "connection_id": a.Connection, "review": stamp,
			"steps": reviewed.Items, "writes_disk": plan.WritesDisk()})
		return
	}
	if !hmac.Equal([]byte(str(m, "review")), []byte(stamp)) || plan.WritesDisk() && m["confirm_flash"] != true {
		failure(w, 409, "请重新预检当前板卡和计划，刷写需确认覆盖目标盘", "plan-review-required")
		return
	}
	if !s.current(r, c.principal) {
		s.unauthorized(w, r)
		return
	}
	h := c.headers
	admission, status := s.planJournal(r.Context(), h, object{"action": "start", "key": a.Key, "serial": a.Serial,
		"connection_id": a.Connection, "plan": plan, "request_id": m["request_id"]})
	id := str(admission, "task_id")
	if status != 200 {
		reply(w, status, admission)
		return
	}
	if id == "" {
		backendError(w)
		return
	}
	if admission["replayed"] == false {
		save := func(state stationapi.Object) (bool, error) {
			state["action"], state["task_id"], state["serial"] = "checkpoint", id, a.Serial
			data, status := s.planJournal(context.Background(), h, state)
			if status != 200 {
				return false, unavailable
			}
			return data["active"] == true, nil
		}
		// Run only after admission has committed. Repeating the request or
		// reopening the browser can only read the original task.
		go client.ExecutePlan(a, id, plan, reviewed, save)
	}
	reply(w, 202, object{"key": a.Key, "serial": a.Serial, "connection_id": a.Connection, "task_id": id,
		"request_id": m["request_id"], "replayed": admission["replayed"]})
}
