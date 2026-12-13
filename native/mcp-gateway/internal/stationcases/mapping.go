package stationcases

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
)

func fileObject(path string) (object, error) {
	raw, e := stationowner.ReadPrivate(path, 65536)
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	if e != nil {
		return nil, configError
	}
	v, e := strictjson.Decode(raw)
	doc, ok := v.(object)
	if e != nil || !ok {
		return nil, configError
	}
	return doc, nil
}

func workbench(base string) (object, error) {
	gui := "/var/lib/decklab-workbench"
	if runtime.GOOS == "windows" {
		gui = filepath.Join(base, "titanx")
	}
	var config object
	var e error
	if runtime.GOOS != "windows" {
		config, e = fileObject("/etc/decklab/titanx.json")
		if e != nil {
			return nil, e
		}
	}
	if config == nil {
		config, e = fileObject(filepath.Join(gui, "titanx.json"))
		if e != nil || config == nil {
			return nil, e
		}
	}
	extra, e := fileObject(filepath.Join(gui, "titanx-boards.json"))
	if e != nil {
		return nil, e
	}
	first := config["first_com"]
	if first == nil {
		first = json.Number("1")
	}
	key := []any{config["api_url"], config["lab_id"], config["broker"], config["node_id"], first}
	if extra != nil && reflect.DeepEqual(extra["station"], key) {
		slots := stationconfig.ObjectAt(config, "slots")
		if slots == nil {
			slots = stationconfig.ObjectAt(extra, "original_slots")
		}
		if slots == nil {
			slots = object{}
		}
		for k, board := range stationconfig.ObjectAt(extra, "boards") {
			b, ok := board.(object)
			if !ok || str(b["serial"]) == "" || slots[k] != nil && slots[k] != str(b["serial"]) {
				return nil, configError
			}
			slots[k] = b["serial"]
		}
		if len(slots) != 0 {
			config["slots"] = slots
		}
		maps.Copy(config, stationconfig.ObjectAt(extra, "connection"))
		config["paused_slots"] = extra["paused_slots"]
	}
	return config, nil
}

// Saved settings take precedence, including an explicit disable.
func Configured(base, settingsPath string) (*Platform, error) {
	saved, e := stationconfig.Saved(settingsPath)
	if e != nil {
		return nil, configError
	}
	env := stationconfig.ObjectAt(saved, "environment")
	origin, hasURL := env["TEAM_CATALOGUE_URL"]
	token, hasToken := env["TEAM_CATALOGUE_TOKEN"]
	if !hasURL && !hasToken {
		path := os.Getenv("DECKLAB_TEST_PLATFORM_TOKEN_FILE")
		origin = os.Getenv("DECKLAB_TEST_PLATFORM_URL")
		if origin != "" || path != "" {
			raw, e := stationowner.ReadPrivate(path, 4096)
			if e != nil {
				return nil, configError
			}
			token = strings.TrimSpace(string(raw))
		} else {
			w, e := workbench(base)
			if e != nil {
				return nil, e
			}
			origin, token = w["api_url"], w["api_token"]
		}
	}
	if str(origin) == "" && str(token) == "" {
		return nil, nil
	}
	return NewPlatform(str(origin), str(token))
}

type Mapping struct {
	Code, Device string
	lab, node    any
	com, slot    int64
	require      bool
}

var slotPattern = regexp.MustCompile("^[A-Za-z0-9_.-]+:[0-9]+$")

func mapping(code, device string) *Mapping {
	if strings.TrimSpace(code) == "" || utf8.RuneCountInString(code) > 128 || !slotPattern.MatchString(device) {
		return nil
	}
	_, value, _ := strings.Cut(device, ":")
	n, e := strconv.ParseInt(value, 10, 64)
	if e != nil || n < 0 {
		return nil
	}
	return &Mapping{Code: code, Device: device, slot: n}
}

