//go:build decklab_registry_slice

package stationweb

import (
	"crypto/x509"
	"errors"
	"net/http"
	"strconv"
)

// LocalHTTPS uses only the supervisor's per-run trust root. No private key
// or bearer has to pass through the workstation settings file.
func LocalHTTPS(port int, token string, roots *x509.CertPool) (*Link, error) {
	if roots == nil || port < 1 || port > 65535 {
		return nil, errors.New("invalid Windows station endpoint")
	}
	l, e := loopbackHTTPS("https://127.0.0.1:"+strconv.Itoa(port), token, "")
	if e != nil {
		return nil, e
	}
	l.transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	return l, nil
}
