package homeassistant

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

const inventoryTimeout = 12 * time.Second
const maxRegistryReply = 8 << 20

var ErrRegistryDenied = errors.New("Home Assistant rejected registry credentials or command")
var errRegistry = errors.New("Home Assistant registry response unavailable or invalid")

type registryReply struct {
	Type    string          `json:"type"`
	ID      int             `json:"id"`
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result"`
}

func (target Target) ValidInventory() bool {
	return target.validAuth() && target.Key == "" && target.Action == "" && target.Entity == ""
}

func readRegistryReply(peer *websocket.Conn) (registryReply, error) {
	var reply registryReply
	kind, raw, err := peer.ReadMessage()
	if err != nil || kind != websocket.TextMessage || !utf8.Valid(raw) || json.Unmarshal(raw, &reply) != nil {
		return reply, errRegistry
	}
	return reply, nil
}

// ReadRegistries uses the fixed read-only discovery commands. The caller
// receives each result without forwarding the authentication exchange.
func ReadRegistries(ctx context.Context, target Target, receive func(json.RawMessage) error) error {
	if !target.ValidInventory() {
		return errRegistry
	}
	ctx, cancel := context.WithTimeout(ctx, inventoryTimeout)
	defer cancel()
	endpoint, err := url.Parse(target.Origin)
	if err != nil {
		return errRegistry
	}
	if endpoint.Scheme == "https" {
		endpoint.Scheme = "wss"
	} else {
		endpoint.Scheme = "ws"
	}
	endpoint.Path = "/api/websocket"
	network := net.Dialer{Timeout: 5 * time.Second}
	dialer := websocket.Dialer{NetDialContext: network.DialContext, HandshakeTimeout: 5 * time.Second,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	peer, response, err := dialer.DialContext(ctx, endpoint.String(), nil)
	if err != nil {
		if response != nil {
			_ = response.Body.Close()
		}
		return errRegistry
	}
	defer peer.Close()
	stop := context.AfterFunc(ctx, func() { _ = peer.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if peer.SetReadDeadline(deadline) != nil || peer.SetWriteDeadline(deadline) != nil {
		return errRegistry
	}
	peer.SetReadLimit(maxRegistryReply)
	first, err := readRegistryReply(peer)
	if err != nil {
		return err
	}
	if first.Type != "auth_required" {
		return ErrRegistryDenied
	}
	if peer.WriteJSON(map[string]string{"type": "auth", "access_token": target.Token}) != nil {
		return errRegistry
	}
	auth, err := readRegistryReply(peer)
	if err != nil {
		return err
	}
	if auth.Type != "auth_ok" {
		return ErrRegistryDenied
	}
	for index, command := range [3]string{"config/area_registry/list", "config/device_registry/list", "config/entity_registry/list"} {
		id := index + 1
		if peer.WriteJSON(struct {
			ID   int    `json:"id"`
			Type string `json:"type"`
		}{id, command}) != nil {
			return errRegistry
		}
		reply, err := readRegistryReply(peer)
		if err != nil {
			return err
		}
		if reply.Type != "result" || reply.ID != id || !reply.Success || len(reply.Result) == 0 || reply.Result[0] != '[' {
			return ErrRegistryDenied
		}
		if err := receive(reply.Result); err != nil {
			return err
		}
	}
	return nil
}
