package server

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"decklab/fleet-center/internal/stationcert"
	"decklab/fleet-center/internal/store"
)

const (
	testCenterOrigin = "https://center.example.test"
	testStationZone  = "stations.example.test"
	testStationCRL   = testCenterOrigin + "/api/fleet/station.crl"
)

type domainClient struct{ ip, token string }

type domainCenter struct {
	t       *testing.T
	db      *store.Store
	handler http.Handler
	ca      *x509.Certificate
}

func newDomainCenter(t *testing.T) *domainCenter {
	t.Helper()
	dir := t.TempDir()
	temporaryPEM := func(name, kind string, der []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		Subject: pkix.Name{CommonName: "Test station issuer"}, SerialNumber: big.NewInt(1),
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := stationcert.Load(temporaryPEM("ca.pem", "CERTIFICATE", raw), temporaryPEM("issuer.pem", "EC PRIVATE KEY", private),
		[]string{"192.0.2.0/24"}, []string{testStationZone})
	if err != nil {
		t.Fatal(err)
	}
	issuer, err = issuer.WithCRL(testStationCRL)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), filepath.Join(dir, "center.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	handler, err := New(db, Options{Port: "8900", NativeTLS: true, PublicOrigin: testCenterOrigin, Issuer: issuer,
		SelfEnrollProject: "firmware", SelfEnrollRanges: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}, StationDNSZone: testStationZone})
	if err != nil {
		t.Fatal(err)
	}
	return &domainCenter{t, db, handler, ca}
}

func (f *domainCenter) post(client domainClient, path string, payload envelope, status int, release ...string) envelope {
	f.t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(f.t.Context(), http.MethodPost, testCenterOrigin+"/api/fleet/"+path, bytes.NewReader(body))
	r.RemoteAddr = net.JoinHostPort(client.ip, "52400")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+client.token)
	for _, v := range release {
		r.Header.Add("X-DeckLab-Release-Domain", v)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	var response envelope
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		f.t.Fatalf("%s: HTTP %d: %v", path, w.Code, err)
	}
	if w.Code != status || status != 200 && response["domain_released"] == true {
		f.t.Fatalf("%s: HTTP %d, error %v, want %d", path, w.Code, response["error"], status)
	}
	return response
}

func (f *domainCenter) enroll(client domainClient, name string) string {
	f.t.Helper()
	out := f.post(client, "self-enroll", envelope{"name": name, "address": client.ip}, 200)
	id, _ := out["node_id"].(string)
	if id == "" {
		f.t.Fatal("missing registration ID")
	}
	return id
}

func (f *domainCenter) dns(name, ip string) {
	f.t.Helper()
	addrs, found, err := f.db.StationAddresses(f.t.Context(), name+"."+testStationZone)
	if err != nil || found != (ip != "") || found && (len(addrs) != 1 || addrs[0].String() != ip) {
		f.t.Fatalf("DNS for %s: %v, want %q, error %v", name, addrs, ip, err)
	}
}

func (f *domainCenter) certificate(client domainClient, name string) *x509.Certificate {
	f.t.Helper()
	domain := name + "." + testStationZone
	info := f.post(client, "station-certificate", envelope{}, 200)
	names, _ := info["names"].([]any)
	if !slices.Equal(names, []any{domain, client.ip}) || info["self_enrolled_name"] != name || info["crl_url"] != testStationCRL {
		f.t.Errorf("wrong certificate discovery for %s: %v", name, info)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		f.t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{domain}, IPAddresses: []net.IP{net.ParseIP(client.ip)}}, key)
	if err != nil {
		f.t.Fatal(err)
	}
	req := envelope{"csr": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr}))}
	chain, _ := f.post(client, "station-certificate", req, 200)["chain"].(string)
	block, _ := pem.Decode([]byte(chain))
	if block == nil || f.post(client, "station-certificate", req, 200)["chain"] != chain {
		f.t.Fatal("a lost response must replay the same certificate")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil || leaf.CheckSignatureFrom(f.ca) != nil || !slices.Equal(leaf.CRLDistributionPoints, []string{testStationCRL}) ||
		!slices.Equal(leaf.DNSNames, []string{domain}) || len(leaf.IPAddresses) != 1 || leaf.IPAddresses[0].String() != client.ip ||
		!key.PublicKey.Equal(leaf.PublicKey) {
		f.t.Fatalf("wrong station key, issuer, address, or revocation URL for %s", name)
	}
	return leaf
}

