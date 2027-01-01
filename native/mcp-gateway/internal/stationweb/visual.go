//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationvisual"
)

func (s *Server) visualService() *stationvisual.Service {
	s.visual.Init(s.cfg.Agent.Base, s.cfg.Agent.Root, s.cfg.Agent.link != nil)
	return &s.visual
}
func (s *Server) visualArchive(runID string) (string, object, error) {
	return s.visualService().Archive(runID)
}
func (s *Server) visualScreenshot(runID, caseID, principal, serial, before string) ([]byte, error) {
	return s.visualService().Screenshot(runID, caseID, principal, serial, before)
}

func visualParams(r *http.Request) (object, error) {
	if r.Method == http.MethodPost {
		limit := agentLimit(r.URL.Path)
		if r.URL.Path == "/api/visual-case-run" {
			limit = 4096
		}
		raw, e := readBody(r, limit)
		if e != nil || !mediaJSON(r) {
			return nil, visualError(400, "图形用例请求无效")
		}
		d, e := decode(raw)
		if e != nil {
			return nil, visualError(400, "图形用例请求无效")
		}
		return d, nil
	}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return nil, visualError(400, "图形用例查询无效")
	}
	data := object{}
	for k, v := range q {
		if len(v) != 1 {
			return nil, visualError(400, "图形用例查询无效")
		}
		data[k] = v[0]
	}
	return data, nil
}

func (s *Server) visualRoute(w http.ResponseWriter, r *http.Request, p principal) {
	if !p.managesCases() && (p.grant == nil || p.grant.Scope != "device") {
		failure(w, 403, "需要主访问凭证或板卡设备授权", "")
		return
	}
	params, e := visualParams(r)
	if e != nil || !p.allows(r.Method, r.URL.Path, params) {
		if e != nil {
			failure(w, 400, e.Error(), "")
		} else {
			failure(w, 403, "当前分享权限不包含此操作", "collaboration-permission-required")
		}
		return
	}
	result, png, status, e := s.visualCall(r, p, params)
	if !s.agentCurrent(r.Context(), r, p) {
		failure(w, 403, "授权已过期或撤销", "")
		return
	}
	if e != nil {
		issue := stationvisual.SafeError(e)
		failure(w, issue.Status, issue.Message, issue.Code)
		return
	}
	if status == 0 {
		s.agentProxy(w, r, p)
		return
	}
	if png != nil {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", strconv.Itoa(len(png)))
		w.WriteHeader(200)
		_, _ = w.Write(png)
		return
	}
	reply(w, status, result)
}

