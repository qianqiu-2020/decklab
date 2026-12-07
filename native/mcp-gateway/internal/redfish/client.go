// Package redfish discovers a configured ComputerSystem and sends its power action.
package redfish

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/controllerhttp"
)

type Target struct {
	Origin                string   `json:"origin"`
	SystemID              string   `json:"system_id"`
	SystemUUID            string   `json:"system_uuid"`
	ChassisID             string   `json:"chassis_id"`
	ChassisUUID           string   `json:"chassis_uuid"`
	SerialNumber          string   `json:"serial_number"`
	ProcessorID           string   `json:"processor_id"`
	ProcessorSerialNumber string   `json:"processor_serial_number"`
	CAFile                string   `json:"ca_file"`
	Username              string   `json:"username"`
	Password              string   `json:"password"`
	Actions               []string `json:"actions"`
	Timeout               int      `json:"timeout"`
	Action                string   `json:"action"`
}

type Inspection struct {
	SystemUUID string   `json:"system_uuid"`
	PowerState string   `json:"power_state"`
	Actions    []string `json:"actions"`
}

var (
	ErrSystemIdentity    = errors.New("Redfish system identity changed")
	ErrSystemMapping     = errors.New("Redfish system or chassis mapping changed")
	ErrChassisIdentity   = errors.New("Redfish chassis identity changed")
	ErrProcessorIdentity = errors.New("Redfish processor identity changed or unavailable")
	ErrProcessorAbsent   = errors.New("Redfish processor is absent; asset identity could not be verified")
	ErrTLSVerification   = errors.New("Redfish TLS certificate could not be verified")
	ErrResetCapability   = errors.New("Redfish system does not advertise the requested reset type")
)

var resetTypes = map[string]string{"power-on": "On", "power-off": "ForceOff", "reset": "ForceRestart"}

type Session struct {
	target        Target
	client        *controllerhttp.Client
	authorization string
	actionURL     string
}

func (target Target) Valid() bool {
	if !controllerhttp.ValidOrigin(target.Origin, false) ||
		!validID(target.SystemID) || len(target.Username) == 0 || len(target.Username) > 2048 ||
		strings.Contains(target.Username, ":") || len(target.Password) == 0 || len(target.Password) > 2048 ||
		target.Timeout < 1 || target.Timeout > 60 || len(target.Actions) == 0 || len(target.Actions) > len(resetTypes) {
		return false
	}
	if target.ProcessorID != "" || target.ProcessorSerialNumber != "" {
		if target.SystemUUID != "" || target.ChassisID != "" || target.ChassisUUID != "" || target.SerialNumber != "" ||
			!validID(target.ProcessorID) || !target.validProcessorSerial() {
			return false
		}
	} else if target.SystemUUID != "" {
		if uuid(target.SystemUUID) != target.SystemUUID {
			return false
		}
	} else if !validID(target.ChassisID) || target.ChassisUUID == "" || uuid(target.ChassisUUID) != target.ChassisUUID ||
		strings.TrimSpace(target.SerialNumber) == "" || len(target.SerialNumber) > 128 {
		return false
	}
	for _, action := range target.Actions {
		if resetTypes[action] == "" {
			return false
		}
	}
	return target.Action == "" || slices.Contains(target.Actions, target.Action)
}

func (target Target) validProcessorSerial() bool {
	serial := target.ProcessorSerialNumber
	if !validID(serial) || strings.Contains(serial, "~") || strings.ContainsRune("_-", rune(serial[0])) ||
		strings.EqualFold(serial, target.SystemID) || strings.EqualFold(serial, target.ProcessorID) {
		return false
	}
	key := strings.ToLower(strings.NewReplacer(".", "", "_", "", "-", "").Replace(serial))
	switch key {
	case "cpu", "default", "na", "none", "notapplicable", "notavailable", "notspecified", "null", "tobefilledbyoem", "unknown", "unspecified":
		return false
	}
	return strings.Trim(key, "0") != "" && strings.Trim(key, "f") != ""
}

func validID(value string) bool {
	return len(value) <= 128 && safeSegment(value) && value[0] != '.'
}

func safeSegment(value string) bool {
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.ContainsRune("_.~-", c)) {
			return false
		}
	}
	return true
}

func uuid(value any) string {
	text, _ := value.(string)
	text = strings.ReplaceAll(strings.ReplaceAll(text, "urn:", ""), "uuid:", "")
	text = strings.ToLower(strings.ReplaceAll(strings.Trim(text, "{}"), "-", ""))
	if len(text) != 32 || text == strings.Repeat("0", 32) || text == strings.Repeat("f", 32) {
		return ""
	}
	if _, err := hex.DecodeString(text); err != nil {
		return ""
	}
	return text[:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:]
}

func (target Target) systemPath(path string) string {
	path = strings.TrimPrefix(path, target.Origin)
	prefix := "/redfish/v1/Systems/" + target.SystemID + "/"
	if !strings.HasPrefix(path, prefix) || len(path) > 2048 {
		return ""
	}
	for _, part := range strings.Split(path[len(prefix):], "/") {
		if !safeSegment(part) {
			return ""
		}
	}
	return path
}

