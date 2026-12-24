package store

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"slices"
	"testing"
	"time"
)

// Keep this CA local to store tests. The production issuer uses store types.
type listIssuer struct {
	testNameIssuer
	cert   *x509.Certificate
	key    *ecdsa.PrivateKey
	serial int64
	broken bool
	url    string
}

func testListIssuer(t *testing.T) *listIssuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		Subject: pkix.Name{CommonName: "Station test issuer"}, SerialNumber: big.NewInt(100),
		NotBefore: time.Unix(1700000000, 0), NotAfter: time.Unix(1900000000, 0),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &listIssuer{key: key, cert: cert, url: "https://center.example.test/issuer.crl"}
}

func (p *listIssuer) CRLURL() string   { return p.url }
func (p *listIssuer) IssuerID() string { return fmt.Sprintf("%x", sha256.Sum256(p.cert.Raw)) }
func (p *listIssuer) Issued(c *x509.Certificate) bool {
	return !c.IsCA && c.CheckSignatureFrom(p.cert) == nil
}
func (p *listIssuer) Issue(_ string, names []string, now time.Time) (Certificate, error) {
	p.serial++
	c := &x509.Certificate{SerialNumber: big.NewInt(p.serial), NotBefore: now, NotAfter: now.Add(48 * time.Hour)}
	for _, name := range names {
		if _, err := netip.ParseAddr(name); err != nil {
			c.DNSNames = append(c.DNSNames, name)
		}
	}
	if p.url != "" {
		c.CRLDistributionPoints = []string{p.url}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Certificate{}, err
	}
	der, err := x509.CreateCertificate(rand.Reader, c, p.cert, &key.PublicKey, p.key)
	if err != nil {
		return Certificate{}, err
	}
	return Certificate{Chain: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), Expires: c.NotAfter.Unix()}, nil
}
func (p *listIssuer) RevocationList(n int64, now time.Time, entries []Revocation) ([]byte, error) {
	if p.broken {
		return nil, errors.New("signing failed")
	}
	crl := &x509.RevocationList{Number: big.NewInt(n), ThisUpdate: now, NextUpdate: now.Add(time.Hour)}
	for _, e := range entries {
		serial, ok := new(big.Int).SetString(e.Serial, 16)
		if !ok {
			return nil, errLeaf
		}
		crl.RevokedCertificateEntries = append(crl.RevokedCertificateEntries, x509.RevocationListEntry{SerialNumber: serial, RevocationTime: time.Unix(e.Revoked, 0)})
	}
	return x509.CreateRevocationList(rand.Reader, crl, p.cert, p.key)
}
func (p *listIssuer) check(t *testing.T, s *Store, want ...int64) int64 {
	t.Helper()
	der, err := s.StationCRL(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	crl, err := x509.ParseRevocationList(der)
	if err != nil || crl.CheckSignatureFrom(p.cert) != nil {
		t.Fatalf("invalid CRL: %v", err)
	}
	var got []int64
	for _, e := range crl.RevokedCertificateEntries {
		got = append(got, e.SerialNumber.Int64())
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("revoked %v, want %v", got, want)
	}
	return crl.Number.Int64()
}

func TestStationCRLAllRenewalsAndReassignment(t *testing.T) {
	ctx := t.Context()
	ca := testListIssuer(t)
	s, now, token, id := registerDeskWith(t, ca)
	initial := ca.check(t, s)
	policy := StationPolicy{Zone: nameZone}
	*now = now.Add(2 * time.Minute)
	csr := "renewal"
	for range 2 {
		if _, err := s.StationCertificate(ctx, token, deskIP, policy, &csr, ca); err != nil {
			t.Fatal(err)
		}
	}
	if ca.serial != 2 || ca.check(t, s) != initial {
		t.Fatal("unexpected retry or refresh")
	}
	_, released, err := s.RenameStation(ctx, token, "desk-two", nameZone, ca)
	if err != nil || !released {
		t.Fatalf("rename %v %v", released, err)
	}
	changed := ca.check(t, s, 1, 2)
	if changed <= initial {
		t.Fatal("stale CRL")
	}
	// Issue at once for both the renamed node and the replacement.
	if _, err := s.StationCertificate(ctx, token, deskIP, policy, &csr, ca); err != nil {
		t.Fatal(err)
	}
	replacement := credential()
	if _, err := s.SelfEnroll(ctx, "firmware", replacement, "desk-one", "192.0.2.19", nameZone); err != nil {
		t.Fatal(err)
	}
	c, err := s.StationCertificate(ctx, replacement, "192.0.2.19", policy, &csr, ca)
	if err != nil || !slices.Contains(c.Names, deskDomain) {
		t.Fatalf("replacement %v %v", c.Names, err)
	}
	if _, ok, err := s.RenameStation(ctx, token, "desk-two", nameZone, ca); err != nil || !ok || ca.check(t, s, 1, 2) != changed {
		t.Fatal("lost rename receipt")
	}
	if ok, err := s.UnenrollStation(ctx, token, id, nameZone, ca); err != nil || !ok {
		t.Fatalf("exit %v %v", ok, err)
	}
	final := ca.check(t, s, 1, 2, 3)
	if final <= changed {
		t.Fatal("old CRL re-used")
	}
	if err := s.PrepareStationCRL(ctx, ca); err != nil {
		t.Fatal(err)
	}
	if final != ca.check(t, s, 1, 2, 3) {
		t.Fatal("restart changed list")
	}
	*now = now.Add(31 * time.Minute)
	if ca.check(t, s, 1, 2, 3) <= final {
		t.Fatal("no CRL renewal")
	}
	// Publish at least one full list past expiry before removing an entry.
	*now = now.Add(49 * time.Hour)
	ca.check(t, s, 1, 2, 3)
	*now = now.Add(time.Hour)
	ca.check(t, s)
}

func TestStationCRLSigningFailureRollsBackRetirementAndRename(t *testing.T) {
	for _, leave := range []bool{false, true} {
		t.Run(fmt.Sprint(leave), func(t *testing.T) {
			ctx := t.Context()
			ca := testListIssuer(t)
			s, _, token, id := registerDeskWith(t, ca)
			n := ca.check(t, s)
			ca.broken = true
			var ok bool
			var err error
			if leave {
				ok, err = s.UnenrollStation(ctx, token, id, nameZone, ca)
			} else {
				_, ok, err = s.RenameStation(ctx, token, "desk-next", nameZone, ca)
			}
			if err == nil || ok {
				t.Fatal("released without signed list")
			}
			if n != ca.check(t, s) {
				t.Fatal("changed list after rollback")
			}
			c, err := s.StationCertificate(ctx, token, deskIP, StationPolicy{Zone: nameZone}, nil, ca)
			if err != nil || !slices.Contains(c.Names, deskDomain) || c.SelfEnrolledName != "desk-one" {
				t.Fatalf("lost station %v %v", c.Names, err)
			}
			if _, err := s.SelfEnroll(ctx, "firmware", credential(), "desk-one", "192.0.2.9", nameZone); err == nil {
				t.Fatal("stole name")
			}
			ca.broken = false
			if ok, err = s.UnenrollStation(ctx, token, id, nameZone, ca); err != nil || !ok {
				t.Fatal("unable to recover")
			}
			ca.check(t, s, 1)
		})
	}
}

func TestStationCRLLegacyAndDowngrade(t *testing.T) {
	ctx := t.Context()
	ca := testListIssuer(t)
	ca.url = ""
	// Simulate an old application without a leaf ledger.
	s, _, token, id := registerDeskWith(t, struct{ Issuer }{ca})
	ca.url = "https://center.example.test/issuer.crl"
	other := testListIssuer(t)
	if err := s.PrepareStationCRL(ctx, other); err != nil {
		t.Fatal(err)
	}
	other.check(t, s)
	if err := s.PrepareStationCRL(ctx, ca); err != nil {
		t.Fatal(err)
	}
	ca.check(t, s)
	// A temporarily downgraded process can retire the node and lose its
	// response cache. The next startup must still find the existing leaf.
	if _, err := s.db.ExecContext(ctx, "DELETE FROM station_certificates WHERE node=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE nodes SET revoked=1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareStationCRL(ctx, ca); err != nil {
		t.Fatal(err)
	}
	ca.check(t, s, 1)
	other.check(t, s)
	if _, err := s.StationCertificate(ctx, token, deskIP, StationPolicy{Zone: nameZone}, nil, ca); err == nil {
		t.Fatal("retired node still active")
	}
}

func TestStationCRLUnrecordedOrDifferentIssuerKeepsHold(t *testing.T) {
	for _, missing := range []bool{true, false} {
		ctx := t.Context()
		ca := testListIssuer(t)
		s, _, token, _ := registerDeskWith(t, ca)
		if missing {
			if _, err := s.db.ExecContext(ctx, "DELETE FROM station_leaves"); err != nil {
				t.Fatal(err)
			}
		} else {
			ca = testListIssuer(t)
		}
		if _, ok, err := s.RenameStation(ctx, token, "desk-two", nameZone, ca); err != nil || ok {
			t.Fatalf("unsafe release %v %v", ok, err)
		}
		_, err := s.SelfEnroll(ctx, "firmware", credential(), "desk-one", "192.0.2.8", nameZone)
		requireNameError(t, err, "station-name-in-use")
		ca.check(t, s)
	}
}

func TestOperatorWithdrawnDomainRequiresPublishedList(t *testing.T) {
	ctx := t.Context()
	ca := testListIssuer(t)
	s, now, token, id := registerDeskWith(t, ca)
	req := ReclaimRequest{NodeID: id, Project: "firmware", Name: "desk-one", LastSeen: now.Unix(), Zone: nameZone}
	getDigest := func() string {
		t.Helper()
		der, err := s.StationCRL(ctx, ca)
		if err != nil {
			t.Fatal(err)
		}
		return digest(string(der))
	}
	empty := getDigest()
	*now = now.Add(2 * time.Minute)
	csr := "second"
	if _, err := s.StationCertificate(ctx, token, deskIP, StationPolicy{Zone: nameZone}, &csr, ca); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Hour)
	req.Apply = true
	req.WithdrawnCRL = empty
	req.IssuingCA = ca.cert
	_, err := s.ReclaimStationName(ctx, req)
	requireNameError(t, err, "station-domain-retirement-required")
	if err := s.AuthenticateStation(ctx, token); err != nil {
		t.Fatal(err)
	}
	first := req
	first.WithdrawnCRL, first.IssuingCA = "", nil
	out, err := s.ReclaimStationName(ctx, first)
	if err != nil || !out.NameAvailable || out.DomainReservedUntil == 0 || out.DomainReleased {
		t.Fatal(out, err)
	}
	_, err = s.ReclaimStationName(ctx, req)
	requireNameError(t, err, "station-domain-crl-unconfirmed")
	req.WithdrawnCRL = getDigest()
	ca.check(t, s, 1, 2)
	for _, change := range []func(*ReclaimRequest){
		func(r *ReclaimRequest) { r.LastSeen-- },
		func(r *ReclaimRequest) { r.Name = "wrong" },
		func(r *ReclaimRequest) { r.Zone = "elsewhere.example.test" },
		func(r *ReclaimRequest) { r.Project = "test" },
		func(r *ReclaimRequest) { r.WithdrawnCRL = empty },
		func(r *ReclaimRequest) { r.IssuingCA = testListIssuer(t).cert },
	} {
		other := req
		change(&other)
		if _, err := s.ReclaimStationName(ctx, other); err == nil {
			t.Fatal("unsafe domain release")
		}
	}
	req.Apply = false
	out, err = s.ReclaimStationName(ctx, req)
	if err != nil || !out.DomainReleaseReady || out.DomainReleased || out.DomainReservedUntil == 0 {
		t.Fatal(out, err)
	}
	// Show that an older response does not satisfy the check after rollover.
	*now = now.Add(2 * time.Hour)
	req.Apply = true
	_, err = s.ReclaimStationName(ctx, req)
	requireNameError(t, err, "station-domain-crl-unconfirmed")
	req.WithdrawnCRL = getDigest()
	// A successor may already be temporarily registered with its IP alone.
	next := credential()
	if _, err := s.SelfEnroll(ctx, req.Project, next, req.Name, "192.0.2.20", req.Zone); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.StationAddresses(ctx, deskDomain); err != nil || found {
		t.Fatal("old DNS hold lost")
	}
	out, err = s.ReclaimStationName(ctx, req)
	if err != nil || out.NameAvailable || !out.DomainReleased || out.DomainReservedUntil != 0 {
		t.Fatal(out, err)
	}
	if c, err := s.StationCertificate(ctx, next, "192.0.2.20", StationPolicy{Zone: req.Zone}, &csr, ca); err != nil || !slices.Contains(c.Names, deskDomain) {
		t.Fatal("successor", err)
	}
	out, err = s.ReclaimStationName(ctx, req)
	if err != nil || out.NameAvailable || !out.DomainReleased {
		t.Fatal(out, err)
	}
	address, found, err := s.StationAddresses(ctx, deskDomain)
	if err != nil || !found || len(address) != 1 || address[0].String() != "192.0.2.20" {
		t.Fatal("replay affected successor")
	}
	ca.check(t, s, 1, 2)
}

