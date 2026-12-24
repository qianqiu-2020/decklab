package stationcert

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"decklab/fleet-center/internal/store"
)

const testCRL = "https://center.example.test/api/fleet/stations.crl"

func testIssuer(t *testing.T, now time.Time, usage x509.KeyUsage) *Issuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		Subject: pkix.Name{CommonName: "test issuer"}, SerialNumber: big.NewInt(1),
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(2 * time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign | usage,
	}
	cert, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	p, err := load(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil, []string{"stations.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func testLeaf(t *testing.T, p *Issuer, now time.Time) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"desk.stations.example.test"}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: names}, key)
	if err != nil {
		t.Fatal(err)
	}
	result, err := p.Issue(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr})), names, now)
	if err != nil {
		t.Fatal(err)
	}
	return parseLeaf(t, result.Chain)
}

func parseLeaf(t *testing.T, chain string) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode([]byte(chain))
	if block == nil {
		t.Fatal("missing leaf")
	}
	parsed, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestCRLIssuerConfiguration(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	legacy := testIssuer(t, now, x509.KeyUsageCRLSign)
	active, err := legacy.WithCRL(testCRL)
	if err != nil {
		t.Fatal(err)
	}
	old := testLeaf(t, legacy, now)
	leaf := testLeaf(t, active, now)
	if legacy.CRLURL() != "" || len(old.CRLDistributionPoints) != 0 || active.CRLURL() != testCRL ||
		!slices.Equal(leaf.CRLDistributionPoints, []string{testCRL}) {
		t.Fatal("wrong CRL distribution points")
	}
	if active.IssuerID() != fmt.Sprintf("%x", sha256.Sum256(legacy.chain[0].Raw)) || !active.Issued(leaf) || !active.Issued(old) {
		t.Fatal("issuer must recognize its own prior leaves")
	}
	other := testIssuer(t, now, x509.KeyUsageCRLSign)
	if other.IssuerID() == active.IssuerID() || other.Issued(old) || active.Issued(nil) || active.Issued(active.chain[0]) {
		t.Fatal("a matching name alone cannot prove issuance")
	}
	old.RawIssuer = []byte("wrong issuer")
	if active.Issued(old) {
		t.Fatal("issuer name mismatch")
	}
	if _, err := legacy.RevocationList(1, now, nil); err == nil {
		t.Fatal("signed a CRL without enabling distribution")
	}
	unqualified := testIssuer(t, now, 0)
	testLeaf(t, unqualified, now)
	if _, err := unqualified.WithCRL(testCRL); err == nil {
		t.Fatal("allowed signing without the CRLSign usage")
	}
	other.chain[0].SubjectKeyId = nil
	if _, err := other.WithCRL(testCRL); err == nil {
		t.Fatal("accepted issuer without a subject key identifier")
	}
	for _, bad := range []string{"", "relative.crl", "https:///missing-host", "file:///test",
		"https://name@example.test/file.crl", testCRL + "?", testCRL + "#fragment", testCRL + "?data=1",
		"https://example.test:65536/file.crl", testCRL + "\n", testCRL + " ", testCRL + "路径"} {
		if _, err := legacy.WithCRL(bad); err == nil {
			t.Errorf("accepted invalid CRL URL %q", bad)
		}
	}
}

func TestStationRevocationList(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	base := testIssuer(t, now, x509.KeyUsageCRLSign)
	p, err := base.WithCRL("http://center.example.test:8080/stations.crl")
	if err != nil {
		t.Fatal(err)
	}
	// Two old registrations and their replacement can all cover the same
	// name. Both old serial numbers must be listed and the new one excluded.
	legacy, old, replacement := testLeaf(t, base, now), testLeaf(t, p, now), testLeaf(t, p, now)
	revoked := []store.Revocation{
		{Serial: legacy.SerialNumber.Text(16), Revoked: now.Unix()},
		{Serial: old.SerialNumber.Text(16), Revoked: now.Unix() + 1},
	}
	for i, step := range []struct {
		items     []store.Revocation
		at, until time.Time
	}{
		{nil, now, now.Add(time.Hour)},
		{revoked[:1], now.Add(time.Second), now.Add(time.Hour + time.Second)},
		{revoked, now.Add(90 * time.Minute), p.chain[0].NotAfter},
	} {
		n := int64(i + 1)
		data, err := p.RevocationList(n, step.at.Add(time.Millisecond), step.items)
		if err != nil {
			t.Fatal(err)
		}
		crl, err := x509.ParseRevocationList(data)
		if err != nil || crl.CheckSignatureFrom(p.chain[0]) != nil ||
			!bytes.Equal(crl.AuthorityKeyId, p.chain[0].SubjectKeyId) || !bytes.Equal(crl.RawIssuer, p.chain[0].RawSubject) ||
			crl.Number == nil || crl.Number.Cmp(big.NewInt(n)) != 0 || !crl.ThisUpdate.Equal(step.at) ||
			!crl.NextUpdate.Equal(step.until) || len(crl.RevokedCertificateEntries) != len(step.items) {
			t.Fatalf("incorrect list %d: %v", n, err)
		}
		for i, entry := range crl.RevokedCertificateEntries {
			if entry.SerialNumber.Cmp(replacement.SerialNumber) == 0 || entry.SerialNumber.Text(16) != step.items[i].Serial ||
				entry.RevocationTime.Unix() != step.items[i].Revoked {
				t.Fatal("incorrect leaf serial or revocation timestamp")
			}
		}
	}
	for _, bad := range [][]store.Revocation{
		{{Serial: "", Revoked: now.Unix()}}, {{Serial: "0", Revoked: now.Unix()}},
		{{Serial: "01", Revoked: now.Unix()}}, {{Serial: "-1", Revoked: now.Unix()}},
		{{Serial: "AB", Revoked: now.Unix()}}, {{Serial: "gg", Revoked: now.Unix()}},
		{{Serial: strings.Repeat("f", 41), Revoked: now.Unix()}}, {{Serial: "a", Revoked: 0}},
		{{Serial: "a", Revoked: now.Unix() + 1}}, {revoked[0], revoked[0]},
	} {
		if _, err := p.RevocationList(1, now, bad); err == nil {
			t.Fatalf("accepted malformed revocation set %#v", bad)
		}
	}
	for _, bad := range []time.Time{p.chain[0].NotAfter, p.chain[0].NotBefore.Add(-time.Second)} {
		if _, err := p.RevocationList(1, bad, nil); err == nil {
			t.Fatal("signed CRL outside issuer validity")
		}
	}
	if _, err := p.RevocationList(-1, now, nil); err == nil {
		t.Fatal("signed CRL with a negative number")
	}
}
