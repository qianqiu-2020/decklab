package stationtitanx

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationusb"
	"decklab/mcp-gateway/internal/strictjson"
)

type Error = stationcases.Error

func bad(message string) error      { return &Error{Status: 400, Message: message} }
func conflict(message string) error { return &Error{Status: 409, Message: message} }

var (
	unavailable  = &Error{Status: 503, Message: "无法读取本机板卡，请稍后刷新"}
	invalidState = conflict("无法读取 TitanX 工位配置或运行记录，请检查私有文件")
	changed      = conflict("工位配置已变化，请刷新后重新确认")
	nodeID       = regexp.MustCompile("^[A-Za-z0-9_-][A-Za-z0-9._-]{0,79}$")
)

type Station struct {
	stationcases.Workbench
	Devices        func(context.Context) ([]object, error)
	State          func(context.Context) string
	OwnerSetup     bool        // Physical position hints and explicit empty-slot selection.
	client         personalAPI // tests only
	RevokePersonal func(context.Context, string) error
}

// systemd may start preparation immediately after the private config is
// linked, before the owner request releases its lock.
func (s Station) lock(ctx context.Context) (*stationowner.Lock, error) {
	path := filepath.Join(s.GUI, "titanx-boards.lock")
	for i := 0; i < 40; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lock, e := stationowner.AcquireFile(path)
		if !errors.Is(e, stationowner.ErrBusy) {
			if e != nil {
				return nil, invalidState
			}
			return lock, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil, conflict("工位正在应用更改，请稍后刷新")
}
func (s Station) personalState() string { return filepath.Join(s.Base, "titanx-personal-worker.json") }
func load(path string) (object, error) {
	raw, e := stationowner.ReadPrivate(path, 2<<20)
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	if e != nil {
		return nil, invalidState
	}
	v, e := strictjson.Decode(raw)
	if e != nil || obj(v) == nil {
		return nil, invalidState
	}
	return obj(v), nil
}
func save(path string, data object, max int) error {
	raw, e := json.Marshal(data)
	if e != nil || len(raw) > max {
		return bad("工位配置过大")
	}
	if stationowner.ReplacePrivate(path, raw, nil) != nil {
		return invalidState
	}
	return nil
}
func revision(settings object) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(stationconfig.ASCIIJSON(settings))))
}
func text(v any, limit int) bool {
	value := str(v)
	return strings.TrimSpace(value) != "" && utf8.RuneCountInString(value) <= limit && !strings.ContainsFunc(value, func(r rune) bool { return !unicode.IsPrint(r) })
}
func filter(src object, fields ...string) object {
	out := object{}
	for _, k := range fields {
		out[k] = src[k]
	}
	return out
}
func connection(settings object) (object, error) {
	if e := personalConfig(settings); e != nil {
		return nil, e
	}
	return mqttConfig(settings)
}

func mqttConfig(settings object) (object, error) {
	fail := bad("请检查节点 ID、MQTT 地址（含端口）和认证信息")
	node := str(settings["node_id"])
	broker := str(settings["broker"])
	u, e := url.Parse(broker)
	if !nodeID.MatchString(node) || e != nil || (u.Scheme != "tcp" && u.Scheme != "ssl") || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, fail
	}
	port, e := strconv.Atoi(u.Port())
	if e != nil || port < 1 || port > 65535 {
		return nil, fail
	}
	mqtt := object{"broker": broker, "client_id": node, "topic_prefix": "edge"}
	for _, key := range []string{"username", "password"} {
		if v, ok := settings[key]; ok {
			v, ok := v.(string)
			if !ok {
				return nil, fail
			}
			mqtt[key] = v
		}
	}
	if str(mqtt["password"]) != "" && str(mqtt["username"]) == "" {
		return nil, fail
	}
	return mqtt, nil
}
func number(n int64) json.Number { return json.Number(strconv.FormatInt(n, 10)) }
func intKey(k string) int64 {
	n, e := strconv.ParseInt(k, 10, 64)
	if e != nil || n < 1 || n > 65535 || number(n).String() != k {
		return -1
	}
	return n
}
func code(cfg object, key string) string { return str(cfg["node_id"]) + ":" + key }
func ordered(slots object) []string {
	keys := slices.Collect(maps.Keys(slots))
	slices.SortFunc(keys, func(a, b string) int { return int(intKey(a) - intKey(b)) })
	return keys
}
func contains(slots object, sn string) bool {
	for _, v := range slots {
		if v == sn {
			return true
		}
	}
	return false
}
func validSlots(slots object) error {
	seen := map[string]bool{}
	for key, v := range slots {
		if intKey(key) < 1 || !text(v, 128) || seen[str(v)] {
			return bad("请选择板卡，并为每块板分配唯一槽位")
		}
		seen[str(v)] = true
	}
	return nil
}

