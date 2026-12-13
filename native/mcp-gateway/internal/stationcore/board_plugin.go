//go:build decklab_registry_slice

package stationcore

func (s *Station) boardPlugins(r request) (int, object, error) {
	if !r.owner {
		return 403, nil, problem(403, "需要主访问凭证才能管理板控插件")
	}
	code, data := s.management.market.Request(s.ctx, &s.workers, s.config.Base, s.config.Version, r.data)
	return code, data, nil
}
