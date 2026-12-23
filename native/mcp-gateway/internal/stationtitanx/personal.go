package stationtitanx

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationcases"
)

func personal(cfg object) bool { return cfg["mode"] == "personal" }

func personalSite(address string) string {
	return strings.TrimSuffix(strings.TrimSuffix(address, "/"), "/open/mcp")
}

// Show the PC to look up before a user creates a second token. Hosts with
// no persistent identity only get an ID once a profile is saved.
func previewPersonalNode(initial object) {
	site, err := stationcases.NewPersonal(personalSite(str(initial["api_url"])), "validate")
	if err != nil {
		return
	}
	if machine := machineIdentity(); len(machine) != 0 {
		initial["personal_node_id"] = personalID(machine, site.Fingerprint())
	}
}

// The platform binds a token to its first PC. Derive a site-specific UUID
// without sending the host identifier or depending on the two credentials.
// A host without a machine ID retains the random ID in its private config.
func personalID(machine []byte, site string) string {
	var b [16]byte
	if len(machine) == 0 {
		rand.Read(b[:])
		b[6] = b[6]&15 | 64
	} else {
		mac := hmac.New(sha256.New, machine)
		mac.Write([]byte("decklab-titanx-pc-v1/" + site))
		copy(b[:], mac.Sum(nil))
		b[6] = b[6]&15 | 128
	}
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("pc-%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func personalConfig(cfg object) error {
	if !personal(cfg) || !strings.HasPrefix(str(cfg["node_id"]), "pc-") || len(str(cfg["node_id"])) <= 3 {
		return bad("个人节点 ID 须以 pc- 开头")
	}
	if v, ok := cfg["allow_plain_mqtt"]; ok && v != true && v != false {
		return bad("请确认 MQTT 传输方式")
	}
	if strings.HasPrefix(strings.ToLower(str(cfg["broker"])), "tcp://") && cfg["allow_plain_mqtt"] != true {
		return bad("明文 MQTT 会传输节点令牌和板端命令，请使用 TLS 或确认受信任的隔离网络")
	}
	a, m := str(cfg["agent_key"]), str(cfg["mcp_token"])
	if !text(a, 4096) || strings.ContainsFunc(a, func(r rune) bool { return r < 33 || r > 126 }) || a == m || m == "" {
		return bad("请分别填写 MCP 个人密钥和本机独立的节点令牌")
	}
	if _, e := stationcases.NewPersonal(str(cfg["api_url"]), m); e != nil {
		return bad("请检查 TitanX HTTPS 地址与 MCP 个人密钥")
	}
	return nil
}

type personalAPI interface {
	PersonalDevices(context.Context) ([]object, error)
}

func (s Station) personalDevices(ctx context.Context, cfg object) ([]object, error) {
	if s.client != nil {
		return s.client.PersonalDevices(ctx)
	}
	p, e := stationcases.NewPersonal(str(cfg["api_url"]), str(cfg["mcp_token"]))
	if e != nil {
		return nil, e
	}
	return p.PersonalDevices(ctx)
}

// TitanX keeps the node's bindings after local disconnect. A user's proposed
// numbering must not move a board that the same node still reports elsewhere.
func (s Station) checkPersonalSlots(ctx context.Context, cfg, proposed object) error {
	rows, err := s.personalDevices(ctx, cfg)
	if err != nil {
		return err
	}
	prefix := code(cfg, "")
	for _, row := range rows {
		slot, sameNode := strings.CutPrefix(str(row["deviceCode"]), prefix)
		sn := str(row["boardSn"])
		if !sameNode || intKey(slot) < 1 || sn == "" || row["state"] == "unbound" {
			continue
		}
		if proposed[slot] != sn && (proposed[slot] != nil || contains(proposed, sn)) {
			return bad("TitanX 已有不同的槽位绑定，请在个人设备空间核对本机节点、板号和原槽位")
		}
	}
	return nil
}

func (s Station) inspectPersonal(ctx context.Context, cfg, slots, result object) error {
	boards, e := s.inventory(ctx)
	if e != nil {
		return e
	}
	// An empty personal-device list says nothing about the MQTT connection.
	// Keep the collector's current USB evidence separate from platform state.
	enabled := active(cfg, slots)
	local, desktop := object{}, object{}
	for _, b := range boards {
		sn := str(b["serial"])
		if contains(slots, sn) && b["desktop_access"] != nil {
			desktop[sn] = b["desktop_access"]
		}
		if !contains(enabled, sn) {
			continue
		}
		switch {
		case b["online"] != true:
			local[sn] = "disconnected"
		case b["serial_current"] == true && b["adb_current"] == true:
			local[sn] = "serial_adb"
		case b["serial_current"] == true:
			local[sn] = "serial_connected"
		case b["adb_current"] == true:
			local[sn] = "adb_verified"
		case b["adb_current"] == false:
			local[sn] = "adb_unverified"
		}
	}
	result["local_board_states"] = local
	result["desktop_access"] = desktop
	result["boards"] = boards
	result["available_boards"] = slices.DeleteFunc(slices.Clone(boards), func(b object) bool { return contains(slots, str(b["serial"])) })
	result["next_slot"] = nextPersonalSlot(slots)
	if len(enabled) == 0 {
		result["platform_state"] = "paused"
		return nil
	}
	rows, e := s.personalDevices(ctx, cfg)
	if e != nil {
		return e
	}
	states, registered, reported := object{}, []string{}, []string{}
	channels := object{}
	for _, k := range ordered(enabled) {
		sn := str(slots[k])
		for _, row := range rows {
			if row["deviceCode"] != code(cfg, k) {
				continue
			}
			if str(row["boardSn"]) == "" && (row["online"] != true || row["state"] == "unbound" || row["state"] == "offline") {
				continue
			}
			if row["boardSn"] != sn {
				return conflict("个人设备槽位与本地板号不符，请检查节点和接线")
			}
			switch {
			case row["state"] == "unbound":
				continue
			case row["online"] == false || row["state"] == "offline":
				states[sn] = "offline"
			case row["online"] == true && str(row["state"]) != "":
				states[sn] = str(row["state"])
				reported = append(reported, k)
				// Only the platform can confirm that it has a serial topic.
				// A local connection alone must not light up the remote UI.
				if hasSerial, ok := row["hasSerial"].(bool); ok {
					confirmed := []string{}
					if hasSerial {
						confirmed = append(confirmed, "uart")
					}
					list, _ := row["channels"].([]any)
					for _, name := range []string{"adb", "ssh"} {
						if slices.Contains(list, any(name)) {
							confirmed = append(confirmed, name)
						}
					}
					channels[sn] = confirmed
				}
			default:
				continue
			}
			registered = append(registered, sn)
		}
	}
	result["registered"], result["reported_slots"], result["board_states"] = registered, reported, states
	result["reported_channels"] = channels
	switch {
	case len(reported) > 0:
		result["platform_state"] = "online"
	case len(registered) == len(enabled):
		result["platform_state"] = "offline"
	default:
		result["platform_state"] = "unconfirmed"
	}
	return nil
}

func nextPersonalSlot(slots object) any {
	for i := int64(1); i <= 65535; i++ {
		if slots[number(i).String()] == nil {
			return number(i)
		}
	}
	return nil
}
