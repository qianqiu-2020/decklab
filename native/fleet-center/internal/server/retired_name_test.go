package server

import (
	"slices"
	"strings"
	"testing"
)

func TestUnenrollReleasesStationNameWithoutTransferringCertificate(t *testing.T) {
	for _, mode := range []string{"registered", "no-zone", "new-identity", "rename"} {
		t.Run(mode, func(t *testing.T) {
			zone := "stations.example.test"
			if mode == "no-zone" {
				zone = ""
			}
			db, call := enrollmentCenter(t, zone)
			old, next, other := strings.Repeat("a", 43), strings.Repeat("b", 43), strings.Repeat("c", 43)
			const address = "192.0.2.6"
			const domain = "desk-one.stations.example.test"
			const initial = `{"name":"Desk-One","address":"192.0.2.6"}`
			const replacement = `{"name":"desk-one","address":"192.0.2.7"}`
			id := call("self-enroll", address, old, initial, 200)["node_id"].(string)
			if mode != "registered" {
				call("station-certificate", address, old, `{"csr":"request"}`, 200)
			}
			if mode == "rename" {
				call("self-enroll", "192.0.2.7", next, `{"name":"temporary","address":"192.0.2.7"}`, 200)
			}
			call("self-enroll", "192.0.2.7", other, replacement, 409)
			body := `{"node_id":"` + id + `"}`
			call("unenroll", address, other, body, 401)
			call("unenroll", address, old, body, 200)
			call("self-enroll", address, old, initial, 409)
			if mode == "rename" {
				call("self-rename", "192.0.2.7", next, `{"name":"Desk-One"}`, 200)
			}
			current := call("self-enroll", "192.0.2.7", next, replacement, 200)["node_id"]
			if current == nil || current == id {
				t.Fatal("reused retired identity")
			}
			// A lost unenrollment response must never retire the new owner.
			call("unenroll", address, old, body, 200)
			call("station-certificate", address, old, "{}", 401)
			call("self-enroll", address, other, initial, 409)
			if got := call("self-enroll", "192.0.2.7", next, replacement, 200)["node_id"]; got != current {
				t.Fatal("registration not idempotent")
			}
			want := []string{"192.0.2.7"}
			if mode == "registered" {
				want = []string{domain, "192.0.2.7"}
			}
			if got := certificateNames(t, call, "192.0.2.7", next); !slices.Equal(got, want) {
				t.Fatalf("certificate names = %v, want %v", got, want)
			}
			issued := call("station-certificate", "192.0.2.7", next, `{"csr":"replacement"}`, 200)["names"].([]any)
			if len(issued) != len(want) || issued[0] != want[0] {
				t.Fatalf("issued %v, want %v", issued, want)
			}
			if _, found, err := db.StationAddresses(t.Context(), domain); err != nil || found != (mode == "registered") {
				t.Fatalf("managed DNS found=%t: %v", found, err)
			}
		})
	}
}
