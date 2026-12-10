package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"decklab/fleet-center/internal/store"
)

func TestStationListFollowsZoneAndProjectAccess(t *testing.T) {
	ctx := context.Background()
	const zone = "stations.example.test"
	db, call := enrollmentCenter(t, zone)
	token := strings.Repeat("a", 43)
	call("self-enroll", "192.0.2.6", token, `{"name":"zhangsan","address":"192.0.2.6"}`, 200)

	// A station outside the zone, in another project.
	invite, err := db.Invite(ctx, "lab", "personal", "bench.example.test", "192.0.2.9")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Enroll(ctx, invite, store.Enrollment{Name: "Bench", Token: strings.Repeat("c", 43)}); err != nil {
		t.Fatal(err)
	}
	firmware, err := db.IssueProjectToken(ctx, "firmware")
	if err != nil {
		t.Fatal(err)
	}
	lab, err := db.IssueProjectToken(ctx, "lab")
	if err != nil {
		t.Fatal(err)
	}

	list := func(public bool, bearer string, status int) []store.Station {
		t.Helper()
		handler, err := New(db, Options{Port: "8900", NativeTLS: true, Issuer: enrollmentIssuer{},
			SelfEnrollProject: "firmware", SelfEnrollRanges: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/28")},
			StationDNSZone: zone, PublicStations: public})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest("GET", "https://127.0.0.1:8900/api/fleet/stations", nil)
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("station list returned %d, want %d: %s", response.Code, status, response.Body)
		}
		var reply struct {
			Zone     string
			Stations []store.Station
		}
		if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if status == 200 && reply.Zone != zone {
			t.Fatalf("zone: %q", reply.Zone)
		}
		return reply.Stations
	}
	one := func(stations []store.Station, name string) store.Station {
		t.Helper()
		if len(stations) != 1 || stations[0].Name != name {
			t.Fatalf("listed stations: %+v, want only %s", stations, name)
		}
		return stations[0]
	}

	list(false, "", 401)
	list(false, token, 401)
	bench := one(list(false, lab, 200), "Bench")
	if len(bench.Domains) != 1 || bench.Domains[0].Answered || bench.Domains[0].Name != "bench.example.test" {
		t.Fatalf("name outside the zone: %+v", bench)
	}
	for _, station := range []store.Station{one(list(false, firmware, 200), "zhangsan"), one(list(true, "", 200), "zhangsan")} {
		if len(station.Domains) != 1 || station.Domains[0] != (store.StationRecord{Name: "zhangsan." + zone, Answered: true}) ||
			!slices.Equal(station.Addresses, []string{"192.0.2.6"}) || station.CertificateExpires != 0 {
			t.Fatalf("before issuance: %+v", station)
		}
	}

	issued := call("station-certificate", "192.0.2.6", token, `{"csr":"request"}`, 200)
	station := one(list(true, "", 200), "zhangsan")
	if expires, ok := issued["expires"].(float64); !ok || station.CertificateExpires != int64(expires) {
		t.Fatalf("certificate end: %d, issued %v", station.CertificateExpires, issued["expires"])
	}

	// A name the operator adds waits for the next certificate.
	nodes, err := db.ProjectNodes(ctx, "firmware")
	if err != nil || len(nodes) != 1 {
		t.Fatalf("firmware nodes: %v %v", nodes, err)
	}
	if _, err := db.AssignCertificateNames(ctx, nodes[0].ID, []string{"zhangsan." + zone, "192.0.2.6", "bench." + zone}); err != nil {
		t.Fatal(err)
	}
	if station := one(list(true, "", 200), "zhangsan"); station.CertificateExpires != 0 || len(station.Domains) != 2 {
		t.Fatalf("after adding a name: %+v", station)
	}
	// Dropping the added name again shows the certificate that still covers the rest.
	if _, err := db.AssignCertificateNames(ctx, nodes[0].ID, []string{"zhangsan." + zone, "192.0.2.6"}); err != nil {
		t.Fatal(err)
	}
	if station := one(list(true, "", 200), "zhangsan"); station.CertificateExpires == 0 {
		t.Fatalf("after removing the added name: %+v", station)
	}

	// The new name has no certificate yet, and the retired one is not listed.
	call("self-rename", "192.0.2.6", token, `{"name":"lisi"}`, 200)
	station = one(list(true, "", 200), "lisi")
	if len(station.Domains) != 1 || station.Domains[0].Name != "lisi."+zone || station.CertificateExpires != 0 {
		t.Fatalf("after the rename: %+v", station)
	}
}

func TestPublicStationListNeedsAZone(t *testing.T) {
	db, _ := enrollmentCenter(t, "")
	if _, err := New(db, Options{Port: "8900", NativeTLS: true, PublicStations: true}); err == nil {
		t.Fatal("a public station list without a DNS zone was accepted")
	}
}
