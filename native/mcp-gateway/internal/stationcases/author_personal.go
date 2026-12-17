package stationcases

import (
	"context"
	"slices"
	"strings"
	"sync"
)

// Discover at most once per device list. Check again for the actual submit,
// even if the caller just loaded the list. Explicit negatives always win.
func (p *Platform) personalVerifyCheck(ctx context.Context) func(object) string {
	discover := sync.OnceValues(func() (bool, error) { return p.personalScriptTarget(ctx) })
	return func(row object) string {
		supported, explicit := row["scriptVerificationSupported"]
		if !explicit {
			ok, err := discover()
			if err != nil {
				return "无法核对 TitanX 的个人设备送验能力，请刷新设备列表"
			}
			supported = ok
		}
		if supported != true {
			return "当前 TitanX 服务尚未支持个人设备验证，请升级服务或选择机房设备"
		}
		present, explicit := row["present"]
		if !explicit {
			present = p.LocalBoardPresent != nil && p.LocalBoardPresent(str(row["boardSn"]))
		}
		if row["online"] != true || present != true {
			return "个人设备离线或尚未确认板卡在位"
		}
		if row["state"] != "idle" {
			return "个人设备当前不空闲"
		}
		return ""
	}
}

func (p *Platform) personalVerifyDevices(ctx context.Context, w Workbench, query string, page, size int64, serial string) (object, error) {
	cfg, err := w.readPersonal()
	if err != nil {
		return nil, err
	}
	local, err := p.personalSlots(cfg)
	if err != nil {
		return nil, err
	}
	remote, err := p.PersonalDevices(ctx)
	if err != nil {
		return nil, err
	}
	// The same TitanX account can own multiple PCs. Do not offer boards at
	// another workstation or expose their labels, addressing or capabilities.
	devices := []object{}
	check := p.personalVerifyCheck(ctx)
	query = strings.ToLower(query)
	for _, row := range remote {
		m := local[str(row["boardSn"])]
		if m == nil || m.Device != row["deviceCode"] || serial != "" && serial != m.serial {
			continue
		}
		name, model := str(row["nodeName"]), str(row["model"])
		if !strings.Contains(strings.ToLower(strings.Join([]string{m.Code, m.serial, model, name}, " ")), query) {
			continue
		}
		reason := check(row)
		devices = append(devices, object{
			"code": m.Code, "board_sn": m.serial, "board_model": model, "name": name, "state": str(row["state"]),
			"pc_shell": p.personalPCShell(ctx, row), "reason": reason, "available": reason == "",
		})
	}
	slices.SortFunc(devices, func(a, b object) int {
		return int(local[str(a["board_sn"])].slot - local[str(b["board_sn"])].slot)
	})
	total := int64(len(devices))
	start := min((page-1)*size, total)
	return object{"source": "personal", "devices": devices[start:min(start+size, total)], "page": page, "page_size": size, "total": total}, nil
}

// Recheck both sides on submission. A stale personal choice must never
// become a lab query or silently fall back to automatic device scheduling.
func (p *Platform) verifyPersonalDevice(ctx context.Context, w Workbench, device, serial string, pc bool) error {
	m, err := p.LocalPersonalMapping(w, serial)
	if err != nil || m == nil || m.Device != device {
		return &Error{409, "本机板卡与所选个人设备不匹配或已暂停，未提交脚本"}
	}
	row, err := p.personalBoard(ctx, m)
	if err != nil {
		return &Error{409, "无法核对 TitanX 个人设备的归属、槽位和板号，未提交脚本"}
	}
	if reason := p.personalVerifyCheck(ctx)(row); reason != "" {
		return &Error{409, reason}
	}
	if pc && !p.personalPCShell(ctx, row) {
		return &Error{409, "本机 Edge 暂不支持个人上位机脚本，请升级工位或选择机房设备"}
	}
	// The user can pause or replace this slot while the remote read waits.
	current, err := p.LocalPersonalMapping(w, serial)
	if err != nil || current == nil || current.Device != device {
		return &Error{409, "本机板卡映射已更改，未提交脚本。请刷新设备列表"}
	}
	return nil
}
