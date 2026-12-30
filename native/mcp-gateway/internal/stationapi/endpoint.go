package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Connect is for explicit CLI endpoints only. MCP can only use Local, and
// cannot supply an origin or opt into unauthenticated requests.
func Connect(origin, token, actor string, timeout time.Duration) (*Session, error) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || strings.ContainsAny(origin, "?#") || timeout <= 0 || timeout > time.Hour {
		return nil, errors.New("URL must be an http(s) service URL without credentials/query/fragment")
	}
	server := newServer(strings.TrimRight(origin, "/"), timeout)
	server.cli = true
	server.client.Transport.(*http.Transport).Proxy = http.ProxyFromEnvironment
	authorization := ""
	if token != "" {
		authorization = "Bearer " + token
	}
	return server.Session(authorization, actor, ""), nil
}

func (s *Session) Select(ctx context.Context, selector string) (Attachment, error) {
	dir, f := s.read(ctx, "/api/devices", nil)
	if f != nil {
		return Attachment{}, f
	}
	return Select(dir, selector)
}

// A board may keep its lease and flash session across USB enumeration.
// Terminal and transport operations always pin the observed connection.
func boardScoped(path string, p Object) bool {
	switch path {
	case "/api/input-owner", "/api/input-renew", "/api/flash-capabilities", "/api/flash-plan", "/api/flash-selection", "/api/flash-recovery", "/api/flash-events":
		return true
	case "/api/task-start":
		return p["kind"] == "flash" || p["kind"] == "nor-backup"
	case "/api/input-release":
		return p["scope"] == "board" || p["scope"] == "channel"
	}
	return strings.HasPrefix(path, "/api/desktop/")
}

func (s *Session) Get(ctx context.Context, a Attachment, path string, fields Object) (Object, error) {
	query := url.Values{}
	for k, v := range fields {
		if v != nil {
			query.Set(k, fmt.Sprint(v))
		}
	}
	if a.Key != "" {
		query.Set("key", a.Key)
		if path != "/api/task" && path != "/api/tasks" {
			if a.Serial != "" {
				query.Set("serial", a.Serial)
			}
			if a.Connection != "" && !boardScoped(path, nil) {
				query.Set("connection_id", a.Connection)
			}
		}
	}
	result, f := s.read(ctx, path, query)
	if f != nil {
		return nil, f
	}
	return result, nil
}

func (s *Session) Post(ctx context.Context, a Attachment, path string, fields Object) (Object, error) {
	data := make(Object, len(fields)+3)
	for k, v := range fields {
		data[k] = v
	}
	if a.Key != "" {
		data["key"] = a.Key
		if path != "/api/task-cancel" {
			if a.Serial != "" {
				data["serial"] = a.Serial
			}
			if !boardScoped(path, data) && a.Connection != "" {
				if !optional(data, "connection_id", a.Connection) {
					return nil, errors.New(staleConnection)
				}
				data["connection_id"] = a.Connection
			}
		}
	}
	result, _, f := s.command(ctx, path, data)
	if f != nil {
		if path == "/api/session-send" {
			normalizeInputFailure(f)
		}
		return nil, f
	}
	return result, nil
}

func failure(code, message string) *Failure {
	return &Failure{Message: message, Detail: Object{"code": code}, Rejected: true}
}

// Contract checks precede submission. A successful HTTP response alone does
// not mean the device was reached or the requested effect was observed.
func ValidateContract(c Object, kind string) error {
	contract, tasks := obj(c, "contract"), obj(c, "tasks")
	revision, err := integer(contract, "revision", 0, 1, 1<<31-1)
	if c["api_version"] != json.Number("1") || contract["name"] != "decklab-execution" || err != nil || revision < 1 || tasks == nil {
		return failure("unsupported-contract", "Server does not advertise the DeckLab execution contract")
	}
	dedup, lookup, outcome := obj(tasks, "request_dedup"), obj(tasks, "request_lookup"), obj(tasks, "outcome")
	scope, values := list(dedup, "scope"), list(outcome, "values")
	invalid := failure("unsupported-contract", "Server lacks durable request lookup or typed outcomes for this operation")
	if dedup["supported"] != true || dedup["persistent"] != true || dedup["parameter"] != "request_id" ||
		len(scope) != 2 || scope[0] != "actor" || scope[1] != "request_id" ||
		lookup["supported"] != true || lookup["endpoint"] != "/api/task" || lookup["parameter"] != "request_id" ||
		outcome["field"] != "outcome" || outcome["independent_of_state"] != true ||
		list(dedup, "kinds") == nil || kind != "" && !slices.Contains(list(dedup, "kinds"), any(kind)) {
		return invalid
	}
	for _, value := range values {
		if _, ok := value.(string); !ok {
			return invalid
		}
	}
	for _, value := range []string{"not-issued", "issued", "acknowledged", "observed", "verified", "unknown"} {
		if !slices.Contains(values, any(value)) {
			return invalid
		}
	}
	return nil
}

