package stationcert

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"time"

	"decklab/fleet-center/internal/store"
)

// WithCRL returns a new issuer so existing configurations and in-flight
// requests are unaffected. Only the operator chooses the distribution URL.
func (p *Issuer) WithCRL(address string) (*Issuer, error) {
	ca := p.chain[0]
	if ca.KeyUsage&x509.KeyUsageCRLSign == 0 || len(ca.SubjectKeyId) == 0 {
		return nil, errors.New("station CA requires CRL signing usage and a subject key identifier")
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" ||
		u.User != nil || u.Path == "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(address, "#") ||
		strings.HasSuffix(u.Host, ":") || u.String() != address {
		return nil, errors.New("invalid station CRL distribution URL")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("invalid station CRL distribution port")
		}
	}
	out := *p
	out.crlURL = address
	return &out, nil
}

func (p *Issuer) CRLURL() string { return p.crlURL }

// IssuerID separates the serial number spaces of different signing CAs.
func (p *Issuer) IssuerID() string { return fmt.Sprintf("%x", sha256.Sum256(p.chain[0].Raw)) }

// Issued checks the direct signer of a parsed historical leaf. This is
// for revocation bookkeeping and does not establish current TLS validity.
func (p *Issuer) Issued(leaf *x509.Certificate) bool {
	ca := p.chain[0]
	return leaf != nil && !leaf.IsCA && bytes.Equal(leaf.RawIssuer, ca.RawSubject) &&
		leaf.CheckSignatureFrom(ca) == nil
}

// RevocationList signs one full issuer-scoped snapshot. The store allocates
// the monotonic number. Never silently omit a malformed revocation.
func (p *Issuer) RevocationList(number int64, now time.Time, entries []store.Revocation) ([]byte, error) {
	if p.crlURL == "" || number < 0 {
		return nil, errors.New("station CRL unavailable or invalid number")
	}
	now = now.UTC().Truncate(time.Second)
	next := now.Add(time.Hour)
	for _, ca := range p.chain {
		if now.Before(ca.NotBefore) || !now.Before(ca.NotAfter) {
			return nil, errors.New("station CRL outside CA validity")
		}
		if ca.NotAfter.Before(next) {
			next = ca.NotAfter
		}
	}
	crl := &x509.RevocationList{Number: big.NewInt(number), ThisUpdate: now, NextUpdate: next}
	seen := make(map[string]bool, len(entries))
	for _, r := range entries {
		if len(r.Serial) > 40 || seen[r.Serial] || r.Revoked <= 0 || r.Revoked > now.Unix() {
			return nil, errors.New("invalid station CRL entry")
		}
		serial, ok := new(big.Int).SetString(r.Serial, 16)
		if !ok || serial.Sign() <= 0 || serial.BitLen() > 159 || serial.Text(16) != r.Serial {
			return nil, errors.New("invalid station certificate serial")
		}
		seen[r.Serial] = true
		crl.RevokedCertificateEntries = append(crl.RevokedCertificateEntries, x509.RevocationListEntry{
			SerialNumber: serial, RevocationTime: time.Unix(r.Revoked, 0).UTC(),
		})
	}
	issuer := p.chain[0]
	der, err := x509.CreateRevocationList(rand.Reader, crl, issuer, p.key)
	if err != nil {
		return nil, err
	}
	signed, err := x509.ParseRevocationList(der)
	if err != nil || signed.CheckSignatureFrom(issuer) != nil {
		return nil, errors.New("station CRL signature check failed")
	}
	return der, nil
}
