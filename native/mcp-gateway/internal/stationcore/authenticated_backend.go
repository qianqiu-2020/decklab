//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
)

// AuthenticatedBackend accepts only the supervisor's loopback TLS connection.
// The shutdown lease has a separate, single-purpose credential.
func AuthenticatedBackend(handler http.Handler, token, lease string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values("Authorization")
		authorized := func(expected string) bool {
			return r.TLS != nil && len(values) == 1 && len(expected) >= 32 && len(expected) <= 4096 &&
				strings.IndexFunc(expected, func(c rune) bool { return c < 33 || c > 126 }) < 0 &&
				subtle.ConstantTimeCompare([]byte(values[0]), []byte("Bearer "+expected)) == 1
		}
		host, _, e := net.SplitHostPort(r.RemoteAddr)
		local := e == nil && host == "127.0.0.1"
		valid := local && authorized(token)
		if r.URL.Path == "/api/local-update-lease" {
			valid = local && r.Method == http.MethodGet && token != lease && authorized(lease)
			if valid {
				r = r.WithContext(context.WithValue(r.Context(), updatePeerKey{}, true))
			}
		}
		if !valid {
			w.Header().Set("Connection", "close")
			respond(w, 401, object{"error": "backend authentication required", "code": "unauthorized"}, nil)
			return
		}
		r.Header.Del("Authorization")
		handler.ServeHTTP(w, r)
	})
}
