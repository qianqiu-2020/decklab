//go:build decklab_registry_slice

package stationcore

import (
	"errors"
	"os"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
)

// The drawing is shared by the workbench's owners. It never establishes a
// physical binding or invalidates an in-progress wiring or hardware operation.
func (s *Station) rackPath() string {
	return s.settingsPath() + ".rack-layout"
}

func validRack(layout object) bool {
	bays, _ := layout["bays"].([]any)
	acrylic, _ := layout["acrylic"].([]any)
	slot, ok := boundedInt(layout["slot0"], 0, 4)
	if len(layout) != 3 || len(bays) != 4 || len(acrylic) != 4 || !ok {
		return false
	}
	for i, board := range bays {
		switch board {
		case "Pico", "CoM260", "K1 MUSE Pi Pro":
		case "empty":
			if slot == i+1 {
				return false
			}
		default:
			return false
		}
		if _, ok := acrylic[i].(bool); !ok {
			return false
		}
	}
	return true
}

func (s *Station) rackLayout() (object, error) {
	raw, err := stationowner.ReadPrivate(s.rackPath(), 4096)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err == nil {
		value, err := strictjson.Decode(raw)
		if layout, ok := value.(object); err == nil && ok && validRack(layout) {
			return layout, nil
		}
	}
	return nil, problem(503, "无法读取工位布局")
}

func (s *Station) saveRackLayout(data object) (object, error) {
	layout, _ := data["rack_layout"].(object)
	rev := text(data, "rack_revision")
	if rev == "" || !validRack(layout) {
		return nil, problem(400, "请核对工位布局和版本")
	}
	path := s.rackPath()
	lock, err := stationowner.AcquireFile(path + ".lock")
	if err != nil {
		return nil, problem(503, "暂时无法保存工位布局")
	}
	defer lock.Close()
	current, err := s.rackLayout()
	if err != nil {
		return nil, err
	}
	before, after := stationconfig.Digest(current), stationconfig.Digest(layout)
	if before != after {
		if before != rev {
			return nil, problem(409, "工位布局已更新，请重新打开后再修改")
		}
		if err := stationowner.ReplacePrivate(path, stationconfig.Canonical(layout), nil); err != nil {
			return nil, problem(503, "暂时无法保存工位布局")
		}
	}
	return object{"ok": true, "rack_layout": layout, "rack_revision": after}, nil
}