func (s *Server) visualCall(r *http.Request, p principal, d object) (object, []byte, int, error) {
	ctx := r.Context()
	write := r.Method == http.MethodPost
	actor, reader, serial, readSerial := "web", "web", "", ""
	manager := p.managesCases()
	if p.member != nil && manager {
		actor = "collaborator/" + p.member.ID
	} else if p.grant != nil {
		actor, reader, serial = p.grant.Actor, p.grant.Actor, p.grant.Serial
		// Registered runs are shared within the grant's board scope. An
		// ad-hoc turn below still requires the exact actor and serial.
		if p.boardMaintainer() {
			reader, readSerial = "web", serial
		}
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/")
	service := s.visualService()
	var data object
	var pixels []byte
	var e error
	switch path {
	case "visual-case-catalog":
		data, e = service.PlanCatalogue(manager && r.URL.Query().Get("template") == "debian-release")
		if !manager && e == nil {
			data["can_edit"] = false
			delete(data, "release_selection")
			delete(data, "debian_release_layers")
			delete(data, "debian_release_full")
		} else if e == nil {
			data["debian_release_image"] = data["debian_release_template"] == true
			data["debian_release_after_flash"] = data["debian_release_template"] == true
			data["desktop_usb_supported"] = true
			data["session_handoff_supported"] = true
			data["local_login_sequence_supported"] = true
			data["initial_user_supported"] = stationvisual.InitialUserSupported
			if stationvisual.InitialUserSupported {
				data["test_user"] = stationvisual.TestUser
			}
		}
	case "visual-case-definition":
		if !manager {
			return nil, nil, 403, visualError(403, "管理图形用例需要主访问身份或板卡维护权限")
		}
		switch d["action"] {
		case "save":
			data, e = service.SaveCase(d)
		case "draft":
			model, err := stationagent.ModelConfig(s.cfg.Agent.Base, s.cfg.Agent.Root)
			if err != nil {
				return nil, nil, 503, err
			}
			data, e = stationvisual.Draft(ctx, d, model.Name, model.Request)
		default:
			return nil, nil, 400, visualError(400, "未知的图形用例操作")
		}
	case "visual-login-account":
		if !manager && (write || !p.boardMaintainer()) {
			return nil, nil, 403, visualError(403, "设置专用登录账号需要主访问身份或板卡维护权限")
		}
		board, err := s.visualBoard(ctx, p, d)
		if err != nil {
			return nil, nil, 409, err
		}
		_, lookup := d["initial_user_run_id"]
		_, recoverInitial := d["initial_setup_boot_id"]
		requestedBoot := str(d, "initial_setup_boot_id")
		if recoverInitial && (lookup || write || !manager || !stationvisual.InitialUserSupported) {
			return nil, nil, 403, visualError(403, "无权核对本板建号请求")
		}
		initialID := str(d, "initial_user_run_id")
		if lookup && (write || !manager || initialID == "") {
			return nil, nil, 400, visualError(400, "请使用原建号运行编号核对登录条件")
		}
		if !write {
			d = nil
		}
		serial := str(board, "serial")
		if write || !manager {
			data, e = service.Account(serial, manager, d)
			break
		}
		data = stationvisual.TestAccount(serial)
		if !recoverInitial && !lookup {
			if saved, err := service.Account(serial, true, nil); err == nil && saved["password_saved"] == true {
				data["saved_account"] = saved
			}
		}
		if lookup {
			// Keep archived runs bound to their original configured user.
			if _, err := service.InitialUserBoot(board, initialID, str(data, "revision")); err != nil {
				data, e = service.Account(serial, true, nil)
			}
		}
		if e == nil {
			data["can_start_login"] = data["password_saved"] == true && (actor == "web" || data["allow_mcp"] == true)
			data["can_start_initial_user"] = stationvisual.InitialUserSupported && !lookup && data["can_start_login"] == true
			if recoverInitial {
				prior, err := service.InitialRun(str(board, "serial"), requestedBoot)
				if err != nil {
					return nil, nil, 409, err
				}
				data["initial_setup_boot_id"] = requestedBoot
				data["initial_setup_run_id"] = prior
				if prior != "" {
					data["can_start_initial_user"] = false
				}
			}
			if lookup {
				if !stationvisual.InitialUserSupported || data["can_start_login"] != true {
					return nil, nil, 403, visualError(403, "未授权使用本板的专用账号登录")
				}
				boot, err := service.InitialUserBoot(board, initialID, str(data, "revision"))
				if err != nil {
					return nil, nil, 409, err
				}
				data["initial_user_run_id"], data["initial_user_boot_id"] = initialID, boot
			}
		}
	case "visual-case-screenshot":
		pixels, e = service.Screenshot(str(d, "run_id"), str(d, "case_id"), reader, readSerial, str(d, "before"))
	case "visual-case-run":
		if write {
			if d["stage"] == "initial-user" {
				if !manager || !stationvisual.InitialUserSupported {
					return nil, nil, 403, visualError(403, "请使用支持首次建号的工位和本板维护授权")
				}
				// HTTP omits the MCP transport label. Verify it when present,
				// then pass only the authenticated identity to the runner.
				if has(d, "actor") {
					if p.owner && d["actor"] != "web" || !p.owner && d["actor"] != "decklab-mcp" {
						return nil, nil, 403, visualError(403, "请核对本板建号授权")
					}
					delete(d, "actor")
				}
			}
			board, err := s.visualBoard(ctx, p, d)
			if err != nil {
				return nil, nil, 409, err
			}
			load := func(id int64) (object, error) {
				if !manager || !s.agentCurrent(ctx, r, p) {
					return nil, visualError(403, "用例授权已过期或撤销")
				}
				c := invocation{principal: p, name: "team-test-cases", headers: http.Header{}}
				c.deriveHeaders(r)
				query := object{
					"view": "detail", "id": id, "key": board["key"], "connection_id": board["connection_id"], "serial": board["serial"],
				}
				if has(d, "case_code") {
					query["case_code"] = d["case_code"]
				}
				detail, err := s.cfg.Backend.agentCall(ctx, "/api/team-test-cases", query, false, c.headers)
				if !s.agentCurrent(ctx, r, p) {
					return nil, visualError(403, "用例授权已过期或撤销")
				}
				return detail, err
			}
			caller := stationvisual.Caller{Principal: actor, CaseMaintainer: manager}
			if link, ok := stationcases.PlanSetup(ctx); ok {
				caller.Setup = &link
			}
			if link, ok := stationcases.PlanLogin(ctx); ok {
				caller.Sequence = &link
			}
			data, e = service.StartWithTeam(d, caller, board, s.visualBind(r, p, board), s.visualModel(true), load)
			return data, nil, 202, e
		}
		if has(d, "serial") {
			if !p.owner && (str(d, "serial") == "" || p.grant != nil && !p.allMaintainer() && d["serial"] != serial) {
				return nil, nil, 403, visualError(403, "只能查看授权板卡的图形执行记录")
			}
			data, e = service.History(str(d, "serial"), str(d, "before"))
			// Only the private Agent can tell an active run from a
			// leftover receipt. Recheck the same authorized page there.
			if e == nil && s.cfg.Agent.link != nil {
				runs, _ := data["runs"].([]object)
				for _, row := range runs {
					if row["state"] == "running" {
						return nil, nil, 0, nil
					}
				}
			}
		} else {
			data, e = service.Status(str(d, "run_id"), reader, readSerial)
			if e == nil && s.cfg.Agent.link != nil && data["state"] == "running" {
				return nil, nil, 0, nil
			}
		}
	case "visual-case-replay":
		var store *stationagent.Chats
		if d["recorded"] != "1" {
			if s.cfg.Agent.link != nil {
				run, err := service.Status(str(d, "run_id"), "web", serial)
				if err != nil {
					return nil, nil, 404, err
				}
				if run["state"] == "running" {
					return nil, nil, 0, nil
				}
			}
			store, e = stationagent.OpenChats(ctx, s.cfg.Agent.Base)
			if e != nil {
				return nil, nil, 503, e
			}
			defer store.Close()
		}
		data, pixels, e = service.Replay(ctx, store, serial, d)
	case "board-visual-test":
		if p.owner || p.grant == nil {
			return nil, nil, 403, visualError(403, "需要原图形测试的板卡设备授权")
		}
		if write {
			board, err := s.visualBoard(ctx, p, d)
			if err != nil {
				return nil, nil, 409, err
			}
			result, status, err := service.AdHoc(ctx, d, board, s.visualBind(r, p, board), s.visualModel(false))
			return result, nil, status, err
		}
		if p.allMaintainer() {
			serial = str(d, "serial")
			if serial == "" {
				return nil, nil, 400, visualError(400, "请提供原图形测试的板号 serial")
			}
		}
		store, err := stationagent.OpenChats(ctx, s.cfg.Agent.Base)
		if err != nil {
			return nil, nil, 503, err
		}
		defer store.Close()
		data, pixels, e = stationvisual.BoardReplay(ctx, store, serial, actor, d)
	default:
		return nil, nil, 404, visualError(404, "not found")
	}
	return data, pixels, 200, e
}

func (s *Server) visualTool(ctx context.Context, r *http.Request, p principal, board object, turnID, name string, args object) (object, error) {
	if !p.owner || !s.agentCurrent(ctx, r, p) || str(board, "serial") == "" {
		return nil, visualError(403, "图形用例需要主访问凭证及指定板卡")
	}
	service := s.visualService()
	var data object
	var e error
	switch name {
	case "list_visual_cases":
		catalog, e := service.Catalogue()
		if e != nil {
			return nil, stationvisual.SafeError(e)
		}
		list, _ := catalog["cases"].([]object)
		entries := []object{}
		for _, c := range list {
			if c["team_only"] == true {
				continue
			}
			entries = append(entries, object{"id": c["id"], "title": c["title"], "session": c["session"], "requirement": c["requirement"]})
		}
		return object{"revision": catalog["revision"], "cases": entries}, nil
	case "start_visual_case_run":
		data, e = service.Start(stationvisual.AgentRequest(turnID, args), "web", board, true, s.visualBind(r, p, board), s.visualModel(true))
	case "get_visual_case_run":
		data, e = service.Status(str(args, "run_id"), "web", str(board, "serial"))
	default:
		return nil, visualError(400, "未知的图形用例操作")
	}
	if e != nil {
		return nil, stationvisual.SafeError(e)
	}
	summary := object{}
	for _, k := range []string{"run_id", "title", "state", "results", "error"} {
		if has(data, k) {
			summary[k] = data[k]
		}
	}
	return summary, nil
}
