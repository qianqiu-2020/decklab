// Package spacemitbmc observes and controls the configured board after verifying its identity.
package spacemitbmc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/controllerhttp"
)

var (
	ErrMappingChanged = errors.New("BMC board mapping changed")
	boardName         = regexp.MustCompile("^[A-Za-z0-9_-]{1,100}$")
	usbPort           = regexp.MustCompile(`^[1-9][0-9]*-[1-9][0-9]*(\.[1-9][0-9]*)*$`)
	resetTypes        = map[string]string{"reset": "ForceRestart", "power-on": "PowerOn", "power-off": "PowerOff"}
)

type Target struct {
	Origin         string `json:"origin"`
	Board          string `json:"board"`
	ModuleIndex    int    `json:"module_index"`
	USBPort        string `json:"usb_port"`
	ExpectedSerial string `json:"expected_serial,omitempty"`
	CAFile         string `json:"ca_file"`
	Username       string `json:"username"`
	Password       string `json:"password"`
	Action         string `json:"action"`
	TimeoutMS      int    `json:"timeout_ms"`
}

type Session struct {
	client        *controllerhttp.Client
	authorization string
	path          string
	body          []byte
}

type Observation struct {
	Reachable        bool   `json:"reachable"`
	IdentityVerified bool   `json:"identity_verified"`
	Availability     string `json:"availability"`
	SerialVerified   bool   `json:"serial_verified,omitempty"`
}

func (target Target) Valid() bool {
	return target.validIdentity() && target.ExpectedSerial == "" &&
		(target.Action == "enter-download" || resetTypes[target.Action] != "")
}

func (target Target) ValidObservation() bool {
	serial := target.ExpectedSerial
	return target.validIdentity() && target.Action == "" && !strings.Contains(target.Username, ":") &&
		len(serial) <= 100 && strings.TrimSpace(serial) == serial &&
		!strings.EqualFold(serial, "unknown") && !strings.EqualFold(serial, "unknow") &&
		!strings.ContainsFunc(serial, func(ch rune) bool { return ch < 32 })
}

func (target Target) validIdentity() bool {
	return controllerhttp.ValidOrigin(target.Origin, true) && boardName.MatchString(target.Board) &&
		target.ModuleIndex >= 0 && target.ModuleIndex <= 65535 && usbPort.MatchString(target.USBPort) &&
		len(target.Username) > 0 && len(target.Username) <= 2048 && len(target.Password) > 0 &&
		len(target.Password) <= 2048 && target.TimeoutMS >= 1 && target.TimeoutMS <= 3600000
}

func integerEqual(value any, expected int) bool {
	number, ok := value.(json.Number)
	if !ok {
		return false
	}
	integer, err := number.Int64()
	return err == nil && integer == int64(expected)
}

func bearer(value any) (string, error) {
	token, ok := value.(string)
	if !ok || token == "" || utf8.RuneCountInString(token) > 16384 || strings.ContainsAny(token, "\r\n") {
		return "", errors.New("invalid BMC login receipt")
	}
	// The existing HTTP client writes header values as Latin-1. Keep opaque
	// tokens in that wire encoding and reject strings it could not send.
	var header strings.Builder
	header.WriteString("Bearer ")
	for _, c := range token {
		if c > 255 {
			return "", errors.New("invalid BMC token encoding")
		}
		header.WriteByte(byte(c))
	}
	return header.String(), nil
}

func request(ctx context.Context, client *controllerhttp.Client, method, path string, body []byte, auth string) (any, error) {
	result, err := client.LegacyObject(ctx, method, path, body, auth)
	if err != nil {
		return nil, err
	}
	if !integerEqual(result["code"], 0) {
		return nil, errors.New("invalid BMC response code")
	}
	return result["data"], nil
}

func readIdentity(ctx context.Context, client *controllerhttp.Client, target Target, authorization string) (map[string]any, error) {
	identity, err := request(ctx, client, http.MethodGet, "/api/v1/devices/name/"+target.Board, nil, authorization)
	if err != nil {
		return nil, err
	}
	board, _ := identity.(map[string]any)
	return board, nil
}

func (target Target) matchesIdentity(board map[string]any) bool {
	return board["name"] == target.Board && integerEqual(board["module_index"], target.ModuleIndex) &&
		board["adb_port"] == "usb:"+target.USBPort
}

// Observe checks the single configured board using the existing Basic credentials.
// The response only describes that board's reported availability after an exact match.
func Observe(ctx context.Context, target Target) Observation {
	observation := Observation{Availability: "unknown"}
	if !target.ValidObservation() {
		return observation
	}
	client, err := controllerhttp.New(target.Origin, target.CAFile)
	if err != nil {
		return observation
	}
	authorization := "Basic " + base64.StdEncoding.EncodeToString([]byte(target.Username+":"+target.Password))
	board, err := readIdentity(ctx, client, target, authorization)
	if err != nil {
		return observation
	}
	observation.Reachable = true
	if !target.matchesIdentity(board) {
		return observation
	}
	if expected := target.ExpectedSerial; expected != "" {
		if serial, ok := board["serial"].(string); !ok || strings.TrimSpace(serial) != expected {
			return observation
		}
		observation.SerialVerified = true
	}
	observation.IdentityVerified = true
	if status, ok := board["status"].(string); ok && (status == "online" || status == "offline") {
		observation.Availability = status
	}
	return observation
}

func Prepare(ctx context.Context, target Target) (*Session, error) {
	client, err := controllerhttp.New(target.Origin, target.CAFile)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]string{"username": target.Username, "password": target.Password})
	if err != nil {
		return nil, err
	}
	login, err := request(ctx, client, http.MethodPost, "/api/v1/login", body, "")
	if err != nil {
		return nil, err
	}
	loginData, _ := login.(map[string]any)
	authorization, err := bearer(loginData["access_token"])
	if err != nil {
		return nil, err
	}
	board, err := readIdentity(ctx, client, target, authorization)
	if err != nil {
		return nil, err
	}
	if !target.matchesIdentity(board) {
		return nil, ErrMappingChanged
	}
	prefix := "/api/v1/openbmc/devices/" + target.Board
	if target.Action == "enter-download" {
		return &Session{client, authorization, prefix + "/firmware-update", []byte("{}")}, nil
	}
	body, err = json.Marshal(map[string]string{"reset_type": resetTypes[target.Action]})
	if err != nil {
		return nil, err
	}
	return &Session{client, authorization, prefix + "/reset", body}, nil
}

// Execute makes one request to the fixed target after the caller records issuance.
func (session *Session) Execute(ctx context.Context) error {
	_, err := request(ctx, session.client, http.MethodPost, session.path, session.body, session.authorization)
	return err
}
