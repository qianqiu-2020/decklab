package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/fleet-center/internal/maintenance"
	"decklab/fleet-center/internal/store"
)

func TestMaintainerTicketIsScopedToFreshOptInBoardAndPurpose(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(root, "center.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	project := func(name string) string {
		t.Helper()
		token, err := db.IssueProjectToken(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	const group = "fixture-project"
	owner, outside := project(group), project("other-project")
	invite, err := db.Invite(ctx, group, "personal")
	if err != nil {
		t.Fatal(err)
	}
	nodeToken := strings.Repeat("s", 43)
	node, err := db.Enroll(ctx, invite, store.Enrollment{Name: "fixture", Token: nodeToken})
	if err != nil {
		t.Fatal(err)
	}
	const station = "https://station.example.test:8443"
	if _, err := db.AssignCertificateNames(ctx, node, []string{"station.example.test"}); err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	data, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fixture.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: data}), 0600); err != nil {
		t.Fatal(err)
	}
	const origin = "https://center.example.test"
	signer, err := maintenance.Load(path, origin)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := New(db, Options{Port: "8900", NativeTLS: true, PublicOrigin: origin, Maintenance: signer})
	if err != nil {
		t.Fatal(err)
	}
	boolValue, present, model, connection := false, true, "Pico", "fixture-uart"
	sync := func(paused bool, caps []string, advertised string) {
		t.Helper()
		_, err := db.Sync(ctx, nodeToken, "", store.SyncRequest{Paused: &paused, MaintenanceOrigin: advertised, Receipts: []store.Receipt{},
			Resources: []store.ResourceInput{{ID: "board1", Serial: "EXAMPLE-BOARD", Model: &model, Connection: &connection,
				Available: &boolValue, Present: &present, Capabilities: caps}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path, token, body string, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	request := `{"node_id":"` + node + `","resource_id":"board1","purpose":"web"}`
	checkReason := func(status int, code, state string) {
		t.Helper()
		if got := call("POST", "/api/fleet/maintenance-tickets", owner, request, status)["error"]; got != code {
			t.Fatalf("maintenance error %v, want %s", got, code)
		}
		rows := call("GET", "/api/fleet/resources", owner, "", 200)["resources"].([]any)
		if got := rows[0].(map[string]any)["maintenance"]; got != state {
			t.Fatalf("maintenance status %v, want %s", got, state)
		}
	}
	sync(false, []string{"serial"}, station)
	checkReason(403, "station-maintenance-not-enabled", "disabled")
	sync(true, []string{"serial", store.MaintainerCapability}, station)
	checkReason(409, "maintenance-station-offline", "paused")
	sync(false, []string{"serial", store.MaintainerCapability}, "https://unassigned.example.test")
	checkReason(409, "maintenance-address-unavailable", "address-unavailable")
	sync(false, []string{"serial", store.MaintainerCapability}, station)
	call("POST", "/api/fleet/maintenance-tickets", outside, request, 404)
	call("POST", "/api/fleet/maintenance-tickets", nodeToken, request, 401)
	call("GET", "/api/fleet/maintenance-key", owner, "", 401)
	if key := call("GET", "/api/fleet/maintenance-key", nodeToken, "", 200)["public_key"]; key != signer.PublicKey() {
		t.Fatalf("station received a different public key: %v", key)
	}
	answer := call("POST", "/api/fleet/maintenance-tickets", owner, request, 200)
	parts := strings.Split(answer["ticket"].(string), ".")
	if len(parts) != 3 || parts[0] != "decklab-fleet-v1" {
		t.Fatal("unexpected ticket framing")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !ed25519.Verify(pub, []byte(strings.Join(parts[:2], ".")), signature) {
		t.Fatal("ticket signature invalid")
	}
	claimsData, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(claimsData, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["node_id"] != node || claims["serial"] != "EXAMPLE-BOARD" || claims["connection_id"] != connection ||
		claims["station_origin"] != station || claims["role"] != "maintainer" || claims["purpose"] != "web" || claims["issuer"] != origin ||
		claims["expires"].(float64)-claims["issued"].(float64) != 120 {
		t.Fatalf("ticket scope: %v", claims)
	}

	boolValue = true
	caps := []string{"serial", store.MaintainerCapability, store.LeaseMaintainerCapability}
	sync(false, caps, station)
	allocation := call("POST", "/api/fleet/allocations", owner,
		`{"request_id":"maintain-fixture","capabilities":["serial"]}`, 200)["allocation"].(map[string]any)
	id := allocation["id"].(string)
	leasedRequest := fmt.Sprintf(`{"node_id":%q,"resource_id":"board1","purpose":"mcp","allocation_id":%q}`, node, id)
	activePath := "/api/fleet/maintenance-allocations/" + id
	call("POST", "/api/fleet/maintenance-tickets", owner, leasedRequest, 409)
	paused := false
	pulse := store.SyncRequest{Paused: &paused, MaintenanceOrigin: station, Receipts: []store.Receipt{},
		Resources: []store.ResourceInput{{ID: "board1", Serial: "EXAMPLE-BOARD", Model: &model, Connection: &connection,
			Available: &boolValue, Present: &present, Capabilities: caps}}}
	delivered, err := db.Sync(ctx, nodeToken, "", pulse)
	if err != nil || len(delivered) != 1 || delivered[0].Kind != "claim" {
		t.Fatalf("claim was not delivered: %v (%v)", delivered, err)
	}
	pulse.Receipts = []store.Receipt{{CommandID: delivered[0].CommandID, Status: "ok", Result: map[string]any{}}}
	if _, err := db.Sync(ctx, nodeToken, "", pulse); err != nil {
		t.Fatal(err)
	}
	call("GET", activePath, owner, "", 401)
	call("GET", activePath, nodeToken, "", 200)
	call("POST", "/api/fleet/maintenance-tickets", outside, leasedRequest, 404)
	leased := call("POST", "/api/fleet/maintenance-tickets", owner, leasedRequest, 200)["ticket"].(string)
	leasedParts := strings.Split(leased, ".")
	scope, err := base64.RawURLEncoding.DecodeString(leasedParts[1])
	if err != nil || leasedParts[0] != "decklab-fleet-v2" ||
		json.Unmarshal(scope, &claims) != nil || claims["allocation_id"] != id || claims["purpose"] != "mcp" {
		t.Fatalf("allocation ticket scope: %v (%v)", claims, err)
	}
	call("POST", "/api/fleet/allocations/"+id+"/commands", owner,
		`{"request_id":"release-fixture","kind":"release","args":{}}`, 200)
	call("GET", activePath, nodeToken, "", 409)
	call("POST", "/api/fleet/maintenance-tickets", owner, leasedRequest, 409)
}
