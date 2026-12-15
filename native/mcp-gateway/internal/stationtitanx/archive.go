package stationtitanx

import (
	"context"
	"fmt"
	"strings"

	"decklab/mcp-gateway/internal/stationcases"
)

func (s Station) labs(ctx context.Context, cfg object) ([]object, error) {
	client, e := s.platform(cfg)
	if e != nil {
		return nil, e
	}
	rows, e := client.Rows(ctx, "/deviceNamespace/list", object{})
	if e != nil {
		return nil, e
	}
	result := []object{}
	for _, r := range rows {
		if _, ok := r["name"].(string); ok && num(r["id"]) >= 1 {
			result = append(result, filter(r, "id", "name"))
		}
	}
	return result, nil
}
func (s Station) validateLab(ctx context.Context, cfg object) error {
	if num(cfg["lab_id"]) < 1 {
		return bad("请选择目标实验室")
	}
	if v, ok := cfg["accept_dispatch"]; ok {
		if _, ok := v.(bool); !ok {
			return bad("自动调度设置无效")
		}
	}
	if !text(cfg["project"], 80) {
		return bad("请填写板卡项目类型")
	}
	labs, e := s.labs(ctx, cfg)
	if e != nil {
		return e
	}
	for _, row := range labs {
		if row["id"] == cfg["lab_id"] {
			return nil
		}
	}
	return &Error{Status: 403, Message: "平台账号无法访问所选实验室"}
}

type archive struct {
	own                    object
	boards, other, reports []object
}

