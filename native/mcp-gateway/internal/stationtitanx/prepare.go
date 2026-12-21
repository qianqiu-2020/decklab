//go:build decklab_registry_slice

package stationtitanx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationowner"
	"gopkg.in/yaml.v3"
)

func localOrigin(origin string) bool {
	u, e := url.Parse(origin)
	return e == nil && (u.Scheme == "http" || u.Scheme == "https") && net.ParseIP(u.Hostname()).IsLoopback() &&
		u.Path == "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

// A worker credential is issued directly here. A delegated fleet ticket is
// also recognized by IsAgent but can never identify this worker.
func workerToken(token string) bool {
	return stationaccess.IsAgent(token) && (strings.HasPrefix(token, "decklab-ag-") || strings.HasPrefix(token, "seriald-ag-"))
}

func (s Station) Prepare(ctx context.Context, cfg object, origin string, grants *stationaccess.Store, path string) (bool, error) {
	if !localOrigin(origin) {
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
	settings, e := s.Read()
	if e != nil || revision(cfg) != revision(settings) {
		return false, changed
	}
	state, e := load(s.personalState())
	if e != nil {
		return false, e
	}
	slots, _, e := current(cfg, state)
	if e != nil {
		return false, e
	}
	slots = active(cfg, slots)
	token, err := s.personalGrant(ctx, grants, str(cfg["node_id"]), slots, state)
	if err != nil {
		return false, err
	}
	content := edgeConfig(cfg, mqtt, slots, token, origin)
	return len(content) > 0, stationowner.ReplacePrivate(path, content, nil)
}

// PersonalConfig guards the process boundary, where a previous installation
// may have left a worker credential behind. Accept only the exact format we
// generate, including the slot list. No extra YAML document or legacy fields.
func PersonalConfig(path string) bool {
	raw := readRegular(path, 2<<20)
	var c struct {
		AgentKey string `yaml:"agent_key"`
		Node     struct{ ID string }
		MQTT     object
		Decklab  struct {
			BaseURL      string `yaml:"base_url"`
			StationToken string `yaml:"station_token"`
			DesktopRelay string `yaml:"desktop_relay"`
			Slots        object
		}
	}
	if !bytes.HasPrefix(raw, []byte("backend: decklab-personal\n")) || yaml.Unmarshal(raw, &c) != nil {
		return false
	}
	link := c.Decklab
	if c.MQTT == nil || !strings.HasPrefix(c.Node.ID, "pc-") || len(c.Node.ID) <= 3 || !text(c.AgentKey, 4096) ||
		!localOrigin(link.BaseURL) || !workerToken(link.StationToken) ||
		len(link.Slots) == 0 || validSlots(link.Slots) != nil {
		return false
	}
	cfg := c.MQTT
	cfg["node_id"], cfg["agent_key"] = c.Node.ID, c.AgentKey
	cfg["api_url"] = strings.Replace(link.DesktopRelay, "wss://", "https://", 1)
	mqtt, err := mqttConfig(cfg)
	return err == nil && bytes.Equal(raw, edgeConfig(cfg, mqtt, link.Slots, link.StationToken, link.BaseURL))
}

// RevokeWorker is called under the configuration lock, before the owner
// disconnects the worker. A failed revocation must not lose the grant handle.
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
	cfg, err := s.Read()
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
		case err != nil || grant.Scope != "all" || grant.Role != "maintainer" || grant.Issuer != "" || grant.Serial != "" || grant.Fleet != nil:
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

// Edge requires YAML integer keys and quoted data. JSON strings and compact
// flow collections keep all free-form inputs out of YAML syntax.
func edgeConfig(cfg, mqtt, slots object, stationToken, origin string) []byte {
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
	fmt.Fprintf(&w, "backend: decklab-personal\nagent_key: %s\n", encode(cfg["agent_key"]))
	fmt.Fprintf(&w, "node: %s\nmqtt: %s\ndts: {topic_prefix: dts}\nslots: %s\ndecklab:\n  base_url: %s\n", encode(object{"id": cfg["node_id"], "name": cfg["node_id"]}), encode(mqtt), encode(devices), encode(origin))
	fmt.Fprintf(&w, "  station_token: %s\n", encode(stationToken))
	// Pin the outgoing desktop relay to the configured platform. No
	// API token or remote-selected destination is needed by the worker.
	if site, err := url.Parse(str(cfg["api_url"])); err == nil && site.Scheme == "https" && site.Host != "" && site.User == nil {
		relay := url.URL{Scheme: "wss", Host: site.Host, Path: "/ws/vnc-relay"}
		fmt.Fprintf(&w, "  desktop_relay: %s\n", encode(relay.String()))
	}
	w.WriteString("  slots:\n")
	for _, k := range keys {
		fmt.Fprintf(&w, "    %s: %s\n", k, encode(slots[k]))
	}
	return []byte(w.String())
}
