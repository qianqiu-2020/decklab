//go:build decklab_registry_slice && !linux

package stationcore

// RAM payload preparation uses Linux filesystem and initramfs tooling.
func (s *Station) ramReason(_ object, _ map[string]bool) string {
	return "内存启动需要 Linux 工位"
}
func (s *Station) startRAM(r request) (int, object, error) {
	return 409, nil, problem(409, "内存启动需要 Linux 工位")
}