func query(cfg object) object { return object{"namespaceId": cfg["lab_id"]} }
func readArchive(ctx context.Context, p api, cfg object, reports bool) (archive, error) {
	var a archive
	nodes, e := p.Rows(ctx, "/deviceNode/listVO", query(cfg))
	if e != nil {
		return a, e
	}
	for _, node := range nodes {
		if str(node["originNodeId"]) == "" || num(node["id"]) < 1 {
			return a, malformed
		}
		own := node["originNodeId"] == cfg["node_id"]
		if own {
			if a.own != nil {
				return a, conflict("实验室存在重复节点，请核对节点 ID")
			}
			a.own = node
		}
		rows, ok := node["deviceBoards"].([]any)
		if !ok && node["deviceBoards"] != nil {
			return a, malformed
		}
		for _, v := range rows {
			board := obj(v)
			if board == nil {
				return a, malformed
			}
			if own {
				a.boards = append(a.boards, board)
			} else {
				a.other = append(a.other, board)
			}
		}
	}
	if reports {
		a.reports, e = p.Rows(ctx, "/deviceBoard/unregistered", query(cfg))
	}
	return a, e
}
func port(b object) string {
	if fmt.Sprint(b["remoteComserver"]) != "100" {
		return ""
	}
	return fmt.Sprint(b["remoteCom"])
}
func (a archive) next(cfg, slots object, minimum int64) any {
	for key := range slots {
		minimum = max(minimum, intKey(key)+1)
	}
	used := map[string]bool{}
	for _, rows := range [][]object{a.boards, a.other, a.reports} {
		for _, b := range rows {
			used[port(b)] = true
			used[str(b["deviceId"])] = true
			used[str(b["code"])] = true
		}
	}
	for n := max(minimum, 1); n <= 65536-first(cfg); n++ {
		k := number(n).String()
		if !used[number(com(cfg, k)).String()] && !used[code(cfg, k)] {
			return number(n)
		}
	}
	return nil
}
func (a archive) live(cfg object, key, sn string) (object, error) {
	var report object
	for _, r := range a.reports {
		if r["nodeId"] != cfg["node_id"] || r["deviceId"] != code(cfg, key) {
			continue
		}
		if report != nil || num(r["remoteComserver"]) != 100 || num(r["remoteCom"]) != com(cfg, key) || r["decklabSlot"] != nil && num(r["decklabSlot"]) != intKey(key) || r["decklabSerial"] != nil && r["decklabSerial"] != sn {
			return nil, conflict("TitanX 上报的板号或 COM 与槽位不符")
		}
		report = r
	}
	return report, nil
}
func matches(board, node, cfg object, key, sn string) bool {
	return stationcases.ArchiveMatches(board, node["id"], code(cfg, key), sn, intKey(key), com(cfg, key))
}
func (a archive) registered(cfg object, k, sn string) (object, error) {
	var candidate object
	for _, b := range a.other {
		if port(b) == number(com(cfg, k)).String() || b["decklabSerial"] == sn {
			return nil, conflict("所选板号或 COM 已分配给其他节点，请核对板卡与起始 COM")
		}
	}
	for _, b := range a.boards {
		if b["code"] == code(cfg, k) || b["deviceId"] == code(cfg, k) || num(b["decklabSlot"]) == intKey(k) || b["decklabSerial"] == sn || port(b) == number(com(cfg, k)).String() {
			if candidate != nil || !matches(b, a.own, cfg, k, sn) {
				return nil, conflict("已有板卡档案与当前槽位、板号或 COM 冲突")
			}
			candidate = b
		}
	}
	return candidate, nil
}
func (a archive) available(cfg, slots object) error {
	if wrongOrigin(a.own, cfg) || strings.EqualFold(str(a.own["state"]), "online") {
		return conflict("节点 ID 已被其他工位使用，或原执行器仍在线，请核对工位交接")
	}
	count := 0
	for k, sn := range slots {
		row, e := a.registered(cfg, k, str(sn))
		if e != nil {
			return e
		}
		if row != nil {
			count++
		}
	}
	if count != len(a.boards) {
		return conflict("该节点还有未匹配的板卡，请核对已有槽位和 COM，或选用独立节点")
	}
	return nil
}
func wrongOrigin(node, cfg object) bool {
	return str(cfg["web_origin"]) != "" && node["decklabWebOrigin"] != nil && node["decklabWebOrigin"] != str(cfg["web_origin"])
}
func localIdle(boards []object, set map[string]bool) error {
	for _, b := range boards {
		if (set == nil || set[str(b["serial"])]) && b["busy"] == true {
			return conflict("板卡正在使用中，请在作业释放后再应用")
		}
	}
	return nil
}
func (s Station) idle(ctx context.Context, cfg, slots object, boards []object, set map[string]bool) (archive, error) {
	if err := localIdle(boards, set); err != nil {
		return archive{}, err
	}
	if personal(cfg) {
		return archive{}, nil
	}
	if num(cfg["lab_id"]) < 1 {
		return archive{}, bad("请先在维护工位连接中选择实验室")
	}
	p, e := s.platform(cfg)
	if e != nil {
		return archive{}, e
	}
	a, e := readArchive(ctx, p, cfg, true)
	if e != nil {
		return a, e
	}
	ports := map[string]bool{}
	for k, v := range slots {
		if set[str(v)] {
			ports[number(com(cfg, k)).String()] = true
		}
	}
	for _, b := range a.boards {
		if (ports[port(b)] || set[str(b["decklabSerial"])]) && (b["state"] != "offline" && b["state"] != "idle" || busy(b["claimedByUserId"])) {
			return a, conflict("TitanX 工位正在使用中，请在作业释放后再应用")
		}
	}
	return a, nil
}

// A worker restart affects all its active slots, including any that are
// about to be removed. A busy board outside both profiles can keep running.
func (s Station) profileIdle(boards []object, set map[string]bool, previous object) error {
	if previous != nil {
		state, e := load(s.stateFor(previous))
		if e != nil {
			return e
		}
		slots, applied, e := current(previous, state)
		if e != nil {
			return e
		}
		for sn := range affected(previous, slots, applied) {
			set[sn] = true
		}
	}
	return localIdle(boards, set)
}

func (s Station) Idle(ctx context.Context, cfg object) error {
	state, e := load(s.stateFor(cfg))
	if e != nil {
		return e
	}
	slots, applied, e := current(cfg, state)
	if e != nil {
		return e
	}
	boards, e := s.inventory(ctx)
	if e != nil {
		return e
	}
	// During a profile transition the old worker is the one being
	// stopped. Check local reservations on both sets, including a board
	// removed by the next profile. Lab API credentials may have expired.
	set := affected(cfg, slots, applied)
	if personal(cfg) {
		if state == nil || state["station_token"] == "" {
			previous, _, err := s.ReadLab()
			if err != nil {
				return err
			}
			return s.profileIdle(boards, set, previous)
		}
	} else if prior, err := load(s.personalState()); err != nil {
		return err
	} else if prior != nil {
		return localIdle(boards, set)
	}
	_, e = s.idle(ctx, cfg, slots, boards, set)
	return e
}