func Prepare(ctx context.Context, target Target) (*Session, Inspection, error) {
	client, err := controllerhttp.New(target.Origin, target.CAFile)
	if err != nil {
		return nil, Inspection{}, err
	}
	session := &Session{
		target: target, client: client,
		authorization: "Basic " + base64.StdEncoding.EncodeToString([]byte(target.Username+":"+target.Password)),
	}
	inspection, err := session.inspect(ctx)
	if err != nil {
		return nil, Inspection{}, err
	}
	if target.Action != "" && !slices.Contains(inspection.Actions, target.Action) {
		return nil, Inspection{}, ErrResetCapability
	}
	return session, inspection, nil
}

func (session *Session) get(ctx context.Context, path string) (map[string]any, error) {
	object, err := session.client.Object(ctx, http.MethodGet, path, nil, session.authorization)
	var certificateError *tls.CertificateVerificationError
	if errors.As(err, &certificateError) {
		return nil, ErrTLSVerification
	}
	return object, err
}

// Power sends exactly the reset type discovered by Prepare for this session.
func (session *Session) Power(ctx context.Context) (int, error) {
	body, err := json.Marshal(map[string]string{"ResetType": resetTypes[session.target.Action]})
	if err != nil {
		return 0, err
	}
	response, err := session.client.Request(ctx, http.MethodPost, session.actionURL, body, session.authorization)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK, http.StatusAccepted, http.StatusNoContent:
		return response.StatusCode, nil
	default:
		return 0, errors.New("invalid Redfish action receipt")
	}
}

func field(object any, key string) any {
	value, _ := object.(map[string]any)
	return value[key]
}

func text(value any) string {
	str, _ := value.(string)
	return str
}

func items(value any) []any {
	list, _ := value.([]any)
	return list
}

func (target Target) pathMatches(value any, path string) bool {
	link := text(value)
	return link == path || link == target.Origin+path
}

func (session *Session) inspect(ctx context.Context) (Inspection, error) {
	target := session.target
	path := "/redfish/v1/Systems/" + target.SystemID
	system, err := session.get(ctx, path)
	if err != nil {
		return Inspection{}, err
	}
	if !target.pathMatches(system["@odata.id"], path) || text(system["Id"]) != target.SystemID {
		return Inspection{}, ErrSystemIdentity
	}
	systemUUID := uuid(system["UUID"])
	if target.SystemUUID != "" {
		if target.SystemUUID != systemUUID {
			return Inspection{}, ErrSystemIdentity
		}
	} else if target.ProcessorID == "" {
		if err := session.checkChassis(ctx, system); err != nil {
			return Inspection{}, err
		}
	}
	action := field(system["Actions"], "#ComputerSystem.Reset")
	resetPath := target.systemPath(text(field(action, "target")))
	values := field(action, "ResetType@Redfish.AllowableValues")
	if resetPath != "" && values == nil {
		if info := target.systemPath(text(field(action, "@Redfish.ActionInfo"))); info != "" {
			parameters, err := session.get(ctx, info)
			if err != nil {
				return Inspection{}, err
			}
			for _, param := range items(parameters["Parameters"]) {
				if text(field(param, "Name")) == "ResetType" {
					values = field(param, "AllowableValues")
					break
				}
			}
		}
	}
	session.actionURL = resetPath
	available := make([]string, 0, len(target.Actions))
	for _, name := range target.Actions {
		if resetPath != "" && slices.Contains(items(values), any(resetTypes[name])) {
			available = append(available, name)
		}
	}
	if target.ProcessorID != "" {
		if err := session.checkProcessor(ctx, path); err != nil {
			return Inspection{}, err
		}
	}
	state := text(system["PowerState"])
	switch state {
	case "On", "Off", "PoweringOn", "PoweringOff", "Paused":
	default:
		state = "Unknown"
	}
	return Inspection{SystemUUID: systemUUID, PowerState: state, Actions: available}, nil
}

func (session *Session) checkProcessor(ctx context.Context, systemPath string) error {
	target := session.target
	path := systemPath + "/Processors/" + target.ProcessorID
	processor, err := session.get(ctx, path)
	if err != nil {
		return err
	}
	if !target.pathMatches(processor["@odata.id"], path) || text(processor["Id"]) != target.ProcessorID {
		return ErrProcessorIdentity
	}
	state := text(field(processor["Status"], "State"))
	if state == "Absent" {
		return ErrProcessorAbsent
	}
	if text(processor["ProcessorType"]) != "CPU" || text(processor["SerialNumber"]) != target.ProcessorSerialNumber ||
		state != "Enabled" {
		return ErrProcessorIdentity
	}
	return nil
}

func (session *Session) checkChassis(ctx context.Context, system map[string]any) error {
	target := session.target
	path := "/redfish/v1/Chassis/" + target.ChassisID
	links := items(field(system["Links"], "Chassis"))
	if text(system["SerialNumber"]) != target.SerialNumber ||
		!slices.ContainsFunc(links, func(link any) bool { return target.pathMatches(field(link, "@odata.id"), path) }) {
		return ErrSystemMapping
	}
	chassis, err := session.get(ctx, path)
	if err != nil {
		return err
	}
	if !target.pathMatches(chassis["@odata.id"], path) || text(chassis["Id"]) != target.ChassisID ||
		uuid(chassis["UUID"]) != target.ChassisUUID {
		return ErrChassisIdentity
	}
	return nil
}
