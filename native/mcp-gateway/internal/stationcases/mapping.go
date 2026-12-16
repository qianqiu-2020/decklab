package stationcases

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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

// Personal mode takes precedence over all lab credentials. For the lab,
// saved settings take precedence, including an explicit disable.
func (paths Workbench) Configured(settingsPath string) (*Platform, error) {
	w, err := paths.readPersonal()
	if err != nil {
		return nil, err
	}
	if w != nil {
		return NewPersonal(str(w["api_url"]), str(w["mcp_token"]))
	}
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
			w, _, err := paths.ReadLab()
			if err != nil {
				return nil, err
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
	Code, Device  string
	DeviceState   string
	serial, model string
	lab, node     any
	com, slot     int64
	require       bool
	pcShell       bool
	pcFromList    bool
}

// SupportsPCShell is advertised by the Edge for this particular mapping.
// A local slot assignment alone cannot establish the host's capabilities.
func (m *Mapping) SupportsPCShell() bool { return m != nil && m.pcShell }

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
	if m == nil || first < 1 || first > 65535 || first+m.slot-1 > 65535 || number(w["lab_id"]) < 1 {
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

func (p *Platform) Mapping(ctx context.Context, paths Workbench, serial string) (*Mapping, error) {
	w, _, e := paths.Read()
	if e != nil {
		return nil, e
	}
	if p.personal {
		return p.personalMapping(ctx, w, serial)
	}
	if w["mode"] == "personal" {
		return nil, configError
	}
	if m, known, e := p.commissioned(ctx, paths.Base, serial, w); known || e != nil {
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
func (p *Platform) Match(ctx context.Context, m *Mapping, serial, port string, requirePC bool) (string, bool, error) {
	if p.personal {
		if port == "" || m.Device != m.Code || m.serial != serial {
			return "", false, badPlan
		}
		row, e := p.personalBoard(ctx, m)
		if e != nil {
			return "", false, e
		}
		if personalDeviceState(row) != "idle" {
			return "", false, &Error{409, "TitanX 个人设备不在线或已被占用"}
		}
		// Do not switch from a platform claim to a different local worker
		// (or vice versa) between confirmation and dispatch.
		_, fromList := row["capabilities"]
		if requirePC && (!m.pcShell || fromList != m.pcFromList || !p.personalPCShell(ctx, row)) {
			return "", false, &Error{409, "暂时无法确认上位机脚本支持。请检查本机 Edge 和板卡是否在线、空闲，等工位上报后再刷新"}
		}
		return "", true, nil
	}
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

// Workbench is shared by local commissioning, enrollment and case dispatch.
// The system file can be group-readable (root:decklab 0640). GUI files are
// private and never override a system configuration's station identity.
type Workbench struct{ Base, System, GUI string }

// LocalPaths confines the profile to a per-user or isolated station.
func LocalPaths(base string) Workbench {
	return Workbench{Base: base, GUI: filepath.Join(base, "titanx")}
}

func Paths(base string) Workbench {
	if runtime.GOOS == "windows" {
		return LocalPaths(base)
	}
	return Workbench{base, "/etc/decklab/titanx.json", "/var/lib/decklab-workbench"}
}

// The personal profile is an explicit, reversible override. Keep both
// the lab's original configuration and its board assignments intact.
func (w Workbench) PersonalPath() string { return filepath.Join(w.GUI, "titanx-personal.json") }
func (w Workbench) ConfigPath() string   { return filepath.Join(w.GUI, "titanx.json") }
func (w Workbench) Additions() string    { return filepath.Join(w.GUI, "titanx-boards.json") }
func (w Workbench) source() (object, error) {
	if w.System != "" {
		info, e := os.Lstat(w.System)
		if e == nil {
			// Windows mode bits reflect the read-only attribute, not the file ACL.
			if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0037 != 0 || info.Size() > 65536 {
				return nil, configError
			}
			f, e := os.Open(w.System)
			if e != nil {
				return nil, configError
			}
			defer f.Close()
			check, e := f.Stat()
			if e != nil || !os.SameFile(info, check) {
				return nil, configError
			}
			raw, e := io.ReadAll(io.LimitReader(f, 65537))
			if e != nil || len(raw) > 65536 || !utf8.Valid(raw) {
				return nil, configError
			}
			v, e := strictjson.Decode(raw)
			doc, ok := v.(object)
			if e != nil || !ok {
				return nil, configError
			}
			return doc, nil
		}
		if !errors.Is(e, os.ErrNotExist) {
			return nil, configError
		}
	}
	return fileObject(w.ConfigPath())
}
func StationKey(config object) []any {
	first, ok := config["first_com"]
	if !ok {
		first = json.Number("1")
	}
	return []any{config["api_url"], config["lab_id"], config["broker"], config["node_id"], first}
}
func (w Workbench) Read() (object, object, error) {
	personal, err := w.readPersonal()
	if err != nil || personal != nil {
		return personal, nil, err
	}
	return w.ReadLab()
}

func (w Workbench) readPersonal() (object, error) {
	cfg, err := fileObject(w.PersonalPath())
	if cfg != nil && (cfg["mode"] != "personal" || checkMode(cfg) != nil) {
		return nil, configError
	}
	return cfg, err
}

func (w Workbench) ReadLab() (object, object, error) {
	config, e := w.source()
	if e != nil || config == nil {
		return nil, nil, e
	}
	for k := range config {
		switch k {
		case "broker", "node_id", "username", "password", "slots", "first_com", "api_url", "api_token", "lab_id", "project", "projects", "web_origin", "accept_dispatch":
		default:
			return nil, nil, configError
		}
	}
	if e = checkMode(config); e != nil {
		return nil, nil, e
	}
	extra, e := fileObject(w.Additions())
	if e != nil {
		return nil, nil, e
	}
	if extra == nil || !reflect.DeepEqual(extra["station"], StationKey(config)) {
		return config, nil, nil
	}
	slots := stationconfig.ObjectAt(config, "slots")
	if slots == nil {
		slots = maps.Clone(stationconfig.ObjectAt(extra, "original_slots"))
	}
	if slots == nil {
		slots = object{}
	}
	projects := stationconfig.ObjectAt(config, "projects")
	if projects == nil {
		projects = object{}
	}
	boards := stationconfig.ObjectAt(extra, "boards")
	if boards == nil {
		return nil, nil, configError
	}
	for k, board := range boards {
		b, ok := board.(object)
		if !ok || str(b["serial"]) == "" || slots[k] != nil && slots[k] != str(b["serial"]) {
			return nil, nil, configError
		}
		slots[k] = b["serial"]
		if _, ok := projects[k]; !ok {
			projects[k] = b["project"]
		}
	}
	if len(slots) > 0 {
		config["slots"] = slots
		config["projects"] = projects
	}
	for k, v := range stationconfig.ObjectAt(extra, "connection") {
		switch k {
		case "broker", "username", "password", "api_token", "api_url", "lab_id", "project", "accept_dispatch":
			config[k] = v
		default:
			return nil, nil, configError
		}
	}
	paused, ok := extra["paused_slots"].([]any)
	if !ok {
		if _, present := extra["paused_slots"]; present {
			return nil, nil, configError
		}
		paused = []any{}
	}
	config["paused_slots"] = paused
	return config, extra, checkMode(config)
}

func ArchiveMatches(row object, node any, device, serial string, slot, com int64) bool {
	if number(node) < 1 {
		return false
	}
	return (&Mapping{Device: device, node: node, slot: slot, com: com}).matches(row, serial)
}
