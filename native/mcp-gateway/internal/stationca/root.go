// Package stationca validates the single HTTPS root selected by the package
// builder. Endpoint CA bundles and runtime configuration have a different role.
package stationca

import (
	"bytes"
	"crypto/x509"
	"errors"
)

const MaxSize = 128 << 10

func ParseRoot(der []byte) (*x509.Certificate, error) {
	invalid := errors.New("expected a current, self-signed HTTPS root CA")
	if len(der) == 0 || len(der) > MaxSize {
		return nil, invalid
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil || !cert.IsCA || !cert.BasicConstraintsValid || !bytes.Equal(cert.RawIssuer, cert.RawSubject) ||
		cert.CheckSignatureFrom(cert) != nil {
		return nil, invalid
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	if _, err = cert.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		return nil, invalid
	}
	return cert, nil
}
