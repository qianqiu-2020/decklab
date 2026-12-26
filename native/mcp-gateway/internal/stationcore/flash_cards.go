//go:build decklab_registry_slice

package stationcore

import (
	"slices"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
)

// inventoryCards is opt-in. The ordinary disk picker never starts a USB host
// controller, selects a card or publishes it as the preferred system disk.
func (a *diskAttempt) inventoryCards(j *job) error {
	original := a.q.Generation
	if e := a.prepareInventory(j); e != nil {
		return a.finish(j, a.record("finish"), e)
	}
	q := a.record("finish")
	chip := text(a.profile, "chip_family")
	if q.Generation != original {
		protocol := stationflash.K3RAM
		if chip == "k1" {
			protocol = stationflash.K1NOR
		}
		p, observed, e := a.observeLoader(j, protocol)
		if e != nil {
			return a.finish(j, q, e)
		}
		a.profile, q.Observation = p, observed
	}
	if err := a.check(j); err != nil {
		return a.finish(j, q, err)
	}
	raw, err := j.flashCall("media-inventory", a.binding(), 2*time.Minute, func() error { return a.check(j) }, a.events(j))
	if err == nil {
		var inventory object
		inventory, err = stationflash.CardInventory(raw, chip, a.q.Serial, a.q.Generation)
		if err == nil {
			q.Inventory, err = flashDocument(inventory, 65536)
		}
	}
	if err == nil {
		err = a.check(j)
	}
	return a.finish(j, q, err)
}

func (a *diskAttempt) checkCardChoice(s *Station, r request, intent object) error {
	if text(r.data, "serial") == "" || text(r.data, "serial") != a.q.Serial {
		return problem(409, "制卡需要本次已核对的目标板号，请重新检查 USB 连接。")
	}
	family := text(a.profile, "chip_family")
	if !s.flashFeatures(r.ctx)["removable_media"] {
		return problem(409, "当前刷机组件不支持制卡，请更新工位。")
	}
	if len(child(a.profile, "bootrom_identity")) != 0 ||
		family == "k1" && !a.k1Maintenance ||
		family == "k3" && a.profile["ram_loader_protocol"] != stationflash.K3RAM ||
		!stationflash.CardSelected(a.cardInventory, intent, family, a.q.Serial, a.q.Generation) {
		return problem(409, "请选择本次 USB 连接下查到的 SD 卡或 U 盘。介质或连接变化后需要重新查找并预览。")
	}
	return nil
}

// Preparation, ownership and workspace limits are shared with ordinary
// flashing. No image-supplied loader is allowed to choose the destination.
func (p *imagePlan) cardComponent(intent, req object) (object, error) {
	a, j := p.a, p.j
	if p.issued || a.storage || len(child(a.profile, "bootrom_identity")) != 0 || len(p.sources.artifacts) != 1 {
		return nil, problem(409, "制卡前请先读取制卡介质。")
	}
	if e := a.issue(j); e != nil {
		return nil, e
	}
	p.issued = true
	req["media_id"] = intent["media_id"]
	result, e := j.flashCall("media-plan", req, time.Hour, func() error { return a.check(j) }, p.sources.timing.wrap(a.events(j)))
	if e != nil {
		return nil, e
	}
	for _, reader := range p.sources.readers {
		if e = reader.CheckSource(); e != nil {
			return nil, e
		}
	}
	plan := child(result, "plan")
	if result["ok"] != true || !stationflash.CardBinding(req, plan) ||
		stationconfig.CompactASCII(req["artifact"]) != stationconfig.CompactASCII(plan["artifact"]) ||
		!sameSelectedCard(a.cardInventory, child(plan, "media")) {
		return nil, problem(409, "制卡目标或镜像已变化，请重新读取并预览。")
	}
	if e = stationflash.CheckScope(intent, plan); e != nil {
		return nil, e
	}
	return object{"plan": plan, "requires_prepare": false, "workspace": req["workspace"]}, nil
}

func sameSelectedCard(inventory, card object) bool {
	rows, _ := inventory["media"].([]any)
	return card != nil && slices.ContainsFunc(rows, func(row any) bool { return stationconfig.CompactASCII(row) == stationconfig.CompactASCII(card) })
}
