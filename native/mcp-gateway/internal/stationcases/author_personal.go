package stationcases

import (
	"context"
	"slices"
	"strings"
)

// Older services list personal boards for plans but cannot pin a verification
// to one. Only rely on an explicit acknowledgement of that feature.
func personalVerifyReason(row object) string {
	switch {
	case row["scriptVerificationSupported"] != true:
		return "当前 TitanX 服务尚未支持个人设备验证，请升级服务或选择机房设备"
	case row["online"] != true || row["present"] != true:
		return "个人设备离线或尚未确认板卡在位"
	case row["state"] != "idle":
		return "个人设备当前不空闲"
	}
	return ""
}

func (p *Platform) personalVerifyDevices(ctx context.Context, w Workbench, query string, page, size int64) (object, error) {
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
	query = strings.ToLower(query)
	for _, row := range remote {
		m := local[str(row["boardSn"])]
		if m == nil || m.Device != row["deviceCode"] {
			continue
		}
		name, model := str(row["nodeName"]), str(row["model"])
		if !strings.Contains(strings.ToLower(strings.Join([]string{m.Code, m.serial, model, name}, " ")), query) {
			continue
		}
		reason := personalVerifyReason(row)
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
	if reason := personalVerifyReason(row); reason != "" {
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
