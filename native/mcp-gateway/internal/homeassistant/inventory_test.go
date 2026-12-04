package homeassistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestReadRegistriesKeepsOrderedReadOnlyRequestsBoundToOnePeer(t *testing.T) {
	const fixtureToken = "fixture-token"
	commands := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/websocket" || req.Header.Get("Authorization") != "" {
			t.Error("unexpected registry route or authentication header")
			return
		}
		upgrader := websocket.Upgrader{}
		peer, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer peer.Close()
		_ = peer.SetReadDeadline(time.Now().Add(time.Second))
		if err := peer.WriteJSON(map[string]string{"type": "auth_required"}); err != nil {
			t.Error(err)
			return
		}
		var auth map[string]string
		if err := peer.ReadJSON(&auth); err != nil || auth["type"] != "auth" || auth["access_token"] != fixtureToken {
			t.Error("invalid registry authentication")
			return
		}
		if err := peer.WriteJSON(map[string]string{"type": "auth_ok"}); err != nil {
			t.Error(err)
			return
		}
		for index := 1; index <= 3; index++ {
			var command registryReply
			if err := peer.ReadJSON(&command); err != nil || command.ID != index {
				t.Error("registry command did not use the original sequence")
				return
			}
			commands <- command.Type
			message := registryReply{Type: "result", ID: command.ID, Success: true, Result: json.RawMessage(`[{"name":"display name"}]`)}
			if err := peer.WriteJSON(message); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	defer server.Close()
	var results []string
	err := ReadRegistries(t.Context(), Target{Origin: server.URL, Token: fixtureToken}, func(value json.RawMessage) error {
		results = append(results, string(value))
		return nil
	})
	if err != nil || len(results) != 3 || !slices.Equal(results, []string{`[{"name":"display name"}]`, `[{"name":"display name"}]`, `[{"name":"display name"}]`}) {
		t.Fatalf("unexpected readback %v, %v", results, err)
	}
	for _, expected := range []string{"config/area_registry/list", "config/device_registry/list", "config/entity_registry/list"} {
		if got := <-commands; got != expected {
			t.Fatalf("unexpected registry command %q", got)
		}
	}
}

func TestReadRegistriesPreservesDenialAndTotalDeadline(t *testing.T) {
	for _, tc := range []struct {
		name, firstReply string
		want             error
	}{
		{"denied", `{"type":"auth_invalid","message":"fixture-token"}`, ErrRegistryDenied},
		{"oversize", strings.Repeat("x", maxRegistryReply+1), errRegistry},
		{"deadline", "", errRegistry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				defer close(done)
				upgrader := websocket.Upgrader{}
				peer, err := upgrader.Upgrade(w, req, nil)
				if err != nil {
					return
				}
				defer peer.Close()
				if tc.firstReply != "" {
					_ = peer.WriteMessage(websocket.TextMessage, []byte(tc.firstReply))
					return
				}
				_ = peer.SetReadDeadline(time.Now().Add(time.Second))
				_, _, _ = peer.ReadMessage()
			}))
			defer server.Close()
			ctx := t.Context()
			if tc.firstReply == "" {
				short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				ctx = short
			}
			err := ReadRegistries(ctx, Target{Origin: server.URL, Token: "fixture-token"}, func(json.RawMessage) error {
				t.Error("denied or malformed registry must not be used")
				return nil
			})
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "fixture-token") {
				t.Fatalf("unexpected public error: %v", err)
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("inventory connection did not close")
			}
		})
	}
}
