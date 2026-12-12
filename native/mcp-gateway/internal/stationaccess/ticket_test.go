//go:build decklab_registry_slice

package stationaccess

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestMaintenanceAudienceAndLifetime(t *testing.T) {
	pub, secret, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	node := strings.Repeat("a", 32)
	allocation := strings.Repeat("b", 32)
	const center = "https://center.example.test"
	const origin = "https://station.example.test"
	data := map[string]any{"version": 1, "issuer": center + ":443/", "project": "project", "node_id": node, "resource_id": "resource", "serial": "sample", "connection_id": "live", "station_origin": origin, "purpose": "mcp", "role": "maintainer", "nonce": encode(make([]byte, 24)), "issued": 1000, "expires": 1120}
	check := func(s string, n int64, want error) {
		t.Helper()
		got, e := VerifyTicket(s, encode(pub), center, origin, node, "mcp", time.Unix(n, 0))
		if e != want || e == nil && (got.Connection != "live" || got.Serial != "sample" || got.Expires != 1120 || got.Project != "project" || got.Allocation != "" && got.Allocation != allocation) {
			t.Fatalf("unexpected ticket decision: %v, wanted %v", e, want)
		}
	}
	sign := func(v string, raw []byte) string {
		msg := "decklab-fleet-v" + v + "." + encode(raw)
		return msg + "." + encode(ed25519.Sign(secret, []byte(msg)))
	}
	makeTicket := func(v string) string {
		raw, e := json.Marshal(data)
		if e != nil {
			t.Fatal(e)
		}
		return sign(v, raw)
	}
	v1 := makeTicket("1")
	check(v1, 985, nil)
	check(v1, 984, ErrExpired)
	check(v1, 1119, nil)
	check(v1, 1120, ErrExpired)
	check(v1+".", 1000, ErrTicket)
	check(strings.Replace(v1, ".", "..", 1), 1000, ErrTicket)
	check(makeTicket("2"), 1000, ErrTicket)
	data["version"] = 2
	data["allocation_id"] = allocation
	check(makeTicket("2"), 1000, nil)
	check(makeTicket("1"), 1000, ErrTicket)
	raw, _ := json.Marshal(data)
	check(sign("2", append([]byte(`{"serial":"sample",`), raw[1:]...)), 1000, ErrTicket)
	for k, v := range map[string]any{"purpose": "web", "role": "operator", "node_id": allocation, "issued": 999, "expires": 1121, "version": json.Number("2.0"), "serial": "board\n", "resource_id": true, "project": "", "station_origin": center, "issuer": origin, "nonce": "bad", "allocation_id": "wrong", "unexpected": nil} {
		prior, ok := data[k]
		data[k] = v
		t.Logf("checking invalid %s", k)
		check(makeTicket("2"), 1000, ErrTicket)
		if ok {
			data[k] = prior
		} else {
			delete(data, k)
		}
	}
	data["issued"], data["expires"] = int64(math.MinInt64), int64(math.MaxInt64)
	check(makeTicket("2"), 1000, ErrTicket)
}
