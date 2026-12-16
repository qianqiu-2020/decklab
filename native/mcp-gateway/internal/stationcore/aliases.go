//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"golang.org/x/text/cases"
)

const maxAliases = 1024

type aliasFile struct {
	Version int               `json:"version"`
	Ports   map[string]string `json:"ports"`
}

func portOK(port string) bool {
	return port != "" && len(port) <= 2048 && strings.IndexFunc(port, unicode.IsControl) < 0
}
func aliasOK(alias string) bool {
	return alias != "" && utf8.RuneCountInString(alias) <= 32 && strings.TrimSpace(alias) == alias && strings.IndexFunc(alias, unicode.IsControl) < 0
}
func readAliases(path string) (map[string]string, error) {
	raw, err := stationowner.ReadPrivate(path, maxAliases*2200)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var doc aliasFile
	if json.Unmarshal(raw, &doc) != nil || doc.Version != 1 || doc.Ports == nil || len(doc.Ports) > maxAliases {
		return nil, stationowner.ErrSettings
	}
	for k, v := range doc.Ports {
		if !portOK(k) || !aliasOK(v) {
			return nil, stationowner.ErrSettings
		}
	}
	return doc.Ports, nil
}

func aliasRevision(p map[string]string) string {
	if p == nil {
		p = map[string]string{}
	}
	return stationconfig.Digest(p)
}
func (s *Station) aliasPath() string { return filepath.Join(s.config.Base, "port-aliases.json") }
func (s *Station) portAliases() map[string]string {
	ports, _ := readAliases(s.aliasPath())
	s.hideSerialAliases(ports)
	return ports
}

func (s *Station) hideSerialAliases(ports map[string]string) {
	if hidden := s.hiddenSerial.Load(); hidden != nil {
		maps.DeleteFunc(ports, func(path, _ string) bool { return (*hidden)[serialPortName(path)] })
	}
}

// The user-facing alias allows 32 characters. The history request permits
// only 32 bytes, and a missing annotation must never prevent a binding.
func (s *Station) historyAlias(port string) string {
	alias := s.portAliases()[port]
	if len(alias) > 32 {
		return ""
	}
	return alias
}

func (s *Station) aliases(r request) (int, object, error) {
	if actor, ok := r.data["actor"]; !r.owner || ok && actor != "web" {
		return 0, nil, problem(403, "接口别名仅限主访问身份")
	}
	path := s.aliasPath()
	if r.data != nil {
		s.scan.Lock()
		defer s.scan.Unlock()
		lock, e := stationowner.AcquireFile(path + ".lock")
		if e != nil {
			return 0, nil, problem(503, "接口别名保存失败")
		}
		defer lock.Close()
	}
	ports, e := readAliases(path)
	if e != nil {
		return 0, nil, problem(503, "接口别名读取失败")
	}
	if r.data != nil {
		current := func() error {
			if s.degrading() || r.ctx.Err() != nil {
				return stationtask.ErrRegistryLost
			}
			return nil
		}
		if e = current(); e != nil {
			return 0, nil, e
		}
		if e = s.editAliases(ports, r.data); e != nil {
			return 0, nil, e
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if e = enc.Encode(aliasFile{1, ports}); e != nil || b.Len() > maxAliases*2200 {
			return 0, nil, problem(409, "接口别名数量已达上限")
		}
		if e = stationowner.ReplacePrivate(path, b.Bytes(), current); e != nil {
			if errors.Is(e, stationtask.ErrRegistryLost) {
				return 0, nil, e
			}
			return 0, nil, problem(503, "接口别名保存失败")
		}
	}
	// The revision must cover the full file, including aliases that will
	// reappear after an exclusion is removed.
	revision := aliasRevision(ports)
	s.hideSerialAliases(ports)
	return 200, object{"ports": ports, "revision": revision, "guarded": true}, nil
}

func uniquePorts(data any, seen map[string]bool) ([]string, bool) {
	list, ok := data.([]any)
	if !ok || len(list) > maxAliases {
		return nil, false
	}
	ports := make([]string, len(list))
	for i, item := range list {
		value, _ := item.(string)
		if !portOK(value) || seen[value] {
			return nil, false
		}
		seen[value] = true
		ports[i] = value
	}
	return ports, true
}

// A legacy page may label a path with no connection snapshot. Removal of
// historical names always requires the guarded protocol and an offline record.
func (s *Station) editAliases(ports map[string]string, d object) error {
	_, rev := d["revision"]
	_, remove := d["remove_ports"]
	_, multi := d["connection_ids"]
	_, one := d["connection_id"]
	guarded := rev || remove || multi || one
	live, history := map[string]string{}, map[string]bool{}
	managed := map[string]bool{}
	if guarded {
		if text(d, "revision") == "" {
			return problem(400, "缺少接口别名版本")
		}
		if text(d, "revision") != aliasRevision(ports) {
			return problem(409, "接口别名已更新，请刷新后重试")
		}
		rows, _ := s.views()
		for _, v := range rows {
			if v.live() {
				live[v.a.port.Key] = v.connection()
				managed[v.a.port.Key] = v.byPort()
			} else if v.b != nil {
				history[v.b.record.LastPath] = true
			}
		}
	}
	changed := problem(409, "接口接线已变化，请刷新后重试")
	fold := cases.Fold()
	if text(d, "action") == "number" {
		seen := map[string]bool{}
		keys, ok := uniquePorts(d["ports"], seen)
		if !ok || len(keys) == 0 {
			return problem(400, "接口编号列表无效")
		}
		if guarded {
			del, ok := uniquePorts(d["remove_ports"], seen)
			if !ok {
				return problem(400, "接口别名移除列表无效")
			}
			ids, ok := d["connection_ids"].([]any)
			if !ok || len(ids) != len(keys) {
				return problem(400, "接口编号需要当前可寻址的连接")
			}
			for i, key := range keys {
				id, _ := ids[i].(string)
				if id == "" || transientCOM.MatchString(key) && !managed[key] {
					return problem(400, "接口编号需要当前可寻址的连接")
				}
				if live[key] != id {
					return changed
				}
			}
			for _, key := range del {
				if !history[key] || live[key] != "" || ports[key] == "" || s.serialHidden(key) {
					return problem(409, "历史接口已变化，请刷新后重试")
				}
				delete(ports, key)
			}
		}
		for i, key := range keys {
			if s.serialHidden(key) {
				return changed
			}
			ports[key] = strconv.Itoa(i)
		}
		clear(seen)
		for _, value := range ports {
			alias := fold.String(value)
			if seen[alias] {
				return problem(409, "编号与保留的别名「"+value+"」冲突，请先修改或移除该别名")
			}
			seen[alias] = true
		}
	} else {
		key := text(d, "port")
		id, hasID := d["connection_id"].(string)
		if !portOK(key) || guarded && (!hasID || remove || multi) {
			return problem(400, "接口位置或连接编号无效")
		}
		if s.serialHidden(key) || guarded && live[key] != id {
			return changed
		}
		alias, ok := d["alias"].(string)
		alias = strings.TrimSpace(alias)
		if !ok || alias != "" && !aliasOK(alias) {
			return problem(400, "接口别名无效")
		}
		delete(ports, key)
		if alias != "" {
			for _, other := range ports {
				if fold.String(alias) == fold.String(other) {
					return problem(409, "别名「"+alias+"」已用于另一个接口")
				}
			}
			ports[key] = alias
		}
	}
	if len(ports) > maxAliases {
		return problem(409, "接口别名数量已达上限")
	}
	return nil
}
