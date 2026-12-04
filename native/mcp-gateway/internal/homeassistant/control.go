// Package homeassistant checks and controls the one entity bound to a board slot.
package homeassistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/controllerhttp"
)

var (
	ErrState     = errors.New("Home Assistant entity unavailable")
	ErrReceipt   = errors.New("Home Assistant invalid service receipt")
	slotKey      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}/[0-4]$`)
	entityAction = regexp.MustCompile(`^(switch|button)\.[a-z0-9_]*board_([0-4])_(reset|fastboot_mode|power_on|power_off)$`)
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
)

type HTTPStatusError int

func (HTTPStatusError) Error() string { return "Home Assistant HTTP response error" }

type Target struct {
	Origin string `json:"origin"`
	Token  string `json:"token"`
	Key    string `json:"key"`
	Action string `json:"action"`
	Entity string `json:"entity"`
}

type Session struct {
	client        *controllerhttp.Client
	authorization string
	entity        string
	service       string
}

func (target Target) Valid() bool {
	if !target.validAuth() || !slotKey.MatchString(target.Key) {
		return false
	}
	match := entityAction.FindStringSubmatch(target.Entity)
	if match == nil || match[2] != target.Key[len(target.Key)-1:] {
		return false
	}
	return (match[3] == "reset" && target.Action == "reset") ||
		(match[3] == "fastboot_mode" && target.Action == "enter-download") ||
		(match[2] == "0" && ((match[3] == "power_on" && target.Action == "power-on") ||
			(match[3] == "power_off" && target.Action == "power-off")))
}

func (target Target) validAuth() bool {
	return controllerhttp.ValidOrigin(target.Origin, true) && utf8.RuneCountInString(target.Origin) <= 500 &&
		len(target.Token) <= 4096 && tokenPattern.MatchString(target.Token)
}

func Prepare(ctx context.Context, target Target) (*Session, error) {
	client, err := controllerhttp.NewWithIdleTimeout(target.Origin, "", 12*time.Second)
	if err != nil {
		return nil, err
	}
	match := entityAction.FindStringSubmatch(target.Entity)
	if match == nil {
		return nil, ErrState
	}
	service := "/api/services/switch/turn_on"
	if match[1] == "button" {
		service = "/api/services/button/press"
	}
	session := &Session{client: client, authorization: "Bearer " + target.Token, entity: target.Entity, service: service}
	value, err := session.request(ctx, http.MethodGet, "/api/states/"+target.Entity, nil)
	if err != nil {
		return nil, err
	}
	state, ok := value.(map[string]any)
	if !ok || state["entity_id"] != target.Entity || state["state"] == "unavailable" {
		return nil, ErrState
	}
	return session, nil
}

func (session *Session) request(ctx context.Context, method, path string, body []byte) (any, error) {
	response, err := session.client.Request(ctx, method, path, body, session.authorization)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, HTTPStatusError(response.StatusCode)
	}
	return controllerhttp.ReadLegacyJSON(response.Body)
}

// Execute issues one fixed service call after the supervisor persists issuance.
func (session *Session) Execute(ctx context.Context) error {
	body, err := json.Marshal(map[string]string{"entity_id": session.entity})
	if err != nil {
		return err
	}
	receipt, err := session.request(ctx, http.MethodPost, session.service, body)
	if err != nil {
		return err
	}
	if _, ok := receipt.([]any); !ok {
		return ErrReceipt
	}
	return nil
}