func current(cfg, state object) (slots, applied object, err error) {
	// Only the owner's explicit assignments can authorize a new worker.
	// The previous worker's slots matter for idle checks, never for discovery.
	slots = obj(cfg["slots"])
	if !personal(cfg) || len(slots) == 0 {
		return nil, nil, bad("请明确选择接入个人工位的板卡")
	}
	if err = validSlots(slots); err != nil {
		return nil, nil, err
	}
	applied = obj(state["slots"])
	if state == nil {
		applied = object{}
	}
	if applied == nil || validSlots(applied) != nil || len(applied) != 0 && state["node_id"] != cfg["node_id"] {
		return nil, nil, invalidState
	}
	paused, _ := cfg["paused_slots"].([]any)
	for _, v := range paused {
		if slots[str(v)] == nil {
			return nil, nil, invalidState
		}
	}
	return
}
func active(cfg, slots object) object {
	result := maps.Clone(slots)
	paused, _ := cfg["paused_slots"].([]any)
	for _, key := range paused {
		delete(result, str(key))
	}
	return result
}
func affected(cfg, slots, applied object) map[string]bool {
	set := map[string]bool{}
	for _, v := range applied {
		set[str(v)] = true
	}
	for _, v := range active(cfg, slots) {
		set[str(v)] = true
	}
	return set
}
func busy(v any) bool { return v != nil && v != false && v != "" && v != json.Number("0") }
func confirmed(row object) bool {
	return row["management_mode"] != "port" && str(row["serial"]) != "" && obj(row["info"])["identity_status"] == "confirmed"
}
func (s Station) inventory(ctx context.Context) ([]object, error) {
	rows, e := s.Devices(ctx)
	if e != nil {
		return nil, unavailable
	}
	out := []object{}
	seen := map[string]bool{}
	for _, row := range rows {
		if !confirmed(row) {
			continue
		}
		sn := str(row["serial"])
		if seen[sn] {
			return nil, conflict("板号重复，请先在 DeckLab 核对设备身份")
		}
		seen[sn] = true
		label := str(row["label"])
		if label == "" {
			label = str(row["key"])
		}
		if label == "" {
			label = sn
		}
		inUse := busy(row["busy"]) || busy(row["input_owner"]) || busy(row["operation"]) || row["session_active"] == true
		board := object{"serial": sn, "label": label, "online": row["alive"] == true, "busy": inUse}
		if current, ok := obj(obj(row["usb_wiring"])["adb"])["current"].(bool); ok {
			board["adb_current"] = current
		}
		switch access := str(row["desktop_access"]); access {
		case "allowed", "disabled", "unconfigured":
			board["desktop_access"] = access
		}
		if obj(obj(row["links"])["serial"])["state"] == "connected" && obj(obj(row["usb_wiring"])["serial"])["current"] == true {
			board["serial_current"] = true
		}
		// A last-seen or registered USB port may now belong to another board.
		// Only the owner gets a current path as a local sorting hint.
		if s.OwnerSetup && board["online"] == true {
			for _, kind := range []string{"adb", "serial"} {
				link := obj(obj(row["usb_wiring"])[kind])
				if path := str(link["path"]); board[kind+"_current"] == true && stationusb.ValidPath(path) &&
					(kind == "adb" && link["state"] == "verified" || kind == "serial" && link["state"] == "identified") {
					board["usb_path"], board["usb_kind"] = path, kind
					break
				}
			}
		}
		out = append(out, board)
	}
	slices.SortFunc(out, func(a, b object) int { return strings.Compare(str(a["serial"]), str(b["serial"])) })
	return out, nil
}

func localIdle(boards []object, set map[string]bool) error {
	for _, b := range boards {
		if set[str(b["serial"])] && b["busy"] == true {
			return conflict("板卡正在使用中，请在作业释放后再应用")
		}
	}
	return nil
}

// A restart affects the slots in use by the old worker and the new selection.
func (s Station) Idle(ctx context.Context, cfg object) error {
	state, err := load(s.personalState())
	if err != nil {
		return err
	}
	slots, applied, err := current(cfg, state)
	if err != nil {
		return err
	}
	boards, err := s.inventory(ctx)
	if err != nil {
		return err
	}
	return localIdle(boards, affected(cfg, slots, applied))
}
