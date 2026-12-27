//go:build decklab_registry_slice

package stationweb

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationvisual"
)

func agentFail(w http.ResponseWriter, e error) {
	var f *stationagent.Error
	var v *stationvisual.Error
	switch {
	case errors.As(e, &f):
		failure(w, f.Status, f.Message, "")
	case errors.As(e, &v):
		failure(w, v.Status, v.Message, v.Code)
	default:
		failure(w, 503, "设备助手会话记录暂不可用", "")
	}
}
func (s *Server) agentHistory(r *http.Request, p principal) (object, []byte, error) {
	actor := assistant(p).id
	if actor == "" {
		return nil, nil, agentError(403, "查看设备助手会话需要主访问凭证或板卡维护权限")
	}
	if p.owner {
		actor = ""
	}
	ctx := r.Context()
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return nil, nil, agentError(400, "无效的会话查询")
	}
	for _, v := range q {
		if len(v) != 1 {
			return nil, nil, agentError(400, "无效的会话查询")
		}
	}
	c, e := stationagent.OpenChats(ctx, s.cfg.Agent.Base)
	if e != nil {
		return nil, nil, e
	}
	defer c.Close()
	before, chat, id := q.Get("before"), q.Get("chat_id"), q.Get("turn_id")
	if r.URL.Path == "/api/device-agent/chats" && !q.Has("chat_id") && !q.Has("turn_id") {
		v, e := c.List(ctx, before, q.Get("q"), q.Get("source"), actor)
		return v, nil, e
	}
	if e = stationagent.CheckID(chat); e != nil {
		return nil, nil, e
	}
	if actor != "" {
		owner, e := c.Principal(ctx, chat, "")
		if e != nil {
			return nil, nil, e
		}
		if owner != actor {
			return nil, nil, agentError(404, "会话不存在")
		}
	}
	if r.URL.Path == "/api/device-agent/frame" {
		frame := q.Get("frame_id")
		png, e := c.Frame(ctx, chat, id, frame, actor)
		var f *stationagent.Error
		if errors.As(e, &f) && f.Status == 404 && frame != "" && actor == "" {
			_, saved, err := s.visualArchive(chat)
			if err != nil {
				return nil, nil, err
			}
			entry := agentObject(agentObject(saved[id])[frame])
			if entry != nil {
				png, e = s.visualScreenshot(chat, str(entry, "case_id"), "web", "", str(entry, "before"))
			}
		}
		if e != nil {
			return nil, nil, e
		}
		if q.Get("format") == "json" {
			return object{"chat_id": chat, "turn_id": id, "frame_id": frame, "png_base64": base64.StdEncoding.EncodeToString(png)}, nil, nil
		}
		return nil, png, nil
	}
	// Read the suite first. A terminal state must not predate the final turn.
	state, saved, e := s.visualArchive(chat)
	if e != nil {
		return nil, nil, e
	}
	var data object
	var src string
	var turns []object
	if q.Has("turn_id") {
		var turn object
		src, turn, e = c.WithSource(ctx, chat, id, actor)
		if e != nil {
			return nil, nil, e
		}
		turns = []object{turn}
		data = object{"chat_id": chat, "turn": turn}
	} else {
		data, e = c.Detail(ctx, chat, before, actor)
		if e != nil {
			return nil, nil, e
		}
		src = str(agentObject(data["chat"]), "source")
		turns, _ = data["turns"].([]object)
	}
	if state != "" && src == "visual" {
		data["visual_run_state"] = state
		for _, turn := range turns {
			if frames := agentObject(saved[str(turn, "id")]); frames != nil {
				recorded := object{}
				for id, row := range frames {
					recorded[id] = agentObject(row)["frame"]
				}
				turn["recorded_frames"] = recorded
			}
			if state == "interrupted" && turn["state"] == "running" {
				turn["state"] = "interrupted"
			}
		}
	}
	return data, nil, nil
}
func (s *Server) agentLocal(w http.ResponseWriter, r *http.Request, p principal) {
	if one(r.URL.Path, "/api/device-agent/chats", "/api/device-agent/frame") {
		data, png, e := s.agentHistory(r, p)
		if e != nil {
			agentFail(w, e)
			return
		}
		if !s.agentCurrent(r.Context(), r, p) {
			failure(w, 403, "设备助手授权已撤销或过期", "")
			return
		}
		// As with the visual run detail, only its worker can distinguish a
		// live run from a running receipt left behind by a stopped worker.
		if s.cfg.Agent.link != nil && data["visual_run_state"] == "running" {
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
		reply(w, 200, data)
		return
	}
	d := object{}
	if r.Method == "POST" {
		raw, e := readBody(r, agentLimit(r.URL.Path))
		if e == nil {
			d, e = decode(raw)
		}
		if e != nil {
			failure(w, 400, "设备助手请求无效", "")
			return
		}
	}
	data, status, e := s.agentOperation(r, p, d)
	if e != nil {
		agentFail(w, e)
		return
	}
	if !s.agentCurrent(r.Context(), r, p) {
		failure(w, 403, "设备助手授权已撤销或过期", "")
		return
	}
	reply(w, status, data)
}
