package server

import (
	"crypto/sha256"
	"fmt"
	"net/http"

	"decklab/fleet-center/internal/store"
)

const StationCRLPath = "/api/fleet/station.crl"

// The header is a statement that the client has withdrawn its managed
// certificate. It grants no access: the existing bearer, node, state and
// enrollment checks remain mandatory. Old clients retain the DNS hold.
func (s *Server) releaseIssuer(r *http.Request) (store.CRLIssuer, error) {
	values := r.Header.Values("X-DeckLab-Release-Domain")
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) != 1 || values[0] != "1" {
		return nil, &store.Error{Status: 400, Code: "invalid-station-domain-release"}
	}
	if r.TLS == nil {
		return nil, &store.Error{Status: 403, Code: "station-domain-release-requires-tls"}
	}
	if s.options.StationDNSZone == "" {
		return nil, nil
	}
	return s.crl, nil
}

// A CRL is a signed public object. Do not require a browser session, node
// token or certificate whose revocation status is being checked.
func (s *Server) stationCRL(w http.ResponseWriter, r *http.Request) {
	der, err := s.store.StationCRL(r.Context(), s.crl)
	if err != nil {
		s.respond(w, nil, err)
		return
	}
	tag := fmt.Sprintf("\"%x\"", sha256.Sum256(der))
	w.Header().Set("ETag", tag)
	w.Header().Set("Content-Type", "application/pkix-crl")
	w.Header().Set("Cache-Control", "public, no-cache, must-revalidate")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(der)))
	if r.Method == http.MethodGet {
		_, _ = w.Write(der)
	}
}
