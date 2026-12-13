//go:build decklab_registry_slice

package stationtitanx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationowner"
)

func (s Station) discover(ctx context.Context) (object, error) {
	rows, e := s.Devices(ctx)
	if e != nil {
		return nil, ErrPending
	}
	var board object
	for _, r := range rows {
		if r["alive"] == true {
			if board != nil {
				return nil, conflict("多块板卡在线，请明确分配 TitanX 槽位")
			}
			board = r
		}
	}
	if !confirmed(board) {
		return nil, ErrPending
	}
	return object{"1": board["serial"]}, nil
}
func (s Station) Prepare(ctx context.Context, cfg object, origin string, grants *stationaccess.Store, path string) (bool, error) {
	u, e := url.Parse(origin)
	if e != nil || (u.Scheme != "http" && u.Scheme != "https") || !net.ParseIP(u.Hostname()).IsLoopback() || u.Path != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false, bad("工位执行器需要回环地址")
	}
	mqtt, e := connection(cfg)
	if e != nil {
		return false, e
	}
	lock, e := s.lock(ctx)
	if e != nil {
		return false, e
	}
	defer lock.Close()
	settings, _, e := s.Read()
	if e != nil || revision(cfg) != revision(settings) {
		return false, changed
	}
	state, e := load(s.state())
	if e != nil {
		return false, e
	}
	slots, applied, e := current(cfg, state)
	if e != nil {
		return false, e
	}
	if len(slots) == 0 {
		slots, e = s.discover(ctx)
		if e != nil {
			return false, e
		}
		if e = validSlots(cfg, slots); e != nil {
			return false, e
		}
	}
	slots = active(cfg, slots)
	tokens := obj(state["tokens"])
	if state == nil {
		tokens = object{}
	}
	if tokens == nil {
		return false, invalidState
	}
	// A revoked or misdirected grant requires a human authorization decision.
	// Never replace it silently with a new one for the same board.
	removed := map[string]string{}
	for sn, v := range tokens {
		grant, err := grants.Lookup(ctx, str(v), "", nil)
		if errors.Is(err, stationaccess.ErrDenied) && !contains(slots, sn) {
			removed[sn] = ""
			continue
		}
		if err != nil || grant.Scope != "device" || grant.Serial != sn || grant.Issuer != "" {
			return false, conflict("TitanX 板卡授权已撤销或板号不符，请先核对原授权")
		}
		if !contains(slots, sn) {
			removed[sn] = grant.ID
		}
	}
	persist := func(current object) error { return save(s.state(), object{"slots": current, "tokens": tokens}, 2<<20) }
	for _, key := range ordered(slots) {
		sn := str(slots[key])
		if tokens[sn] != nil {
			continue
		}
		token, grant, err := grants.Issue(ctx, stationaccess.GrantRequest{Scope: "device", Serial: sn})
		if err != nil {
			return false, err
		}
		tokens[sn] = token
		if e = persist(applied); e != nil {
			_, _ = grants.Revoke(context.WithoutCancel(ctx), grant.ID, false, nil)
			return false, e
		}
	}
	for sn, id := range removed {
		if id != "" {
			if _, e = grants.Revoke(ctx, id, false, nil); e != nil {
				return false, e
			}
		}
		delete(tokens, sn)
	}
	if e = persist(slots); e != nil {
		return false, e
	}
	content := edgeConfig(cfg, mqtt, slots, tokens, origin)
	return len(content) > 0, stationowner.ReplacePrivate(path, content, nil)
}

// Edge requires YAML integer keys and quoted data. JSON strings and compact
// flow collections keep all free-form inputs out of YAML syntax.
func edgeConfig(cfg, mqtt, slots, tokens object, origin string) []byte {
	if len(slots) == 0 {
		return nil
	}
	keys := ordered(slots)
	devices := []object{}
	for _, k := range keys {
		devices = append(devices, object{"id": intKey(k)})
	}
	encode := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	var w strings.Builder
	fmt.Fprintf(&w, "backend: decklab\nnode: %s\nmqtt: %s\ndts: {topic_prefix: dts}\nslots: %s\ndecklab:\n  base_url: %s\n", encode(object{"id": cfg["node_id"], "name": cfg["node_id"]}), encode(mqtt), encode(devices), encode(origin))
	for _, field := range []string{"slots", "slot_tokens", "remote_uart_com"} {
		fmt.Fprintf(&w, "  %s:\n", field)
		for _, k := range keys {
			value := slots[k]
			switch field {
			case "slot_tokens":
				value = tokens[str(value)]
			case "remote_uart_com":
				value = com(cfg, k)
			}
			fmt.Fprintf(&w, "    %s: %s\n", k, encode(value))
		}
	}
	return []byte(w.String())
}
