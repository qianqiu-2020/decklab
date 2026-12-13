package stationtitanx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"decklab/mcp-gateway/internal/stationcases"
)

const (
	addNode  = "/deviceNode/add"
	addBoard = "/deviceBoard/add"
)

func (s Station) pending() (object, error) {
	j, e := load(s.journal())
	if e != nil || j == nil {
		return nil, e
	}
	record := obj(j["record"])
	if str(j["site"]) == "" || record == nil {
		return nil, invalidState
	}
	switch j["path"] {
	case addNode:
		if num(record["namespaceId"]) < 1 || str(record["originNodeId"]) == "" {
			return nil, invalidState
		}
	case addBoard:
		if num(record["nodeId"]) < 1 || str(record["code"]) == "" || num(record["remoteComserver"]) != 100 || num(record["remoteCom"]) < 1 {
			return nil, invalidState
		}
	default:
		return nil, invalidState
	}
	return j, nil
}
func pendingTarget(j, cfg, slots object) object {
	if j["site"] != str(cfg["api_url"]) {
		return nil
	}
	record := obj(j["record"])
	if j["path"] == addNode {
		if record["namespaceId"] == cfg["lab_id"] && record["originNodeId"] == cfg["node_id"] {
			return object{"node": true}
		}
		return nil
	}
	for key, serial := range slots {
		if record["code"] == code(cfg, key) && num(record["remoteCom"]) == com(cfg, key) && (j["serial"] == nil || j["serial"] == serial) && (record["decklabSerial"] == nil || record["decklabSerial"] == serial) && (record["decklabSlot"] == nil || num(record["decklabSlot"]) == intKey(key)) {
			return object{"slot": key}
		}
	}
	return nil
}
func denied(j object) bool {
	status := num(j["rejected_status"])
	return status == 401 || status == 403
}
func (s Station) pendingStatus(cfg, slots object) object {
	j, e := s.pending()
	if e != nil {
		return object{"state": "unreadable"}
	}
	if j == nil {
		return nil
	}
	status := pendingTarget(j, cfg, slots)
	if status == nil {
		return object{"state": "different-target"}
	}
	if denied(j) {
		status["state"] = "permission-denied"
		status["http_status"] = j["rejected_status"]
	} else {
		status["state"] = "awaiting-readback"
	}
	return status
}
func (s Station) retry(cfg, slots object, a archive) error {
	j, e := s.pending()
	if e != nil || !denied(j) {
		return e
	}
	target := pendingTarget(j, cfg, slots)
	if target == nil {
		return conflict("被拒绝的登记和当前工位不符，请核对原记录")
	}
	if target["node"] == true {
		if a.own != nil {
			return nil
		}
	} else {
		k := str(target["slot"])
		sn := str(slots[k])
		if a.own == nil || obj(j["record"])["nodeId"] != a.own["id"] {
			return conflict("被拒绝的板卡登记和当前工位不符，请核对原记录")
		}
		if row, e := a.registered(cfg, k, sn); e != nil || row != nil {
			return e
		}
		if live, e := a.live(cfg, k, sn); e != nil || live == nil {
			return conflict("请等待 TitanX 上报原槽位和 COM，再重试登记")
		}
	}
	return os.Rename(s.journal(), filepath.Join(s.Base, "titanx-enroll-last-rejected.json"))
}

