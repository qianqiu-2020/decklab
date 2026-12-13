package stationapi

import (
	"context"
	"errors"
	"fmt"
	"regexp"
)

const agentPath = "/api/device-agent"

var agentIdentifier = regexp.MustCompile("^[0-9a-f]{32}$")

func AgentTool(name string) bool {
	switch name {
	case "get_device_agent_runtime", "retry_device_agent_runtime", "check_device_agent_model", "configure_device_agent_model_endpoint", "list_device_agent_chats", "read_device_agent_chat", "read_device_agent_turn", "send_device_agent_message", "get_device_agent_frame", "diagnose_board":
		return true
	}
	return false
}
func (s *Session) Agent(ctx context.Context, name string, args Object) (Object, error) {
	if !AgentTool(name) {
		return nil, errors.New("Unknown device assistant tool")
	}
	if s.actor != "web" && name != "diagnose_board" {
		return nil, errOwner
	}
	var none Attachment
	switch name {
	case "list_device_agent_chats":
		return s.Get(ctx, none, agentPath+"/chats", Object{"before": str(args, "before"), "q": str(args, "query"), "source": str(args, "source")})
	case "read_device_agent_chat":
		return s.Get(ctx, none, agentPath+"/chats", Object{"chat_id": str(args, "chat_id"), "before": str(args, "before")})
	case "read_device_agent_turn":
		return s.Get(ctx, none, agentPath+"/chats", Object{"chat_id": str(args, "chat_id"), "turn_id": str(args, "turn_id")})
	case "get_device_agent_frame":
		return s.Get(ctx, none, agentPath+"/frame", Object{"chat_id": str(args, "chat_id"), "turn_id": str(args, "turn_id"), "frame_id": str(args, "frame_id"), "format": "json"})
	case "get_device_agent_runtime":
		return s.Get(ctx, none, agentPath, nil)
	case "retry_device_agent_runtime", "check_device_agent_model":
		path := agentPath + "/runtime"
		if name == "check_device_agent_model" {
			path = agentPath + "/check"
		}
		v, _, f := s.exchange(ctx, path, nil, Object{})
		if f != nil {
			return nil, f
		}
		return v, nil
	case "configure_device_agent_model_endpoint":
		return s.agentConfigure(ctx, args)
	}
	device, conn := str(args, "device"), str(args, "connection_id")
	if (device == "") != (conn == "") || name == "diagnose_board" && conn == "" {
		return nil, errors.New("Supply the selected device and its current connection_id together")
	}
	chat, id := str(args, "chat_id"), str(args, "request_id")
	if name == "send_device_agent_message" && (!agentIdentifier.MatchString(chat) || !agentIdentifier.MatchString(id)) {
		return nil, errors.New("Supply 32-character lowercase hexadecimal chat and request IDs")
	}
	data := Object{"key": "", "connection_id": conn, "message": str(args, "message"), "share_serial": args["share_serial"] == true}
	if device != "" {
		board, e := s.Select(ctx, device)
		if e != nil {
			return nil, e
		}
		if board.Current(args) != nil {
			return nil, errors.New(staleConnection)
		}
		data["key"] = board.Key
	}
	path := agentPath
	if name == "diagnose_board" {
		path = "/api/board-agent"
	} else {
		data["chat_id"] = chat
		data["request_id"] = id
		data["desktop"] = textOr(args, "desktop", "none")
		data["stream_answer"] = true
		for _, k := range []string{"allow_visual_cases", "allow_board_commands", "share_terminal"} {
			data[k] = args[k] == true
		}
	}
	v, _, f := s.exchange(ctx, path, nil, data)
	if f != nil && (name == "diagnose_board" || f.Rejected) {
		return nil, f
	}
	if name == "diagnose_board" || f == nil && v["chat_id"] == chat && v["turn_id"] == id {
		return v, nil
	}
	return nil, failure("device-agent-turn-unconfirmed", fmt.Sprintf("Device assistant response unconfirmed. Read chat %s, turn %s with read_device_agent_turn before starting another turn.", chat, id))
}

func (s *Session) agentConfigure(ctx context.Context, args Object) (Object, error) {
	u, previous := AgentEndpoint(str(args, "url")), AgentEndpoint(str(args, "expected_url"))
	if u == "" || previous == "" {
		return nil, errors.New("Use a valid HTTPS model URL and the saved URL from get_device_agent_runtime")
	}
	data := Object{"url": u, "expected_url": previous}
	if args["expected_revision"] != nil {
		rev := str(args, "expected_revision")
		if !agentIdentifier.MatchString(rev) {
			return nil, errors.New("Use config_revision from get_device_agent_runtime")
		}
		data["expected_revision"], data["request_id"] = rev, RandomID(16)
	}
	if args["key"] != nil {
		if data["request_id"] == nil || !AgentKey(str(args, "key")) {
			return nil, errors.New("A new model key requires a nonempty credential and the current config_revision")
		}
		data["key"] = args["key"]
	}
	v, _, f := s.exchange(ctx, agentPath+"/config", nil, data)
	if f == nil {
		return v, nil
	}
	if f.Rejected {
		return nil, f
	}
	// Never resubmit configuration. Only the readback can identify the save.
	saved, err := s.Get(ctx, Attachment{}, agentPath, nil)
	if err == nil && (data["request_id"] == nil || saved["config_revision"] == data["request_id"]) && saved["url"] == u && saved["configured"] == true {
		return saved, nil
	}
	return nil, failure("model-endpoint-unconfirmed", "Model endpoint change could not be confirmed. Read get_device_agent_runtime before trying again.")
}
