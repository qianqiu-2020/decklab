package stationcases

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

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

// Only the explicit personal profile may open a platform connection. A missing
// or damaged profile must never select a different account during an upgrade.
func (w Workbench) Configured() (*Platform, error) {
	cfg, err := w.Read()
	if err != nil || cfg == nil {
		return nil, err
	}
	return NewPersonal(str(cfg["api_url"]), str(cfg["mcp_token"]))
}

type Mapping struct {
	Code, Device  string
	DeviceState   string
	serial, model string
	slot          int64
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

func (p *Platform) Mapping(ctx context.Context, paths Workbench, serial string) (*Mapping, error) {
	cfg, err := paths.Read()
	if err != nil {
		return nil, err
	}
	return p.personalMapping(ctx, cfg, serial)
}

// A catalogue mapping alone does not authorize execution. Check the actual
// USB port and current remote claim again directly before starting the plan.
func (p *Platform) Match(ctx context.Context, m *Mapping, serial, port string, requirePC bool) error {
	if m == nil || port == "" || m.Device != m.Code || m.serial != serial {
		return badPlan
	}
	row, e := p.personalBoard(ctx, m)
	if e != nil {
		return e
	}
	if personalDeviceState(row) != "idle" {
		return &Error{409, "TitanX 个人设备不在线或已被占用"}
	}
	// Do not switch from a platform claim to a different local worker
	// (or vice versa) between confirmation and dispatch.
	_, fromList := row["capabilities"]
	if requirePC && (!m.pcShell || fromList != m.pcFromList || !p.personalPCShell(ctx, row)) {
		return &Error{409, "暂时无法确认上位机脚本支持。请检查本机 Edge 和板卡是否在线、空闲，等工位上报后再刷新"}
	}
	return nil
}

// Workbench locates the personal profile and the local worker state.
type Workbench struct{ Base, GUI string }

// LocalPaths confines the profile to a per-user or isolated station.
func LocalPaths(base string) Workbench {
	return Workbench{Base: base, GUI: filepath.Join(base, "titanx")}
}

func Paths(base string) Workbench {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return LocalPaths(base)
	}
	return Workbench{Base: base, GUI: "/var/lib/decklab-workbench"}
}

func (w Workbench) PersonalPath() string { return filepath.Join(w.GUI, "titanx-personal.json") }
func (w Workbench) Read() (object, error) {
	cfg, err := fileObject(w.PersonalPath())
	if cfg != nil && checkMode(cfg) != nil {
		return nil, configError
	}
	return cfg, err
}
