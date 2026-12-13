//go:build decklab_registry_slice

package stationartifact

import "slices"

// WithClaims serializes task ownership changes with file replacement and
// deletion. The journal rechecks the exact list in its own transaction.
func (s *Store) WithClaims(ids []string, releasing bool, commit func() error) error {
	sorted := slices.Sorted(slices.Values(ids))
	for _, id := range slices.Compact(sorted) {
		if !validID.MatchString(id) {
			return problem(409, "artifact reservation changed")
		}
		l := s.lock(id)
		defer s.unlock(id, l)
		if releasing && l.readers != 0 {
			return problem(409, "artifact is still being read")
		}
	}
	return commit()
}
