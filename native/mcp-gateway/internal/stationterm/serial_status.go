package stationterm

// EndSerialSetup restores the prompt from the new shell grid. Transfer frames
// use EndInternal instead because the final prompt can still be in flight.
func (s *Screen) EndSerialSetup(output string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.call("end_internal", Object{"output": output, "restore_prompt": true})
	delete(m, "log_prompt")
}