func TestOperatorCRLCannotOmitEarlierRenewal(t *testing.T) {
	ctx := t.Context()
	ca := testListIssuer(t)
	s, now, token, id := registerDeskWith(t, ca)
	*now = now.Add(2 * time.Minute)
	csr := "second"
	if _, err := s.StationCertificate(ctx, token, deskIP, StationPolicy{Zone: nameZone}, &csr, ca); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UnenrollStation(ctx, token, id, nameZone, nil); err != nil {
		t.Fatal(err)
	}
	// Simulate an incomplete but otherwise correctly signed list.
	der, err := ca.RevocationList(2, *now, []Revocation{{Serial: "2", Revoked: now.Unix()}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO station_crls(issuer,number,issued,refresh,der) VALUES(?,?,?,?,?)", ca.IssuerID(), 2, now.Unix(), now.Add(time.Minute).Unix(), der); err != nil {
		t.Fatal(err)
	}
	req := ReclaimRequest{NodeID: id, Project: "firmware", Name: "desk-one", LastSeen: now.Add(-2 * time.Minute).Unix(), Zone: nameZone, Apply: true, WithdrawnCRL: digest(string(der)), IssuingCA: ca.cert}
	_, err = s.ReclaimStationName(ctx, req)
	requireNameError(t, err, "station-domain-crl-unconfirmed")
}
