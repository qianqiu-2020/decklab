package stationcert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"testing"
	"time"

	"decklab/fleet-center/internal/store"
)

func TestStationIssuerRespectsIntermediateDNSAndIPConstraints(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	key := func() *ecdsa.PrivateKey {
		t.Helper()
		value, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	rootKey, childKey := key(), key()
	ca := func(serial int64, name string) *x509.Certificate {
		return &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name},
			NotBefore: now.Add(-time.Hour), NotAfter: now.Add(48 * time.Hour),
			BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	}
	issueCA := func(template, parent *x509.Certificate, subject, signer *ecdsa.PrivateKey) *x509.Certificate {
		t.Helper()
		der, err := x509.CreateCertificate(rand.Reader, template, parent, &subject.PublicKey, signer)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	root := ca(1, "test root")
	root.MaxPathLen = 1
	root = issueCA(root, root, rootKey, rootKey)
	child := ca(2, "test issuing CA")
	child.MaxPathLenZero = true
	child.PermittedDNSDomainsCritical = true
	child.PermittedDNSDomains = []string{".stations.example.test"}
	_, prefix, err := net.ParseCIDR("192.0.2.0/24")
	if err != nil {
		t.Fatal(err)
	}
	child.PermittedIPRanges = []*net.IPNet{prefix}
	child = issueCA(child, root, childKey, rootKey)
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: child.Raw}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root.Raw})...)
	marshaled, err := x509.MarshalECPrivateKey(childKey)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := load(chain, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: marshaled}),
		[]string{"192.0.2.0/24", "198.51.100.0/24"}, []string{"example.test"})
	if err != nil {
		t.Fatal(err)
	}
	issuer, err = issuer.WithCRL(testCRL)
	if err != nil {
		t.Fatal(err)
	}
	makeCSR := func(domain, address string) string {
		t.Helper()
		value, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
			DNSNames: []string{domain}, IPAddresses: []net.IP{net.ParseIP(address)}}, key())
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: value}))
	}
	for _, trial := range []struct{ domain, ip, wantError string }{
		{"edge.stations.example.test", "192.0.2.7", ""},
		{"stations.example.test", "192.0.2.7", "station-certificate-outside-issuer-constraints"},
		{"edge.stations.example.test", "198.51.100.7", "station-certificate-outside-issuer-constraints"},
		{"edge.other.test", "192.0.2.7", "station-certificate-address-not-allowed"},
	} {
		t.Run(trial.domain+"-"+trial.ip, func(t *testing.T) {
			cert, err := issuer.Issue(makeCSR(trial.domain, trial.ip), []string{trial.domain, trial.ip}, now)
			if trial.wantError != "" {
				var expected *store.Error
				if !errors.As(err, &expected) || expected.Code != trial.wantError {
					t.Fatalf("want %s, got %v", trial.wantError, err)
				}
				return
			}
			if err != nil || cert.Expires != child.NotAfter.Unix() || cert.Chain == "" || cert.Root == "" {
				t.Fatalf("certificate is absent or invalid: %v, expiry %d", err, cert.Expires)
			}
			parsed := parseLeaf(t, cert.Chain)
			if !issuer.Issued(parsed) || len(parsed.CRLDistributionPoints) != 1 || parsed.CRLDistributionPoints[0] != testCRL {
				t.Fatal("missing intermediate CA issuance or CRL address")
			}
			der, err := issuer.RevocationList(1, now, []store.Revocation{{Serial: parsed.SerialNumber.Text(16), Revoked: now.Unix()}})
			if err != nil {
				t.Fatal(err)
			}
			list, err := x509.ParseRevocationList(der)
			if err != nil || list.CheckSignatureFrom(child) != nil || list.CheckSignatureFrom(root) == nil {
				t.Fatal("the CRL must be signed by the direct issuing CA")
			}
			_, err = issuer.Issue(makeCSR(trial.domain, trial.ip), []string{trial.domain, "192.0.2.8"}, now)
			var denied *store.Error
			if !errors.As(err, &denied) || denied.Code != "invalid-station-certificate-request" {
				t.Fatalf("CSR with different station addresses was accepted: %v", err)
			}
		})
	}
}
