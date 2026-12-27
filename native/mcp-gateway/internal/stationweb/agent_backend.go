//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationvisual"
)

func agentError(code int, message string) *stationagent.Error {
	return &stationagent.Error{Status: code, Message: message}
}
func agentObject(v any) object         { m, _ := v.(object); return m }
func agentText(s string, n int) string { r := []rune(s); return string(r[:min(len(r), n)]) }

type assistantIdentity struct {
	id, name, serial string
	collaborator     object
}

func assistant(p principal) assistantIdentity {
	if p.owner {
		return assistantIdentity{id: "web"}
	}
	if p.member != nil && p.member.Role == "maintainer" {
		m := p.member
		return assistantIdentity{id: "collaborator/" + m.ID, name: m.Name, collaborator: object{"id": m.ID, "name": m.Name}}
	}
	if g := p.grant; g != nil && g.Role == "maintainer" && one(g.Scope, "all", "device") {
		name := agentText(strings.TrimSpace(g.Name), 64)
		if name == "" {
			name = "板卡维护 Agent"
		}
		return assistantIdentity{id: g.Actor, name: name, serial: g.Serial, collaborator: object{"id": g.ID, "name": name}}
	}
	return assistantIdentity{}
}
func (s *Server) agentBoard(r *http.Request, p principal, d object, id assistantIdentity, turnID string) *stationagent.Board {
	original := r.Clone(context.WithoutCancel(r.Context()))
	original.Body, original.GetBody = nil, nil
	b := &stationagent.Board{ListAll: id.serial == "", Key: str(d, "key"), ConnectionID: str(d, "connection_id"), Serial: id.serial, Actor: "device-agent/" + stationagent.NewID(), ShareSerial: d["share_serial"] == true, Commands: d["allow_board_commands"] == true, ShareTerminal: d["share_terminal"] == true}
	b.Check = func(ctx context.Context) error {
		if !s.agentCurrent(ctx, original, p) {
			return agentError(403, "设备助手授权已撤销或过期")
		}
		return nil
	}
	b.Request = func(ctx context.Context, path string, data object, post bool) (object, error) {
		h := http.Header{}
		if path != "/api/devices" {
			h.Set("X-DeckLab-Actor", b.Actor)
		}
		if !p.owner {
			h.Set("X-DeckLab-Owner", "0")
		}
		return s.cfg.Backend.agentCall(ctx, path, data, post, h)
	}
	b.Visual = func(ctx context.Context, name string, args object) (object, error) {
		v, e := s.visualTool(ctx, original, p, object{"key": b.Key, "connection_id": b.ConnectionID, "serial": b.Serial}, turnID, name, args)
		var f *stationvisual.Error
		if errors.As(e, &f) {
			e = agentError(f.Status, f.Message)
		}
		return v, e
	}
	return b
}

func (l *Link) agentCall(ctx context.Context, path string, data object, post bool, h http.Header) (object, error) {
	method := "GET"
	q := url.Values{}
	var raw []byte
	if post {
		method = "POST"
		fields := maps.Clone(data)
		if fields == nil {
			fields = object{}
		}
		fields["actor"] = h.Get("X-DeckLab-Actor")
		var e error
		raw, e = json.Marshal(fields)
		if e != nil {
			return nil, agentError(400, "设备助手请求无效")
		}
	} else {
		for k, v := range data {
			q.Set(k, fmt.Sprint(v))
		}
	}
	res, e := l.send(ctx, method, path, q, h, raw)
	if e != nil {
		return nil, agentError(503, "工位请求结果未确认")
	}
	defer res.Body.Close()
	v, e := readObject(res.Body, 8<<20)
	if e != nil {
		return nil, agentError(503, "工位请求结果未确认")
	}
	if res.StatusCode != 200 && res.StatusCode != 202 {
		message := str(v, "error")
		if message == "" {
			message = "设备连接已变化或服务不可用"
		}
		// Forward only the collector's failed-open cleanup receipt. Its
		// connection diagnostics and endpoint stay out of the agent trace.
		var receipt object
		if path == "/api/desktop/reserved-open" && res.StatusCode == http.StatusBadGateway && v["ok"] == false &&
			v["session"] == nil && str(data, "sid") != "" && v["closed_sid"] == data["sid"] {
			receipt = object{"closed_sid": data["sid"]}
		}
		return receipt, agentError(res.StatusCode, agentText(message, 240))
	}
	return v, nil
}

type assistantDesktop struct {
	server       *Server
	board        *stationagent.Board
	collaborator object
	token        string
	grant        *stationaccess.Grant
}

// Desktop workers have up to 25 seconds to connect. Leave time for the
// collector to close a failed connection and return its original receipt.
func desktopRequestLimit(path string) time.Duration {
	switch path {
	case "/api/desktop/open", "/api/desktop/reserved-open":
		return 40 * time.Second
	default:
		return 15 * time.Second
	}
}

func (d *assistantDesktop) request(ctx context.Context, path string, fields object, post bool) (object, error) {
	ctx, cancel := context.WithTimeout(ctx, desktopRequestLimit(path))
	defer cancel()
	b := d.board
	if e := b.Check(ctx); e != nil {
		return nil, e
	}
	if d.grant == nil {
		if path != "/api/desktop/open" || b.Serial == "" {
			return nil, agentError(403, "设备助手的图形授权已过期")
		}
		board, e := b.Selected(ctx)
		if e != nil || board == nil {
			return nil, agentError(409, "板卡连接已变化")
		}
		ttl := int64(180)
		name := ""
		if d.collaborator != nil {
			name = agentText("设备助手 · "+str(d.collaborator, "name"), 64)
		}
		token, g, e := d.server.cfg.Store.Issue(ctx, stationaccess.GrantRequest{Scope: "device", Serial: b.Serial, TTL: &ttl, Name: name})
		if e != nil {
			return nil, agentError(503, "无法创建临时图形授权")
		}
		d.grant, d.token = &g, token
	}
	g, e := d.server.cfg.Store.Lookup(ctx, d.token, "mcp", d.server.cfg.Allowed)
	if e != nil || g.ID != d.grant.ID || g.Generation != d.grant.Generation || g.Serial != b.Serial {
		return nil, agentError(403, "设备助手的图形授权已过期")
	}
	h := http.Header{}
	h.Set("X-DeckLab-Actor", g.Actor)
	h.Set("X-DeckLab-Grant-Generation", strconv.FormatInt(g.Generation, 10))
	h.Set("X-DeckLab-Owner", "0")
	if d.collaborator != nil && path == "/api/desktop/open" {
		h.Set("X-DeckLab-Collaborator", stationconfig.CompactASCII(d.collaborator))
	}
	data := maps.Clone(fields)
	if data == nil {
		data = object{}
	}
	data["key"], data["serial"], data["connection_id"] = b.Key, b.Serial, b.ConnectionID
	v, e := d.server.cfg.Backend.agentCall(ctx, path, data, post, h)
	if e == nil {
		e = b.Check(ctx)
	}
	return v, e
}
func (d *assistantDesktop) revoke(ctx context.Context) bool {
	s := d.server
	g, e := s.cfg.Store.Revoke(ctx, d.grant.ID, false, nil)
	if e == nil {
		if g.Confirmed >= g.Generation {
			return true
		}
		if res, e := s.cfg.Backend.Stop(ctx, g); e == nil {
			if ok, _ := s.cfg.Store.Confirm(ctx, g, res); ok {
				return true
			}
		}
	}
	s.notify()
	return false
}
