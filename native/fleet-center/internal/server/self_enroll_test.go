package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/fleet-center/internal/store"
)

type enrollmentIssuer struct{}

func (enrollmentIssuer) Allowed(name string) bool {
	if strings.HasSuffix(name, ".stations.example.test") {
		return true
	}
	address, err := netip.ParseAddr(name)
	return err == nil && netip.MustParsePrefix("192.0.2.0/24").Contains(address)
}
func (enrollmentIssuer) ChainPEM() (string, string) { return "", "" }
func (enrollmentIssuer) Issue(_ string, names []string, now time.Time) (store.Certificate, error) {
	return store.Certificate{Names: names, Chain: "chain", Expires: now.Add(7 * 24 * time.Hour).Unix()}, nil
}

type enrollmentCall func(path, peer, token, body string, status int) map[string]any

func enrollmentCenter(t *testing.T, zone string) (*store.Store, enrollmentCall) {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "center.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	handler, err := New(db, Options{Port: "8900", NativeTLS: true, Issuer: enrollmentIssuer{},
		SelfEnrollProject: "firmware", SelfEnrollRanges: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/28")},
		EnrollmentProxies: []netip.Addr{netip.MustParseAddr("198.51.100.2")}, StationDNSZone: zone})
	if err != nil {
		t.Fatal(err)
	}
	return db, func(path, peer, token, body string, status int) map[string]any {
		t.Helper()
		request := httptest.NewRequest("POST", "https://127.0.0.1:8900/api/fleet/"+path, strings.NewReader(body))
		request.RemoteAddr = peer + ":52400"
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Forwarded-For", "192.0.2.6")
		request.Header.Set("X-Real-IP", "192.0.2.6")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s from %s got %d, want %d: %s", path, peer, response.Code, status, response.Body)
		}
		var value map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
}

func certificateNames(t *testing.T, call enrollmentCall, peer, token string) []string {
	t.Helper()
	var names []string
	for _, name := range call("station-certificate", peer, token, "{}", 200)["names"].([]any) {
		names = append(names, name.(string))
	}
	return names
}

func TestSelfEnrollmentUsesDirectPeerAndReservesName(t *testing.T) {
	ctx := context.Background()
	db, call := enrollmentCenter(t, "")

	first, second := strings.Repeat("a", 43), strings.Repeat("b", 43)
	input := `{"name":"ZhangSan","address":"192.0.2.6"}`
	call("self-enroll", "192.0.2.7", first, input, 403)
	call("self-enroll", "192.0.2.20", first, `{"name":"ZhangSan","address":"192.0.2.20"}`, 403)
	registered := call("self-enroll", "192.0.2.6", first, input, 200)["node_id"]
	if got := call("self-enroll", "192.0.2.6", first, input, 200)["node_id"]; got != registered {
		t.Fatalf("repeat registration returned %v instead of %v", got, registered)
	}
	if got := call("self-enroll", "198.51.100.2", first, input, 200)["node_id"]; got != registered {
		t.Fatalf("registration via trusted ingress returned %v instead of %v", got, registered)
	}
	if got := call("self-enroll", "192.0.2.7", second, `{"name":"zhangsan","address":"192.0.2.7"}`, 409)["error"]; got != "station-name-in-use" {
		t.Fatalf("duplicate name: %v", got)
	}
	// 192.0.2.20 may be signed but is outside the self-enrollment networks.
	call("station-certificate", "192.0.2.20", first, "{}", 403)
	names := call("station-certificate", "192.0.2.6", first, "{}", 200)["names"].([]any)
	if len(names) != 1 || names[0] != "192.0.2.6" {
		t.Fatalf("certificate names: %v", names)
	}

	node := registered.(string)
	domain := "zhangsan.stations.example.test"
	var conflict *store.Error
	if _, err := db.AssignCertificateNames(ctx, node, []string{domain}); !errors.As(err, &conflict) ||
		conflict.Code != "station-self-enrolled-address-required" {
		t.Fatalf("replacing the verified IP: %v", err)
	}
	if _, err := db.AssignCertificateNames(ctx, node, []string{domain, "192.0.2.6"}); err != nil {
		t.Fatal(err)
	}
	if got := call("self-enroll", "192.0.2.6", first, input, 200)["node_id"]; got != registered {
		t.Fatalf("repeat registration after assigning a domain returned %v", got)
	}
	names = call("station-certificate", "192.0.2.6", first, "{}", 200)["names"].([]any)
	if len(names) != 2 || names[0] != domain || names[1] != "192.0.2.6" {
		t.Fatalf("certificate names with operator domain: %v", names)
	}
	call("station-certificate", "192.0.2.20", first, "{}", 403)
	if _, err := db.AssignCertificateNames(ctx, node, nil); err != nil {
		t.Fatal(err)
	}
	call("station-certificate", "192.0.2.6", first, "{}", 403)
}

