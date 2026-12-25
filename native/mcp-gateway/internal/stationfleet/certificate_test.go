//go:build decklab_registry_slice

package stationfleet

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func sampleIssuer(t *testing.T) func(object, string, int64, time.Duration, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	checked(t, err)
	now := time.Now().UTC().Truncate(time.Second)
	root := &x509.Certificate{Subject: pkix.Name{CommonName: "Fixture issuer"}, SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(5 * 24 * time.Hour), PermittedDNSDomains: []string{"example.test"}, PermittedDNSDomainsCritical: true}
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	checked(t, err)
	root, err = x509.ParseCertificate(rootDER)
	checked(t, err)
	return func(answer object, csr string, count int64, lifetime time.Duration, crl string) {
		block, _ := pem.Decode([]byte(csr))
		if block == nil {
			t.Error("invalid CSR")
			return
		}
		request, e := x509.ParseCertificateRequest(block.Bytes)
		if e != nil || request.CheckSignature() != nil || len(request.Extensions) != 1 || len(request.IPAddresses) != 1 || len(request.DNSNames) != 1 {
			t.Error("incorrect CSR")
			return
		}
		end := now.Add(lifetime)
		leaf := &x509.Certificate{SerialNumber: big.NewInt(count + 1), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, NotBefore: now.Add(-time.Minute), NotAfter: end, IPAddresses: request.IPAddresses, DNSNames: request.DNSNames}
		if crl != "" {
			leaf.CRLDistributionPoints = []string{crl}
		}
		der, e := x509.CreateCertificate(rand.Reader, leaf, root, request.PublicKey, key)
		if e != nil {
			t.Error(e)
			return
		}
		answer["root"] = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER}))
		answer["chain"] = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
		answer["expires"] = end.Unix()
	}
}

func TestFleetManagedCertificateLifecycle(t *testing.T) {
	sign := sampleIssuer(t)
	var response atomic.Int32
	var issued atomic.Int64
	flags := []string{"192.0.2.4", "desk.example.test"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := response.Load(); status > 0 {
			w.WriteHeader(int(status))
			return
		}
		m := fixtureBody(t, r)
		answer := object{"names": flags}
		if csr := str(m, "csr"); csr != "" {
			count := issued.Add(1)
			lifetime := 48 * time.Hour
			if count == 1 {
				lifetime = 12 * time.Hour
			}
			sign(answer, csr, count, lifetime, "")
		}
		json.NewEncoder(w).Encode(answer)
	}))
	defer server.Close()
	n := testNode(t, t.TempDir(), nil)
	n.defaults = trusted(server)
	cfg := settings{Enrolled: true, ID: newID(), Token: token(40), Center: server.URL}
	checked(t, n.save(t.Context(), cfg))
	m := manager{node: n, port: 8443, path: filepath.Join(n.base, "web-tls", "center-server.pem"), automatic: true}
	for _, count := range []int64{1, 2, 2} {
		m.refresh(t.Context())
		c, status := n.Active()
		if status != "active" || c == nil || n.PublicOrigin() != "https://desk.example.test:8443" || issued.Load() != count {
			t.Fatalf("invalid certificate status %s after %d issuances", status, issued.Load())
		}
	}
	response.Store(503)
	m.refresh(t.Context())
	if c, status := n.Active(); c == nil || status != "retrying" {
		t.Fatal("lost valid certificate on retryable error")
	}
	response.Store(403)
	m.refresh(t.Context())
	if c, status := n.Active(); c != nil || status != "address-not-assigned" || n.PublicOrigin() != "" {
		t.Fatal("revoked certificate still active")
	}
}

func TestManagedListenerOrigins(t *testing.T) {
	names := []string{"desk.example.test", "192.0.2.4", "192.0.2.5"}
	addresses, err := origins(names, 8443)
	checked(t, err)
	c := &Certificate{certificateRecord: certificateRecord{Names: names}, Origins: addresses}
	for _, tc := range []struct{ bound, want []string }{
		{nil, nil},
		{[]string{"127.0.0.1"}, nil},
		{[]string{"192.0.2.6"}, nil},
		{[]string{"127.0.0.1", "192.0.2.5"}, addresses[2:]},
		{[]string{"192.0.2.4", "192.0.2.5"}, addresses},
		{[]string{"0.0.0.0"}, addresses},
	} {
		if got := listeningOrigins(c, tc.bound); !slices.Equal(got, tc.want) {
			t.Errorf("bound %v: got %v, want %v", tc.bound, got, tc.want)
		}
	}
}
