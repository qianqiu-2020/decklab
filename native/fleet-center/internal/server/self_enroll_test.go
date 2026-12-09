package server

import (
	"context"
	"encoding/json"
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
	address, err := netip.ParseAddr(name)
	return err == nil && netip.MustParsePrefix("192.0.2.0/24").Contains(address)
}
func (enrollmentIssuer) ChainPEM() (string, string) { return "", "" }
func (enrollmentIssuer) Issue(_ string, names []string, _ time.Time) (store.Certificate, error) {
	return store.Certificate{Names: names}, nil
}

func TestSelfEnrollmentUsesDirectPeerAndReservesName(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "center.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	handler, err := New(db, Options{Port: "8900", NativeTLS: true, Issuer: enrollmentIssuer{},
		SelfEnrollProject: "firmware", SelfEnrollRanges: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/28")},
		EnrollmentProxies: []netip.Addr{netip.MustParseAddr("198.51.100.2")}})
	if err != nil {
		t.Fatal(err)
	}
	call := func(path, peer, token, body string, status int) map[string]any {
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
			t.Fatalf("%s got %d, want %d: %s", path, response.Code, status, response.Body)
		}
		var value map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}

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
	call("station-certificate", "192.0.2.7", first, "{}", 403)
	names := call("station-certificate", "192.0.2.6", first, "{}", 200)["names"].([]any)
	if len(names) != 1 || names[0] != "192.0.2.6" {
		t.Fatalf("certificate names: %v", names)
	}
}
