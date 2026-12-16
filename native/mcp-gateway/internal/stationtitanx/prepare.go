//go:build decklab_registry_slice

package stationtitanx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcases"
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
	state, e := load(s.stateFor(cfg))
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
	if personal(cfg) {
		token, err := s.personalGrant(ctx, grants, str(cfg["node_id"]), slots, state)
		if err != nil {
			return false, err
		}
		return writeEdge(cfg, mqtt, slots, nil, token, origin, path)
	}
	if prior, err := load(s.personalState()); err != nil {
		return false, err
	} else if prior != nil {
		if prior["station_token"] != "" || len(obj(prior["slots"])) != 0 {
			return false, invalidState
		}
		if err = os.Remove(s.personalState()); err != nil {
			return false, err
		}
	}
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
	return writeEdge(cfg, mqtt, slots, tokens, "", origin, path)
}

// RevokeWorker is called under the configuration lock, before the owner
// removes the override. A failed revocation must not lose the grant handle.
func (s Station) RevokeWorker(ctx context.Context, grants *stationaccess.Store, node string) error {
	state, e := load(s.personalState())
	if e != nil {
		return e
	}
	_, e = s.personalGrant(ctx, grants, node, object{}, state)
	return e
}

// WorkerProfile contains only the currently provisioned, active personal
// slots. Revision also changes when either credential is replaced.
type WorkerProfile struct {
	Node, Origin, Revision string
	Devices                map[string]string // serial -> node:slot
}

// Match the actual local grant, never a maintainer's display name.
func (s Station) WorkerProfile(ctx context.Context, grants *stationaccess.Store, actor string) *WorkerProfile {
	if grants == nil || actor == "" {
		return nil
	}
	cfg, _, err := s.Read()
	if err != nil || !personal(cfg) {
		return nil
	}
	site, err := stationcases.NewPersonal(str(cfg["api_url"]), str(cfg["mcp_token"]))
	if err != nil {
		return nil
	}
	state, err := load(s.personalState())
	if err != nil || state == nil || state["node_id"] != cfg["node_id"] {
		return nil
	}
	slots, applied, err := current(cfg, state)
	if err != nil {
		return nil
	}
	g, err := grants.Lookup(ctx, str(state["station_token"]), "", nil)
	if err != nil || g.Actor != actor || g.Scope != "all" || g.Role != "maintainer" || g.Issuer != "" || g.Serial != "" || g.Fleet != nil {
		return nil
	}
	profile := &WorkerProfile{Node: str(cfg["node_id"]), Origin: site.Fingerprint(), Revision: revision(cfg), Devices: map[string]string{}}
	for k, sn := range active(cfg, slots) {
		if applied[k] == sn {
			profile.Devices[str(sn)] = code(cfg, k)
		}
	}
	return profile
}

func (s Station) PersonalWorker(ctx context.Context, grants *stationaccess.Store, actor, serial, device, origin string) bool {
	profile := s.WorkerProfile(ctx, grants, actor)
	return profile != nil && serial != "" && device != "" && profile.Origin == origin && profile.Devices[serial] == device
}

// The personal worker is a local workstation component. It shares one grant
// across slots. Configured serials still decide which boards it can advertise.
// A revoked grant stays revoked until the owner disconnects the worker.
func (s Station) personalGrant(ctx context.Context, grants *stationaccess.Store, node string, slots, state object) (string, error) {
	token := str(state["station_token"])
	// After disconnect a different site can bind this PC. A non-empty
	// grant, however, must never be carried to another node.
	_, tokenField := state["station_token"].(string)
	if state != nil && (!tokenField || obj(state["slots"]) == nil || state["tokens"] != nil ||
		(token != "" && state["node_id"] != node) || (len(obj(state["slots"])) > 0) != (token != "")) {
		return "", invalidState
	}
	var issued string
	if token != "" {
		grant, err := grants.Lookup(ctx, token, "", nil)
		switch {
		case errors.Is(err, stationaccess.ErrDenied) && len(slots) == 0:
			token = ""
		case err != nil || grant.Scope != "all" || grant.Role != "maintainer" || grant.Issuer != "" || grant.Serial != "":
			return "", conflict("TitanX 工位维护者授权已撤销或不匹配，请检查授权后重新接入")
		case len(slots) == 0:
			if _, err = grants.Revoke(ctx, grant.ID, false, nil); err != nil {
				return "", err
			}
			token = ""
		}
	} else if len(slots) != 0 {
		value, grant, err := grants.Issue(ctx, stationaccess.GrantRequest{Scope: "all", Role: "maintainer", Name: "TitanX · " + node})
		if err != nil {
			return "", err
		}
		token, issued = value, grant.ID
	}
	if err := save(s.personalState(), object{"slots": slots, "node_id": node, "station_token": token}, 2<<20); err != nil {
		if issued != "" {
			_, _ = grants.Revoke(context.WithoutCancel(ctx), issued, false, nil)
		}
		return "", err
	}
	return token, nil
}

func writeEdge(cfg, mqtt, slots, tokens object, stationToken, origin, path string) (bool, error) {
	content := edgeConfig(cfg, mqtt, slots, tokens, stationToken, origin)
	return len(content) > 0, stationowner.ReplacePrivate(path, content, nil)
}

// Edge requires YAML integer keys and quoted data. JSON strings and compact
// flow collections keep all free-form inputs out of YAML syntax.
func edgeConfig(cfg, mqtt, slots, tokens object, stationToken, origin string) []byte {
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
	fields := []string{"slots", "slot_tokens", "remote_uart_com"}
	if personal(cfg) {
		fmt.Fprintf(&w, "backend: decklab-personal\nagent_key: %s\n", encode(cfg["agent_key"]))
		fields = fields[:1]
	} else {
		w.WriteString("backend: decklab\n")
	}
	fmt.Fprintf(&w, "node: %s\nmqtt: %s\ndts: {topic_prefix: dts}\nslots: %s\ndecklab:\n  base_url: %s\n", encode(object{"id": cfg["node_id"], "name": cfg["node_id"]}), encode(mqtt), encode(devices), encode(origin))
	if personal(cfg) {
		fmt.Fprintf(&w, "  station_token: %s\n", encode(stationToken))
		// Pin the outgoing desktop relay to the configured platform. No
		// API token or remote-selected destination is needed by the worker.
		if site, err := url.Parse(str(cfg["api_url"])); err == nil && site.Scheme == "https" && site.Host != "" && site.User == nil {
			relay := url.URL{Scheme: "wss", Host: site.Host, Path: "/ws/vnc-relay"}
			fmt.Fprintf(&w, "  desktop_relay: %s\n", encode(relay.String()))
		}
	}
	for _, field := range fields {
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