func (s *Session) Original(ctx context.Context, a Attachment, request string) (Object, error) {
	if !requestID.MatchString(request) {
		return nil, errors.New(invalidRequest)
	}
	reply, err := s.Get(ctx, a, "/api/task", Object{"request_id": request, "lookup_actor": s.actor})
	if err != nil {
		return nil, err
	}
	if _, err = readReceipt(reply, request); err != nil {
		return nil, failure("invalid-task-receipt", err.Error())
	}
	return reply, nil
}

func unconfirmed(request, id string, cause error) error {
	info := Object{"code": "submission-unconfirmed", "request_id": request, "outcome": "unknown"}
	if id != "" {
		info["task_id"] = id
	}
	return &Failure{Message: fmt.Sprintf("Request %s is unconfirmed: %v; query the original request before any new submission", request, cause), Detail: info, Attempted: true}
}

// Submit never dispatches twice. Reconcile transport failure only by looking
// up the original, actor-scoped identifier. Never invent an ID during recovery.
func (s *Session) Submit(ctx context.Context, a Attachment, kind, request string, fields Object) (Object, error) {
	return s.submit(ctx, a, kind, request, fields, false)
}

// Local multi-command cases may use the old per-command contract when the
// advertised capability is absent. An explicit session never downgrades.
// Choose before the only POST, never as a retry.
func (s *Session) submit(ctx context.Context, a Attachment, kind, request string, fields Object, preferSession bool) (Object, error) {
	if !requestID.MatchString(request) {
		return nil, errors.New(invalidRequest)
	}
	caps, f := s.read(ctx, "/api/capabilities", nil)
	if f != nil {
		return nil, f
	}
	if err := ValidateContract(caps, kind); err != nil {
		return nil, err
	}
	channel := str(s.proof, "channel")
	if channel != "" {
		if kind != channel+"-command" {
			return nil, failure("invalid-argument", "This channel lease only covers commands on the reserved transport")
		}
		if err := channelContract(caps, channel); err != nil {
			return nil, err
		}
	}
	if fields["resolve_flash_target"] == true && obj(caps, "flashing")["download_target_resolution_field"] != "resolve_flash_target" {
		return nil, failure("unsupported-contract", "Server does not advertise verified USB download target resolution")
	}
	if fields["new_session"] == true && (kind != "ssh-connect" || obj(caps, "tasks")["ssh_new_session_parameter"] != "new_session") {
		return nil, failure("unsupported-contract", "Server does not advertise independent SSH terminals")
	}
	if _, selected := fields["login_os"]; selected && (kind != "identify" || a.Connection == "" || obj(caps, "tasks")["identify_login_os_parameter"] != "login_os") {
		return nil, failure("unsupported-contract", "Server does not advertise per-request serial login selection on this connection")
	}
	p := Object{}
	for k, v := range fields {
		p[k] = v
	}
	if fields["command_session"] == true || preferSession {
		session := obj(obj(caps, "tasks"), "command_session")
		if session["version"] == json.Number("1") && session["scope"] == "execution_lease" &&
			session["parameter"] == "command_session" && slices.Contains(list(session, "kinds"), any(kind)) {
			p["command_session"] = true
		} else if fields["command_session"] == true {
			return nil, failure("unsupported-contract", "This workstation does not advertise command sessions for this channel")
		}
	}
	p["kind"], p["request_id"] = kind, request
	reply, err := s.Post(ctx, a, "/api/task-start", p)
	if err != nil {
		if !errors.As(err, &f) || f.Rejected || !f.Attempted || f.Status >= 300 && f.Status < 400 {
			return nil, err
		}
		reply, err = s.Original(ctx, a, request)
		if err != nil {
			return nil, unconfirmed(request, "", err)
		}
	}
	r, err := readReceipt(reply, request)
	if err != nil {
		return nil, unconfirmed(request, str(obj(reply, "task"), "id"), err)
	}
	if !optional(r.task, "kind", kind) && !(kind == "board-test" && fields["source"] == "titanx" && r.task["kind"] == "team-plan") {
		return nil, unconfirmed(request, r.id, errReceipt)
	}
	if _, selected := fields["login_os"]; selected && (r.task["kind"] != kind || !matchedAttachment(r.task, a)) {
		return nil, unconfirmed(request, r.id, errReceipt)
	}
	// A lost reply can resolve to an older request on the same channel.
	// Match the original generation before accepting a sibling's receipt.
	if channel != "" && (r.task["lease_channel"] != channel || r.task["lease_generation"] != s.proof["generation"] ||
		!matchedAttachment(r.task, a) || r.task["kind"] != kind) {
		return nil, unconfirmed(request, r.id, errReceipt)
	}
	if p["command_session"] == true {
		index, valid := number64(r.task, "command_index")
		if !valid || index < 1 || !receiptID.MatchString(str(r.task, "command_session_id")) ||
			!receiptID.MatchString(r.id) || r.id == r.task["command_session_id"] || r.task["kind"] != kind || !matchedAttachment(r.task, a) {
			return nil, unconfirmed(request, r.id, errReceipt)
		}
	}
	return reply, nil
}
