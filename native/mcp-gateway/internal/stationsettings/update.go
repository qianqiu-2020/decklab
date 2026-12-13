package stationsettings

// BeginUpdate shares the settings gate with restart and write admission.
// The caller must release it when the installer's connection closes.
func (s *Service) BeginUpdate() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.applying || s.writers != 0 {
		return false
	}
	s.applying = true
	return true
}
func (s *Service) EndUpdate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applying = false
}