// Exercise the unauthenticated public distribution point, including its
// exact list of serials. Never infer revocation from a retired node alone.
func (f *domainCenter) crl(previous *big.Int, revoked ...*x509.Certificate) *big.Int {
	f.t.Helper()
	r := httptest.NewRequestWithContext(f.t.Context(), http.MethodGet, testStationCRL, nil)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/pkix-crl" {
		f.t.Fatalf("public CRL: HTTP %d, type %q", w.Code, w.Header().Get("Content-Type"))
	}
	// Exercise the outer dispatcher as well as the distribution handler.
	tag := w.Header().Get("ETag")
	if tag == "" || w.Header().Get("Content-Length") != strconv.Itoa(w.Body.Len()) {
		f.t.Fatal("incomplete CRL metadata")
	}
	for _, test := range []struct {
		method, url, conditional string
		status                   int
	}{
		{http.MethodHead, testStationCRL, "", 200},
		{http.MethodHead, testStationCRL, tag, 304},
		{http.MethodGet, testStationCRL, tag, 304},
		{http.MethodHead, testCenterOrigin + "/api/fleet/nodes", "", 405},
	} {
		req := httptest.NewRequestWithContext(f.t.Context(), test.method, test.url, nil)
		if test.conditional != "" {
			req.Header.Set("If-None-Match", test.conditional)
		}
		reply := httptest.NewRecorder()
		f.handler.ServeHTTP(reply, req)
		if reply.Code != test.status || reply.Body.Len() != 0 || test.status != 405 && reply.Header().Get("ETag") != tag ||
			test.status == 200 && reply.Header().Get("Content-Length") != w.Header().Get("Content-Length") {
			f.t.Fatalf("%s %s: HTTP %d, want %d and no body", test.method, test.url, reply.Code, test.status)
		}
	}
	list, err := x509.ParseRevocationList(w.Body.Bytes())
	now := time.Now()
	if err != nil || list.CheckSignatureFrom(f.ca) != nil || list.Number == nil || list.Number.Sign() < 0 ||
		previous != nil && list.Number.Cmp(previous) <= 0 || list.ThisUpdate.After(now) || !list.NextUpdate.After(now) ||
		len(list.RevokedCertificateEntries) != len(revoked) {
		f.t.Fatalf("expected a current, signed CRL with %d entries after %v: %v", len(revoked), previous, err)
	}
	want := map[string]bool{}
	for _, leaf := range revoked {
		want[leaf.SerialNumber.Text(16)] = true
	}
	for _, entry := range list.RevokedCertificateEntries {
		serial := entry.SerialNumber.Text(16)
		if !want[serial] || entry.RevocationTime.IsZero() || entry.RevocationTime.After(list.ThisUpdate) {
			f.t.Fatal("unexpected CRL serial or timestamp")
		}
		delete(want, serial)
	}
	return list.Number
}

