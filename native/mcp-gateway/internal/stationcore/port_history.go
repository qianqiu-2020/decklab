//go:build decklab_registry_slice

package stationcore

import (
	"maps"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationtask"
	"golang.org/x/text/cases"
)

func (s *Station) portHistory(r request) (object, error) {
	q := r.q
	port, serial, alias := q.Get("port"), q.Get("serial"), q.Get("alias")
	raw := q.Get("limit")
	limit, err := number(raw, 200, 1, 500)
	if err != nil || len(raw) > 4 || strings.ContainsFunc(raw, func(c rune) bool { return c < '0' || c > '9' }) {
		return nil, problem(400, "接口历史查询参数无效")
	}
	n := 0
	for _, v := range []string{port, serial, alias} {
		if v != "" {
			n++
		}
	}
	if n != 1 {
		return nil, problem(400, "请指定接口别名、接口或序列号之一")
	}
	denied := problem(403, "接口历史查询未授权")
	var pinned view
	if !r.owner {
		if !r.scoped || serial == "" {
			return nil, denied
		}
		if r.connection != "" {
			pinned, err = s.selectView("", serial, r.connection)
			if err != nil || !pinned.live() {
				return nil, denied
			}
		} else if r.actor == "web" {
			return nil, denied
		}
	}
	if alias != "" {
		aliases, e := readAliases(s.aliasPath())
		if e != nil {
			return nil, problem(503, "接口别名读取失败")
		}
		fold := cases.Fold()
		for _, path := range slices.Sorted(maps.Keys(aliases)) {
			if fold.String(aliases[path]) == fold.String(alias) {
				port = path
				break
			}
		}
		if port == "" {
			return object{"intervals": []object{}}, nil
		}
	}
	reply, e := s.registry.PortHistory(r.ctx, stationtask.PortHistoryRequest{Port: port, Serial: serial, Limit: int(limit)})
	if r.connection != "" && !s.current(pinned) {
		return nil, denied
	}
	if e != nil {
		return nil, e
	}
	return object{"intervals": reply.Intervals}, nil
}