func TestSelfEnrolledStationNameFollowsItsAddress(t *testing.T) {
	ctx := context.Background()
	db, call := enrollmentCenter(t, "stations.example.test")
	resolve := func(name string) []string {
		t.Helper()
		addresses, found, err := db.StationAddresses(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return nil
		}
		var values []string
		for _, address := range addresses {
			values = append(values, address.String())
		}
		return values
	}
	same := func(got []string, want ...string) bool { return strings.Join(got, " ") == strings.Join(want, " ") }

	first, second, third := strings.Repeat("a", 43), strings.Repeat("b", 43), strings.Repeat("c", 43)
	domain := "zhangsan.stations.example.test"
	node := call("self-enroll", "192.0.2.6", first, `{"name":"ZhangSan","address":"192.0.2.6"}`, 200)["node_id"].(string)
	if got := certificateNames(t, call, "192.0.2.6", first); !same(got, domain, "192.0.2.6") {
		t.Fatalf("self-enrolled names: %v", got)
	}
	if got := resolve(domain); !same(got, "192.0.2.6") {
		t.Fatalf("DNS before the move: %v", got)
	}
	call("station-certificate", "192.0.2.6", first, `{"csr":"request"}`, 200)

	// The station now connects from another self-enrollment address.
	if got := certificateNames(t, call, "192.0.2.9", first); !same(got, domain, "192.0.2.9") {
		t.Fatalf("names after the move: %v", got)
	}
	if got := resolve(domain); !same(got, "192.0.2.9") {
		t.Fatalf("DNS after the move: %v", got)
	}
	// Only an address in the self-enrollment networks is accepted.
	call("station-certificate", "192.0.2.20", first, "{}", 403)
	// The old IP is not reserved: another station may use it right away,
	// although a certificate issued before the move still names it.
	lisi := "lisi.stations.example.test"
	call("self-enroll", "192.0.2.6", second, `{"name":"lisi","address":"192.0.2.6"}`, 200)
	if got := resolve(lisi); !same(got, "192.0.2.6") {
		t.Fatalf("a new station on the released IP: %v", got)
	}
	// DHCP swaps the two stations. Whoever connects from an IP now holds it;
	// the other station's record is stale until it reconnects.
	if got := certificateNames(t, call, "192.0.2.6", first); !same(got, domain, "192.0.2.6") {
		t.Fatalf("names after taking the other station's old IP: %v", got)
	}
	if got := resolve(lisi); len(got) != 0 {
		t.Fatalf("the moved station still points at its old IP: %v", got)
	}
	if got := certificateNames(t, call, "192.0.2.9", second); !same(got, lisi, "192.0.2.9") {
		t.Fatalf("names after the other station reconnects: %v", got)
	}
	if got := resolve(domain); !same(got, "192.0.2.6") {
		t.Fatalf("DNS after the swap: %v", got)
	}
	// An IP the operator added to a station is not claimed by another one.
	lisiNode := call("self-enroll", "192.0.2.9", second, `{"name":"lisi","address":"192.0.2.9"}`, 200)["node_id"].(string)
	if _, err := db.AssignCertificateNames(ctx, lisiNode, []string{lisi, "192.0.2.9", "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	if got := call("station-certificate", "192.0.2.10", first, "{}", 403)["error"]; got != "station-address-in-use" {
		t.Fatalf("moving onto another station's operator address: %v", got)
	}
	if got := resolve(domain); !same(got, "192.0.2.6") {
		t.Fatalf("DNS after a refused move: %v", got)
	}

	// A station whose first registration response was lost retries from its new address.
	if got := call("self-enroll", "192.0.2.11", first, `{"name":"zhangsan","address":"192.0.2.11"}`, 200)["node_id"]; got != node {
		t.Fatalf("retry after a move returned %v", got)
	}
	if got := resolve(domain); !same(got, "192.0.2.11") {
		t.Fatalf("DNS after the retried registration: %v", got)
	}

	// Operator-assigned names move with the station too.
	extra := "bench.stations.example.test"
	if _, err := db.AssignCertificateNames(ctx, node, []string{extra, "192.0.2.11", domain}); err != nil {
		t.Fatal(err)
	}
	if got := certificateNames(t, call, "192.0.2.12", first); !same(got, extra, "192.0.2.12", domain) {
		t.Fatalf("operator names after the move: %v", got)
	}
	if got := resolve(extra); !same(got, "192.0.2.12") {
		t.Fatalf("DNS for the operator name: %v", got)
	}

	// The managed name is reserved like the station name.
	if got := call("self-enroll", "192.0.2.13", third, `{"name":"bench","address":"192.0.2.13"}`, 409)["error"]; got != "station-name-in-use" {
		t.Fatalf("taking another station's domain: %v", got)
	}
	if resolve("bench2.stations.example.test") != nil {
		t.Fatal("an unassigned name resolved")
	}
	if err := db.RevokeNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if resolve(domain) != nil {
		t.Fatal("a retired station still resolves")
	}
	// A retired station's IP is free at once; its DNS names stay reserved.
	if got := call("self-enroll", "192.0.2.12", third, `{"name":"wangwu","address":"192.0.2.12"}`, 200); got["node_id"] == nil {
		t.Fatalf("enrolling on a retired station's IP: %v", got)
	}
	if got := call("self-enroll", "192.0.2.13", strings.Repeat("d", 43), `{"name":"zhangsan","address":"192.0.2.13"}`, 409)["error"]; got != "station-name-in-use" {
		t.Fatalf("reusing a retired station's name: %v", got)
	}
}

func TestStationEnrolledBeforeTheZoneReceivesItsDomain(t *testing.T) {
	ctx := context.Background()
	db, call := enrollmentCenter(t, "")
	token := strings.Repeat("a", 43)
	call("self-enroll", "192.0.2.6", token, `{"name":"zhangsan","address":"192.0.2.6"}`, 200)
	handler, err := New(db, Options{Port: "8900", NativeTLS: true, Issuer: enrollmentIssuer{},
		SelfEnrollProject: "firmware", SelfEnrollRanges: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/28")},
		StationDNSZone: "stations.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "https://127.0.0.1:8900/api/fleet/station-certificate", strings.NewReader("{}"))
	request.RemoteAddr = "192.0.2.6:52400"
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"names":["zhangsan.stations.example.test","192.0.2.6"]`) {
		t.Fatalf("backfilled names: %d %s", response.Code, response.Body)
	}
	if addresses, found, err := db.StationAddresses(ctx, "zhangsan.stations.example.test"); err != nil || !found ||
		len(addresses) != 1 || addresses[0].String() != "192.0.2.6" {
		t.Fatalf("backfilled DNS: %v %v %v", addresses, found, err)
	}
}

func TestSelfEnrolledStationCorrectsItsName(t *testing.T) {
	ctx := context.Background()
	db, call := enrollmentCenter(t, "stations.example.test")
	first, second := strings.Repeat("a", 43), strings.Repeat("b", 43)
	call("self-enroll", "192.0.2.6", first, `{"name":"tempreture","address":"192.0.2.6"}`, 200)
	call("station-certificate", "192.0.2.6", first, `{"csr":"request"}`, 200)
	call("self-enroll", "192.0.2.7", second, `{"name":"lisi","address":"192.0.2.7"}`, 200)

	if got := call("self-rename", "192.0.2.6", first, `{"name":"LiSi"}`, 409)["error"]; got != "station-name-in-use" {
		t.Fatalf("renaming onto another station: %v", got)
	}
	call("self-rename", "192.0.2.6", first, `{"name":"bad_name"}`, 400)
	if got := call("self-rename", "192.0.2.6", first, `{"name":"Temperature"}`, 200)["name"]; got != "temperature" {
		t.Fatalf("renamed to %v", got)
	}
	if got := certificateNames(t, call, "192.0.2.6", first); strings.Join(got, " ") != "temperature.stations.example.test 192.0.2.6" {
		t.Fatalf("names after the rename: %v", got)
	}
	if _, found, _ := db.StationAddresses(ctx, "tempreture.stations.example.test"); found {
		t.Fatal("the old name still resolves")
	}
	// The old DNS name is reserved while a certificate names it; the old
	// station name itself is free again.
	if got := call("self-enroll", "192.0.2.8", strings.Repeat("c", 43), `{"name":"tempreture","address":"192.0.2.8"}`, 409)["error"]; got != "station-name-in-use" {
		t.Fatalf("taking the reserved old DNS name: %v", got)
	}
	// Repeating the rename is harmless, and the station keeps re-enrolling under its new name.
	call("self-rename", "192.0.2.6", first, `{"name":"temperature"}`, 200)
	call("self-enroll", "192.0.2.6", first, `{"name":"temperature","address":"192.0.2.6"}`, 200)
	call("self-rename", "192.0.2.6", strings.Repeat("e", 43), `{"name":"other"}`, 401)
}
