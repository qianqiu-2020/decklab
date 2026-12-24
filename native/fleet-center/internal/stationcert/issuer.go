// Package stationcert signs exact station addresses with the configured CA.
package stationcert

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/x509"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"decklab/fleet-center/internal/store"
)

type Issuer struct {
	chain         []*x509.Certificate
	key           crypto.Signer
	trust         string
	intermediate  string
	roots         *x509.CertPool
	intermediates *x509.CertPool
	networks      []netip.Prefix
	domains       []string
	crlURL        string
}

func Load(chainPath, keyPath string, ranges, suffixes []string) (*Issuer, error) {
	chain, err := os.ReadFile(chainPath)
	if err != nil {
		return nil, err
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	return load(chain, key, ranges, suffixes)
}

func load(chain, key []byte, ranges, suffixes []string) (*Issuer, error) {
	p := &Issuer{roots: x509.NewCertPool(), intermediates: x509.NewCertPool()}
	for _, candidate := range ranges {
		prefix, err := netip.ParsePrefix(candidate)
		if err != nil || prefix != prefix.Masked() {
			return nil, errors.New("invalid station CA address range")
		}
		p.networks = append(p.networks, prefix)
	}
	for _, value := range suffixes {
		name, err := store.CertificateName(value)
		if err != nil {
			return nil, errors.New("invalid station CA DNS suffix")
		}
		if _, err := netip.ParseAddr(name); err == nil {
			return nil, errors.New("DNS suffixes must be domain names")
		}
		p.domains = append(p.domains, name)
	}
	if len(p.networks)+len(p.domains) == 0 {
		return nil, errors.New("configure at least one station CA address range or DNS suffix")
	}
	for len(bytes.TrimSpace(chain)) > 0 {
		block, rest := pem.Decode(chain)
		if block == nil || block.Type != "CERTIFICATE" {
			return nil, errors.New("invalid station CA certificate chain")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.BasicConstraintsValid || !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 ||
			cert.MaxPathLen >= 0 && len(p.chain) > cert.MaxPathLen {
			return nil, errors.New("invalid station CA certificate chain")
		}
		p.chain = append(p.chain, cert)
		chain = rest
	}
	if len(p.chain) == 0 {
		return nil, errors.New("missing station CA certificate chain")
	}
	for index, cert := range p.chain {
		parent := p.chain[min(index+1, len(p.chain)-1)]
		if !bytes.Equal(cert.RawIssuer, parent.RawSubject) || cert.CheckSignatureFrom(parent) != nil {
			return nil, errors.New("invalid station CA parent certificate")
		}
		value := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
		if index+1 == len(p.chain) {
			p.roots.AddCert(cert)
			p.trust = value
		} else {
			p.intermediates.AddCert(cert)
			p.intermediate += value
		}
	}
	block, rest := pem.Decode(key)
	if block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("invalid station CA private key")
	}
	var decoded any
	var err error
	switch block.Type {
	case "PRIVATE KEY":
		decoded, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		decoded, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		decoded, err = x509.ParseECPrivateKey(block.Bytes)
	default:
		err = errors.New("unsupported key encoding")
	}
	signer, ok := decoded.(crypto.Signer)
	if err != nil || !ok {
		return nil, errors.New("invalid station CA private key")
	}
	pub, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil || !bytes.Equal(pub, p.chain[0].RawSubjectPublicKeyInfo) {
		return nil, errors.New("station CA private key does not match its certificate")
	}
	p.key = signer
	return p, nil
}

func (p *Issuer) ChainPEM() (string, string) { return p.trust, p.intermediate }

func (p *Issuer) Allowed(name string) bool {
	if address, err := netip.ParseAddr(name); err == nil {
		return slices.ContainsFunc(p.networks, func(prefix netip.Prefix) bool { return prefix.Contains(address) })
	}
	return slices.ContainsFunc(p.domains, func(suffix string) bool { return name == suffix || strings.HasSuffix(name, "."+suffix) })
}

var sanOID = asn1.ObjectIdentifier{2, 5, 29, 17}

func csrAddresses(request string) (*ecdsa.PublicKey, []string, bool) {
	block, rest := pem.Decode([]byte(request))
	if block == nil || block.Type != "CERTIFICATE REQUEST" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, nil, false
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil || len(csr.Extensions) != 1 || !csr.Extensions[0].Id.Equal(sanOID) {
		return nil, nil, false
	}
	key, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, nil, false
	}
	var general []asn1.RawValue
	rest, err = asn1.Unmarshal(csr.Extensions[0].Value, &general)
	if err != nil || len(rest) != 0 {
		return nil, nil, false
	}
	names := make([]string, 0, len(general))
	for _, entry := range general {
		if entry.Class != asn1.ClassContextSpecific || entry.IsCompound {
			return nil, nil, false
		}
		switch entry.Tag {
		case 2:
			names = append(names, string(entry.Bytes))
		case 7:
			addr, ok := netip.AddrFromSlice(entry.Bytes)
			if !ok {
				return nil, nil, false
			}
			names = append(names, addr.String())
		default:
			return nil, nil, false
		}
	}
	return key, names, true
}

func (p *Issuer) Issue(request string, names []string, now time.Time) (store.Certificate, error) {
	var empty store.Certificate
	if len(names) == 0 || slices.ContainsFunc(names, func(name string) bool { return !p.Allowed(name) }) {
		return empty, &store.Error{Status: 403, Code: "station-certificate-address-not-allowed"}
	}
	key, requested, ok := csrAddresses(request)
	if !ok || !slices.Equal(names, requested) {
		return empty, &store.Error{Status: 400, Code: "invalid-station-certificate-request"}
	}
	starts, expires := now.Add(-5*time.Minute), now.Add(7*24*time.Hour)
	for _, ca := range p.chain {
		if ca.NotBefore.After(starts) {
			starts = ca.NotBefore
		}
		if ca.NotAfter.Before(expires) {
			expires = ca.NotAfter
		}
	}
	if starts.After(now) || expires.Before(now.Add(time.Hour)) {
		return empty, &store.Error{Status: 503, Code: "station-certificate-issuer-expires"}
	}
	// The key identifier is a public key identifier and is not used as a signature.
	encoded, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		return empty, err
	}
	keyID := sha1.Sum(encoded)
	// Reserve the DER sign bit even after adding one to exclude zero.
	maxSerial := new(big.Int).Lsh(big.NewInt(1), 159)
	serial, err := rand.Int(rand.Reader, maxSerial.Sub(maxSerial, big.NewInt(1)))
	if err != nil {
		return empty, err
	}
	serial.Add(serial, big.NewInt(1))
	leaf := &x509.Certificate{SerialNumber: serial, NotBefore: starts, NotAfter: expires,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, SubjectKeyId: keyID[:]}
	if p.crlURL != "" {
		leaf.CRLDistributionPoints = []string{p.crlURL}
	}
	for _, name := range names {
		if ip := net.ParseIP(name); ip != nil {
			leaf.IPAddresses = append(leaf.IPAddresses, ip)
		} else {
			leaf.DNSNames = append(leaf.DNSNames, name)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, p.chain[0], key, p.key)
	if err != nil {
		return empty, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return empty, err
	}
	for _, name := range names {
		_, err := cert.Verify(x509.VerifyOptions{DNSName: name, Roots: p.roots, Intermediates: p.intermediates, CurrentTime: now})
		if err != nil {
			return empty, &store.Error{Status: 403, Code: "station-certificate-outside-issuer-constraints"}
		}
	}
	deck := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return store.Certificate{Chain: deck + p.intermediate, Root: p.trust, Expires: expires.Unix()}, nil
}
