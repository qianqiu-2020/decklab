//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFleetNativeClaimAndDelegation(t *testing.T) {
	f := apiStation(t, false)
	actor := "fleet/example/" + strings.Repeat("a", 32)
	delegate := "shared-agent/" + strings.Repeat("b", 16)
	var raw [32]byte
	rand.Read(raw[:])
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	lease := strings.Repeat("c", 32)
	target := object{"serial": "BOARD-1", "connection_id": f.a.id}
	call := func(route, who, header string, m object, want int) object {
		t.Helper()
		body := maps.Clone(target)
		maps.Copy(body, m)
		body["actor"] = who
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, "/api/"+route, bytes.NewReader(data))
		r.Header.Set("X-DeckLab-Actor", who)
		if header != "" {
			r.Header.Set("X-DeckLab-"+header, "1")
		}
		if who == delegate {
			r.Header.Set("X-DeckLab-Grant-Generation", "0")
		}
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		var result object
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || w.Code != want {
			t.Fatalf("route %s: HTTP %d, want %d: %s", route, w.Code, want, text(result, "error"))
		}
		return result
	}
	claim := object{"scope": "board", "ttl": 300, "fleet_claim": object{"id": lease, "token": token, "expires_before": time.Now().Unix() + 90}}
	call("input-claim", actor, "", claim, 403)
	call("input-claim", "web", "Fleet", claim, 403)
	answer := call("input-claim", actor, "Fleet", claim, 200)
	proof := answer["execution_lease"].(object)
	if proof["id"] != lease || proof["token"] != token {
		t.Fatal("collector changed station-generated lease proof")
	}
	borrowed := maps.Clone(proof)
	borrowed["delegate"] = delegate
	write := object{"data": "demo\r", "sid": "serial", "execution_lease": borrowed}
	call("session-send", delegate, "", write, 403)
	call("input-renew", delegate, "Fleet-Delegate", write, 403)
	f.expect(t, "")
	call("session-send", delegate, "Fleet-Delegate", write, 200)
	f.expect(t, "demo\r")
	call("input-release", actor, "Fleet", object{"scope": "board", "execution_lease": proof}, 200)
	call("session-send", delegate, "Fleet-Delegate", write, 423)
	f.expect(t, "")
}
