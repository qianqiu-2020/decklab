//go:build decklab_registry_slice && !linux && !darwin

package stationcore

func (s *Station) ramReason(_ object, _ map[string]bool) string {
	return "当前工位不支持内存启动"
}
func (s *Station) startRAM(r request) (int, object, error) {
	return 409, nil, problem(409, "当前工位不支持内存启动")
}