func TestStationDomainRelease(t *testing.T) {
	first := domainClient{"192.0.2.6", strings.Repeat("a", 43)}
	second := domainClient{"192.0.2.7", strings.Repeat("b", 43)}
	third := domainClient{"192.0.2.8", strings.Repeat("c", 43)}
	const name = "desk-one"
	t.Run("public-list", func(t *testing.T) { newDomainCenter(t).crl(nil) })
	t.Run("clean-reinstall-same-ip", func(t *testing.T) {
		f := newDomainCenter(t)
		id := f.enroll(first, name)
		old := f.certificate(first, name)
		number := f.crl(nil)
		// A clean installation generates a fresh credential. The source
		// address alone does not let it replace an active registration.
		fresh := domainClient{first.ip, second.token}
		f.post(fresh, "self-enroll", envelope{"name": name, "address": fresh.ip}, 409)
		exit := envelope{"node_id": id}
		f.post(fresh, "unenroll", exit, 401, "1")
		f.dns(name, first.ip)
		if f.post(first, "unenroll", exit, 200, "1")["domain_released"] != true {
			t.Fatal("expected a domain release receipt")
		}
		f.dns(name, "")
		if next := f.enroll(fresh, name); next == id {
			t.Fatal("reinstalled station reused its old identity")
		}
		replacement := f.certificate(fresh, name)
		if old.SerialNumber.Cmp(replacement.SerialNumber) == 0 {
			t.Fatal("new registration reused a withdrawn serial")
		}
		f.post(first, "unenroll", exit, 200, "1")
		f.post(first, "station-certificate", envelope{}, 401)
		f.dns(name, fresh.ip)
		f.crl(number, old)
	})
	t.Run("rename-then-uninstall", func(t *testing.T) {
		f := newDomainCenter(t)
		a := f.enroll(first, name)
		old := f.certificate(first, name)
		f.dns(name, first.ip)
		rename := envelope{"name": "desk-new"}
		if out := f.post(first, "self-rename", rename, 200, "1"); out["name"] != "desk-new" || out["domain_released"] != true {
			t.Fatalf("managed domain not released on rename: %v", out)
		}
		f.dns(name, "")
		f.dns("desk-new", first.ip)
		number := f.crl(nil, old)
		f.certificate(first, "desk-new")
		b := f.enroll(second, name)
		if b == a {
			t.Fatal("reused original registration")
		}
		next := f.certificate(second, name)
		f.post(first, "self-rename", rename, 200, "1")
		f.dns(name, second.ip)
		f.crl(nil, old)
		exit := envelope{"node_id": b}
		out := f.post(second, "unenroll", exit, 200, "1")
		if out["domain_released"] != true || out["retired"] != true || out["node_id"] != b {
			t.Fatalf("managed domain not released on exit: %v", out)
		}
		f.dns(name, "")
		f.crl(number, old, next)
		c := f.enroll(third, name)
		if c == a || c == b {
			t.Fatal("reused retired registration")
		}
		f.certificate(third, name)
		// Receiving an old request again must never retire the new owner.
		f.post(second, "unenroll", exit, 200, "1")
		f.post(second, "station-certificate", envelope{}, 401)
		if f.enroll(third, name) != c {
			t.Fatal("lost the replacement registration")
		}
		f.dns(name, third.ip)
		f.dns("desk-new", first.ip)
		f.crl(nil, old, next)
	})
	for _, route := range []string{"self-rename", "unenroll"} {
		t.Run(route+"-invalid", func(t *testing.T) {
			f := newDomainCenter(t)
			id := f.enroll(first, name)
			f.certificate(first, name)
			body := envelope{"node_id": id}
			if route == "self-rename" {
				body = envelope{"name": "desk-new"}
			}
			f.post(second, route, body, 401, "1")
			for _, header := range [][]string{{"yes"}, {"1", "1"}, {"1, 1"}} {
				f.post(first, route, body, 400, header...)
			}
			f.post(second, "self-enroll", envelope{"name": name, "address": second.ip}, 409)
			f.dns(name, first.ip)
			f.crl(nil)
		})
		t.Run(route+"-legacy", func(t *testing.T) {
			f := newDomainCenter(t)
			id := f.enroll(first, name)
			f.certificate(first, name)
			body := envelope{"node_id": id}
			if route == "self-rename" {
				body = envelope{"name": "desk-new"}
			}
			if f.post(first, route, body, 200)["domain_released"] == true {
				t.Fatal("released without explicit support")
			}
			f.dns(name, "")
			if route == "self-rename" {
				f.post(second, "self-enroll", envelope{"name": name, "address": second.ip}, 409)
			} else {
				f.enroll(second, name)
				names, _ := f.post(second, "station-certificate", envelope{}, 200)["names"].([]any)
				if !slices.Equal(names, []any{second.ip}) {
					t.Fatalf("old certificate still reserves the domain: %v", names)
				}
			}
			f.dns(name, "")
		})
	}
}
