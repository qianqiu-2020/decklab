package stationcli

import (
	"context"
	"encoding/json"
	"errors"

	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/strictjson"
)

var channelCommands = map[string]string{
	"channels": "list_channels", "channel-open": "open_channel", "channel-call": "call_channel",
	"channel-renew": "renew_channel", "channel-close": "close_channel", "channel-request": "get_channel_request",
}

func (c *invocation) channel(ctx context.Context, api *stationapi.Session, name string) (fields, error) {
	o := c.options
	if o.has("device") && c.action != "channels" && c.action != "channel-open" {
		return nil, errors.New("Use --device only for channels or channel-open. Later calls use the original session or request ID")
	}
	args := o.values("device", "serial", "connection_id", "channel", "revision", "generation", "session_id", "request_id", "operation")
	if o.has("ttl") {
		args["ttl"] = json.Number(o["ttl"])
	}
	if o.has("params") {
		v, err := strictjson.Decode([]byte(o["params"]))
		params, ok := v.(fields)
		if err != nil || !ok {
			return nil, errors.New("--params must be one JSON object without duplicate keys")
		}
		args["params"] = params
	}
	return api.Channel(ctx, name, args)
}