func fileMapping(serial string) (*Mapping, error) {
	path := os.Getenv("DECKLAB_TEST_PLATFORM_BOARDS_FILE")
	if path == "" {
		return nil, nil
	}
	boards, e := fileObject(path)
	if e != nil || boards == nil {
		return nil, configError
	}
	var selected *Mapping
	codes, devices := map[string]bool{}, map[string]bool{}
	for sn, entry := range boards {
		row, _ := entry.(object)
		m := mapping(str(row["code"]), str(row["device_id"]))
		if m == nil || codes[m.Code] || devices[m.Device] {
			return nil, configError
		}
		codes[m.Code], devices[m.Device] = true, true
		if sn == serial {
			selected = m
		}
	}
	return selected, nil
}
func (m *Mapping) matches(row object, serial string) bool {
	code := str(row["code"])
	prefix, _, _ := strings.Cut(m.Device, ":")
	return code != "" && row["nodeId"] == m.node && number(row["remoteComserver"]) == 100 && number(row["remoteCom"]) == m.com &&
		(row["deviceId"] == nil || row["deviceId"] == m.Device) && (row["decklabSlot"] == nil || number(row["decklabSlot"]) == m.slot) &&
		(row["decklabSerial"] == nil || row["decklabSerial"] == serial) && (row["deviceId"] == m.Device || code == m.Device || row["decklabSerial"] == serial ||
		row["deviceId"] == nil && !strings.HasPrefix(code, prefix+":"))
}
func (p *Platform) commissioned(ctx context.Context, base, serial string, w object) (*Mapping, bool, error) {
	if w["lab_id"] == nil || str(w["api_url"]) == "" {
		return nil, false, nil
	}
	site, e := NewPlatform(str(w["api_url"]), p.token)
	if e != nil {
		return nil, false, configError
	}
	if site.fingerprint != p.fingerprint {
		return nil, false, nil
	}
	if w["slots"] == nil {
		worker, e := fileObject(filepath.Join(base, "titanx-worker.json"))
		if e != nil {
			return nil, false, e
		}
		w["slots"] = worker["slots"]
	}
	slots, _ := w["slots"].(object)
	if w["slots"] != nil && slots == nil {
		return nil, false, configError
	}
	seen := map[string]bool{}
	var selected string
	for key, value := range slots {
		slot := positive(key, 5)
		sn := str(value)
		if slot == 0 || slot > 65535 || key[0] == '0' || strings.TrimSpace(sn) == "" || utf8.RuneCountInString(sn) > 128 || strings.ContainsFunc(sn, func(r rune) bool { return !unicode.IsPrint(r) }) || seen[sn] {
			return nil, false, configError
		}
		seen[sn] = true
		if sn == serial {
			selected = key
		}
	}
	if selected == "" {
		return nil, false, nil
	}
	if w["paused_slots"] != nil {
		paused, ok := w["paused_slots"].([]any)
		if !ok {
			return nil, true, configError
		}
		if slices.Contains(paused, any(selected)) {
			return nil, true, &Error{409, "此板的 TitanX 接入已暂停，请在用例库的工位窗口恢复后执行"}
		}
	}
	first := int64(1)
	if w["first_com"] != nil {
		first = number(w["first_com"])
	}
	m := mapping("pending", str(w["node_id"])+":"+selected)
	if m == nil || first < 1 || first > 65535 {
		return nil, true, configError
	}
	m.com, m.lab = first+m.slot-1, w["lab_id"]
	nodes, e := p.many(ctx, "/deviceNode/listVO", object{"namespaceId": m.lab})
	if e != nil {
		return nil, true, e
	}
	var node object
	for _, n := range nodes {
		if n["originNodeId"] == w["node_id"] {
			if node != nil {
				return nil, true, nil
			}
			node = n
		}
	}
	if node == nil || number(node["id"]) < 1 || node["deviceBoards"] == nil {
		return nil, true, nil
	}
	m.node = node["id"]
	rows, e := objects(node["deviceBoards"])
	if e != nil {
		return nil, true, e
	}
	m.Code = ""
	for _, row := range rows {
		if m.matches(row, serial) {
			if m.Code != "" {
				return nil, true, nil
			}
			m.Code = str(row["code"])
		}
	}
	if m.Code == "" {
		return nil, true, nil
	}
	return m, true, nil
}

func (p *Platform) Mapping(ctx context.Context, base, serial string) (*Mapping, error) {
	w, e := workbench(base)
	if e != nil {
		return nil, e
	}
	if m, known, e := p.commissioned(ctx, base, serial, w); known || e != nil {
		return m, e
	}
	if m, e := fileMapping(serial); m != nil || e != nil {
		return m, e
	}
	data, e := p.one(ctx, "/deviceBoard/listVO", object{"decklabSerial": serial, "pageNo": 1, "pageSize": 2})
	if e != nil {
		return nil, e
	}
	rows, e := objects(data["list"])
	if e != nil {
		return nil, e
	}
	if len(rows) != 1 || number(data["total"]) != 1 {
		return nil, nil
	}
	row := rows[0]
	m := mapping(str(row["code"]), str(row["deviceId"]))
	if m == nil || row["decklabSerial"] != serial || number(row["decklabSlot"]) != m.slot {
		return nil, nil
	}
	m.require = true
	return m, nil
}

// A catalogue mapping alone does not authorize execution. Check the actual
// USB port and current remote claim again directly before starting the plan.
func (p *Platform) Match(ctx context.Context, m *Mapping, serial, port string) (string, bool, error) {
	q := object{"deviceCode": m.Code, "deviceId": m.Device, "pageNo": 1, "pageSize": 2}
	if m.lab != nil {
		q["namespaceId"], q["nodeIds"] = m.lab, []any{m.node}
	}
	data, e := p.one(ctx, "/deviceBoard/listVO", q)
	if e != nil {
		return "", false, e
	}
	rows, e := objects(data["list"])
	if e != nil || len(rows) != 1 || number(data["total"]) != 1 || rows[0]["code"] != m.Code || rows[0]["deviceId"] != m.Device || port == "" || rows[0]["serial"] != "usb:"+port {
		return "", false, &Error{409, "TitanX 槽位与本板当前的 USB 接线不一致"}
	}
	r := rows[0]
	if r["noDispatch"] == true && m.lab == nil || r["state"] != "idle" || r["claimedByUserId"] != nil {
		return "", false, &Error{409, "TitanX 槽位当前不可用，请查看平台占用"}
	}
	delegated := m.lab != nil || m.require || r["decklabSerial"] != nil || r["decklabSlot"] != nil
	if m.lab != nil && !m.matches(r, serial) || m.lab == nil && delegated && (r["decklabSerial"] != serial || number(r["decklabSlot"]) != m.slot) {
		return "", false, &Error{409, "TitanX 节点、板号或槽位与本板不符"}
	}
	if _, ok := r["project"].(string); !ok {
		return "", false, invalid
	}
	return str(r["project"]), delegated, nil
}
