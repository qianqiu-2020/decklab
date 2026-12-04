// Package homeassistant checks and controls the one entity bound to a board slot.
package homeassistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/controllerhttp"
)

var (
	ErrState     = errors.New("Home Assistant entity unavailable")
	ErrReceipt   = errors.New("Home Assistant invalid service receipt")
	slotKey      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}/[0-4]$`)
	entityAction = regexp.MustCompile(`^(switch|button)\.[a-z0-9_]*board_([0-4])_(reset|fastboot_mode|power_on|power_off)$`)
	powerKey     = regexp.MustCompile(`^button\.([a-z0-9_]*board_0_power_key)$`)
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
	if powerKey.MatchString(target.Entity) {
		return target.Key[len(target.Key)-1:] == "0" && powerDuration(target.Action) > 0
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

func powerDuration(action string) int {
	switch action {
	case "wake":
		return 1
	case "power-on":
		return 3
	case "power-off":
		return 8
	default:
		return 0
	}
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
	power := powerKey.FindStringSubmatch(target.Entity)
	if match == nil && power == nil {
		return nil, ErrState
	}
	service := "/api/services/switch/turn_on"
	if power != nil || match[1] == "button" {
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
	if power != nil {
		if err := session.prepareDuration(ctx, "number."+power[1]+"_duration", powerDuration(target.Action)); err != nil {
			return nil, err
		}
	}
	return session, nil
}

func (session *Session) prepareDuration(ctx context.Context, entity string, seconds int) error {
	readDuration := func(ctx context.Context) (float64, error) {
		value, err := session.request(ctx, http.MethodGet, "/api/states/"+entity, nil)
		if err != nil {
			return 0, err
		}
		state, ok := value.(map[string]any)
		raw, isString := state["state"].(string)
		actual, err := strconv.ParseFloat(raw, 64)
		if !ok || state["entity_id"] != entity || !isString || err != nil {
			return 0, ErrState
		}
		return actual, nil
	}
	actual, err := readDuration(ctx)
	if err != nil || actual == float64(seconds) {
		return err
	}
	body, err := json.Marshal(map[string]any{"entity_id": entity, "value": seconds})
	if err != nil {
		return err
	}
	receipt, err := session.request(ctx, http.MethodPost, "/api/services/number/set_value", body)
	if err != nil {
		return err
	}
	if _, ok := receipt.([]any); !ok {
		return ErrReceipt
	}
	verify, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		actual, err := readDuration(verify)
		if err != nil || actual == float64(seconds) {
			return err
		}
		select {
		case <-verify.Done():
			return ErrState
		case <-ticker.C:
		}
	}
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
