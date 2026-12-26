//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationvisual"
)

func visualError(status int, message string) error {
	return &stationvisual.Error{Status: status, Message: message}
}

func (s *Server) visualBoard(ctx context.Context, p principal, params object) (object, error) {
	key, conn := str(params, "key"), str(params, "connection_id")
	if key == "" || conn == "" || len([]rune(key)) > 256 || len([]rune(conn)) > 80 {
		return nil, visualError(400, "请选择在线板卡及当前连接")
	}
	target := stationagent.Board{Key: key, ConnectionID: conn}
	if !p.owner && !p.allMaintainer() && !(p.member != nil && p.managesCases()) {
		if p.grant == nil || p.grant.Scope != "device" || p.grant.Serial == "" {
			return nil, visualError(403, "需要板卡设备授权")
		}
		target.Serial = p.grant.Serial
	}
	target.Request = func(ctx context.Context, path string, d object, post bool) (object, error) {
		return s.cfg.Backend.agentCall(ctx, path, d, post, nil)
	}
	row, e := target.Selected(ctx)
	if e != nil {
		return nil, e
	}
	if str(row, "serial") == "" || has(params, "serial") && params["serial"] != row["serial"] {
		return nil, visualError(409, "板卡身份或当前连接已变化")
	}
	info, _ := row["info"].(object)
	return object{"key": key, "connection_id": conn, "serial": row["serial"], "label": row["label"], "hostname": row["hostname"], "model": info["model"]}, nil
}

// Keep the original authenticated request available for grant revalidation,
// but never retain the POST body or any caller-selected routing headers.
func (s *Server) visualBind(r *http.Request, p principal, board object) stationvisual.Bind {
	original := r.Clone(context.WithoutCancel(r.Context()))
	original.Body, original.GetBody = nil, nil
	return func(ctx context.Context) (*stationvisual.Backend, error) {
		denied := visualError(403, "板卡授权已过期或撤销")
		if !s.agentCurrent(ctx, original, p) {
			return nil, denied
		}
		current, e := s.visualBoard(ctx, p, board)
		if e != nil {
			return nil, e
		}
		if current["serial"] != board["serial"] {
			return nil, visualError(409, "板卡身份或当前连接已变化")
		}
		b := &stationvisual.Backend{}
		var g stationaccess.Grant
		if p.owner || p.member != nil && p.managesCases() {
			ttl := int64(7200)
			token, grant, e := s.cfg.Store.Issue(ctx, stationaccess.GrantRequest{Scope: "device", Serial: str(board, "serial"), TTL: &ttl})
			if e != nil {
				return nil, visualError(503, "无法建立临时图形授权")
			}
			g = grant
			b.Check = func(ctx context.Context) error {
				valid, e := s.cfg.Store.Lookup(ctx, token, "mcp", s.cfg.Allowed)
				if p.member != nil && !s.agentCurrent(ctx, original, p) || e != nil || valid.Actor != g.Actor || valid.Generation != g.Generation || valid.Serial != g.Serial {
					return denied
				}
				return nil
			}
			b.Revoke = func(ctx context.Context) error {
				session := assistantDesktop{server: s, grant: &g}
				if session.revoke(ctx) {
					return nil
				}
				return visualError(503, "临时授权回收待核对")
			}
		} else {
			if !p.allMaintainer() && (p.grant == nil || p.grant.Serial != board["serial"] || p.grant.Scope != "device") {
				return nil, denied
			}
			g = *p.grant
			// Keep the original grant for revocation checks. Only the local
			// operation is pinned to the live board selected above.
			g.Serial = str(board, "serial")
			b.Check = func(ctx context.Context) error {
				if !s.agentCurrent(ctx, original, p) {
					return denied
				}
				return nil
			}
		}
		b.Actor = g.Actor
		b.Request = func(ctx context.Context, path string, args object, post bool) (object, error) {
			limit := 15 * time.Second
			if args["initial_setup"] == true || args["system_login"] == true {
				limit = 40 * time.Second
			}
			if path == "/api/desktop/reserved-initial-user" {
				if !p.managesCases() {
					return nil, denied
				}
				limit = 75 * time.Second
			}
			ctx, cancel := context.WithTimeout(ctx, limit)
			defer cancel()
			headers := http.Header{}
			headers.Set("X-DeckLab-Actor", g.Actor)
			headers.Set("X-DeckLab-Grant-Generation", strconv.FormatInt(g.Generation, 10))
			headers.Set("X-DeckLab-Owner", "0")
			// The collector uses X-DeckLab-Connection as a restricted share scope.
			// Only the private reserved routes require it in addition to the payload.
			if strings.HasPrefix(path, "/api/desktop/reserved-") {
				headers.Set("X-DeckLab-Connection", str(board, "connection_id"))
				if p.managesCases() {
					if path == "/api/desktop/reserved-open" && args["initial_setup"] == true {
						headers.Set("X-DeckLab-Initial-User", str(args, "initial_run_id"))
					} else if path == "/api/desktop/reserved-initial-user" {
						headers.Set("X-DeckLab-Initial-User", str(args, "run_id"))
					}
				}
				if path == "/api/desktop/reserved-open" && args["auto_usb"] == true && p.managesCases() {
					headers.Set("X-DeckLab-Desktop-Maintainer", "1")
				}
			}
			data := maps.Clone(args)
			if data == nil {
				data = object{}
			}
			data["key"], data["serial"], data["connection_id"] = board["key"], g.Serial, board["connection_id"]
			result, e := s.cfg.Backend.agentCall(ctx, path, data, post, headers)
			if e != nil {
				return result, stationvisual.SafeError(e)
			}
			if e = b.Check(ctx); e != nil {
				return nil, e
			}
			return result, nil
		}
		return b, nil
	}
}

// Registered suites verify model image/tool support before claiming a
// board. An ad-hoc scheduler can issue its own check_board_visual_agent.
func (s *Server) visualModel(probe bool) stationvisual.LoadModel {
	return func(ctx context.Context) (*stationvisual.Model, error) {
		if stationagent.RunnerPath(s.cfg.Agent.Root) == "" {
			return nil, visualError(503, "缺少图形用例执行器，请使用完整安装包")
		}
		m, e := stationagent.ModelConfig(s.cfg.Agent.Base, s.cfg.Agent.Root)
		if e != nil {
			return nil, e
		}
		if probe {
			if e = m.Ready(ctx); e != nil {
				return nil, e
			}
		}
		return &stationvisual.Model{Name: m.Name, Run: m.RunVisual}, nil
	}
}