// The original POST is never repeated on lost replies. The same journal
// covers successful replies until the archive confirms that exact target.
func (s Station) submit(ctx context.Context, p api, cfg object, path string, body object, sn string) error {
	j := object{"site": cfg["api_url"], "path": path, "record": body}
	if sn != "" {
		j["serial"] = sn
	}
	if e := save(s.journal(), j, 65536); e != nil {
		return e
	}
	e := p.Register(ctx, path, body)
	var httpErr *stationcases.HTTPError
	if errors.As(e, &httpErr) && (httpErr.Status == 401 || httpErr.Status == 403) {
		j["rejected_status"] = httpErr.Status
		if err := save(s.journal(), j, 65536); err != nil {
			return err
		}
	}
	return e
}
func enrollmentValid(cfg object) error {
	if num(cfg["lab_id"]) < 1 || !text(cfg["project"], 80) || !nodeID.MatchString(str(cfg["node_id"])) {
		return bad("请设置工位节点、实验室和项目类型")
	}
	if v, ok := cfg["accept_dispatch"]; ok {
		if _, ok := v.(bool); !ok {
			return bad("自动调度设置无效")
		}
	}
	if origin := cfg["web_origin"]; origin != nil && origin != "" {
		if _, e := stationcases.NewPlatform(str(origin), "validate-origin"); e != nil {
			return bad("浏览器访问地址无效")
		}
	}
	return nil
}
func (s Station) Enroll(ctx context.Context, cfg object) (bool, error) {
	if cfg["lab_id"] == nil {
		return true, nil
	}
	if e := enrollmentValid(cfg); e != nil {
		return false, e
	}
	lock, e := s.lock(ctx)
	if e != nil {
		return false, e
	}
	defer lock.Close()
	saved, _, e := s.Read()
	if e != nil || revision(saved) != revision(cfg) {
		return false, changed
	}
	state, e := load(s.state())
	if e != nil {
		return false, e
	}
	selected, slots, e := current(cfg, state)
	if e != nil {
		return false, e
	}
	if len(slots) == 0 {
		return true, nil
	}
	if revision(active(cfg, selected)) != revision(slots) {
		return false, changed
	}
	p, e := s.platform(cfg)
	if e != nil {
		return false, e
	}
	j, e := s.pending()
	if e != nil {
		return false, e
	}
	target := pendingTarget(j, cfg, slots)
	if j != nil && target == nil {
		return false, conflict("请先核对原工位尚未确认的登记")
	}
	nodes, e := p.Rows(ctx, "/deviceNode/list", query(cfg))
	if e != nil {
		return false, e
	}
	var node object
	for _, n := range nodes {
		if n["originNodeId"] == cfg["node_id"] {
			if node != nil || n["namespaceId"] != cfg["lab_id"] || wrongOrigin(n, cfg) || num(n["id"]) < 1 {
				return false, conflict("节点、实验室或浏览器访问地址不一致")
			}
			node = n
		}
	}
	if node == nil {
		if j != nil {
			return false, nil
		}
		return false, s.submit(ctx, p, cfg, addNode, object{"namespaceId": cfg["lab_id"], "originNodeId": cfg["node_id"], "name": cfg["node_id"]}, "")
	}
	if target["node"] == true {
		if e = os.Remove(s.journal()); e != nil {
			return false, e
		}
	}
	a, e := readArchive(ctx, p, cfg, true)
	if e != nil {
		return false, e
	}
	if a.own == nil || a.own["id"] != node["id"] {
		return false, conflict("无法核对 TitanX 节点档案")
	}
	pending := str(target["slot"])
	keys := ordered(slots)
	if pending != "" {
		if obj(j["record"])["nodeId"] != node["id"] {
			return false, conflict("待确认的登记属于其他节点")
		}
		i := slices.Index(keys, pending)
		keys[0], keys[i] = keys[i], keys[0]
	}
	complete := true
	for _, k := range keys {
		sn := str(slots[k])
		board, e := a.registered(cfg, k, sn)
		if e != nil {
			return false, e
		}
		if board != nil {
			if k == pending {
				if e = os.Remove(s.journal()); e != nil {
					return false, e
				}
			}
			continue
		}
		live, e := a.live(cfg, k, sn)
		if e != nil {
			return false, e
		}
		if k == pending {
			return false, nil
		}
		if live == nil {
			complete = false
			continue
		}
		if live["decklabSerial"] == nil {
			usb := s.usb(ctx, sn)
			if usb == "" {
				complete = false
				continue
			}
			if usb != live["serial"] {
				return false, conflict("TitanX 上报的 USB 路径与本机板卡不符")
			}
		}
		project := cfg["project"]
		if v, ok := obj(cfg["projects"])[k]; ok {
			if !text(v, 80) {
				return false, invalidState
			}
			project = v
		}
		id := code(cfg, k)
		body := object{"nodeId": node["id"], "code": id, "name": id, "project": project, "remoteComserver": 100, "remoteCom": com(cfg, k), "noDispatch": cfg["accept_dispatch"] != true, "autoRecoverDisabled": true}
		return false, s.submit(ctx, p, cfg, addBoard, body, sn)
	}
	return complete, nil
}
