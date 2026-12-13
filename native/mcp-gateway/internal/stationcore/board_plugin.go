//go:build decklab_registry_slice

package stationcore

import "decklab/mcp-gateway/internal/stationboard"

func (s *Station) boardPlugins(r request) (int, object, error) {
	if !r.owner {
		return 403, nil, problem(403, "需要主访问凭证才能管理板控插件")
	}
	m := &s.management.market
	if r.data == nil {
		return 200, object{"available": stationboard.Supported(), "plugins": m.List(s.config.Base, s.config.Version)}, nil
	}
	if !stationboard.Supported() {
		return 409, nil, problem(409, "请在连接控制器的板卡后端安装插件")
	}
	if len(r.data) == 1 {
		reply, e := m.Queue(s.ctx, &s.workers, s.config.Base, s.config.Version, text(r.data, "id"))
		if e == nil {
			return 202, reply, nil
		}
	}
	return 400, nil, problem(400, "插件安装请求无效。请刷新页面后重试。")
}
