package stationconfig

import (
	"decklab/mcp-gateway/internal/stationowner"
	"maps"
)

// Proposed resolves an uncommitted patch exactly as Load would after Commit.
// Callers must supply the expanded document, never a sidecar reference.
func Proposed(record Object) (*Snapshot, error) {
	if !valid(record) {
		return nil, ErrInvalid
	}
	s := &Snapshot{Saved: record, External: Object{}}
	if e := s.resolve(); e != nil {
		return nil, e
	}
	return s, nil
}

func (s *Snapshot) resolve() error {
	s.Documents = maps.Clone(ObjectAt(s.Saved, "documents"))
	for name, spec := range documents {
		if _, ok := s.Documents[name]; ok {
			continue
		}
		if p := s.Get(spec.env); p != "" {
			var value Object
			var e error
			if name == "agent_tokens" {
				// The Web service has always required private files for service tokens.
				var raw []byte
				raw, e = stationowner.ReadPrivate(p, spec.max)
				if e == nil {
					value, e = parse(raw)
				}
			} else {
				value, e = external(p, spec.max)
			}
			if e != nil {
				return e
			}
			s.Documents[name], s.External[name] = value, value
		}
	}
	s.Revision = Digest(Object{"saved": s.Saved, "external_documents": s.External})
	return nil
}

func DocumentLimit(name string) int64 { return documents[name].max }
