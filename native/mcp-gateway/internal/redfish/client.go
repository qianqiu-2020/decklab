// Package redfish discovers a configured ComputerSystem and sends its power action.
package redfish

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxResponse   = 1 << 20
	socketTimeout = 5 * time.Second
)

type Target struct {
	Origin       string   `json:"origin"`
	SystemID     string   `json:"system_id"`
	SystemUUID   string   `json:"system_uuid"`
	ChassisID    string   `json:"chassis_id"`
	ChassisUUID  string   `json:"chassis_uuid"`
	SerialNumber string   `json:"serial_number"`
	CAFile       string   `json:"ca_file"`
	Username     string   `json:"username"`
	Password     string   `json:"password"`
	Actions      []string `json:"actions"`
	Timeout      int      `json:"timeout"`
	Action       string   `json:"action"`
}

type Inspection struct {
	SystemUUID string   `json:"system_uuid"`
	PowerState string   `json:"power_state"`
	Actions    []string `json:"actions"`
}

var (
	ErrSystemIdentity  = errors.New("Redfish system identity changed")
	ErrSystemMapping   = errors.New("Redfish system or chassis mapping changed")
	ErrChassisIdentity = errors.New("Redfish chassis identity changed")
	ErrResetCapability = errors.New("Redfish system does not advertise the requested reset type")
)

var resetTypes = map[string]string{"power-on": "On", "power-off": "ForceOff", "reset": "ForceRestart"}

type Session struct {
	target    Target
	client    *http.Client
	actionURL string
}

type idleConn struct{ net.Conn }

func (conn idleConn) Read(data []byte) (int, error) {
	if err := conn.SetReadDeadline(time.Now().Add(socketTimeout)); err != nil {
		return 0, err
	}
	return conn.Conn.Read(data)
}

func (conn idleConn) Write(data []byte) (int, error) {
	if err := conn.SetWriteDeadline(time.Now().Add(socketTimeout)); err != nil {
		return 0, err
	}
	return conn.Conn.Write(data)
}

func dial(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: socketTimeout}
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return idleConn{conn}, nil
}

func (target Target) Valid() bool {
	origin, err := url.Parse(target.Origin)
	if err != nil || origin.Scheme != "https" || origin.User != nil || origin.Hostname() == "" ||
		origin.Path != "" || origin.RawPath != "" || origin.ForceQuery || origin.RawQuery != "" ||
		strings.ContainsAny(target.Origin, "\\#") || len(target.Origin) > 2048 ||
		!validID(target.SystemID) || len(target.Username) == 0 || len(target.Username) > 2048 ||
		strings.Contains(target.Username, ":") || len(target.Password) == 0 || len(target.Password) > 2048 ||
		target.Timeout < 1 || target.Timeout > 60 || len(target.Actions) == 0 || len(target.Actions) > len(resetTypes) {
		return false
	}
	if target.SystemUUID != "" {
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
	configuration := &tls.Config{MinVersion: tls.VersionTLS12}
	if target.CAFile != "" {
		certificates, err := os.ReadFile(target.CAFile)
		if err != nil {
			return nil, Inspection{}, err
		}
		configuration.RootCAs = x509.NewCertPool()
		if !configuration.RootCAs.AppendCertsFromPEM(certificates) {
			return nil, Inspection{}, errors.New("invalid Redfish CA file")
		}
	}
	session := &Session{target: target, client: &http.Client{
		Transport: &http.Transport{
			// Use a fresh, direct HTTPS connection for each operation. Disabled
			// HTTP/2 also keeps its stream retries out of the power command path.
			DialContext: dial, TLSClientConfig: configuration, DisableKeepAlives: true,
			TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	inspection, err := session.inspect(ctx)
	if err != nil {
		return nil, Inspection{}, err
	}
	if target.Action != "" && !slices.Contains(inspection.Actions, target.Action) {
		return nil, Inspection{}, ErrResetCapability
	}
	return session, inspection, nil
}

func (session *Session) request(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, session.target.Origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(session.target.Username, session.target.Password)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil // No replayable body even when a write is reported as empty.
	}
	return session.client.Do(req)
}

func (session *Session) get(ctx context.Context, path string) (map[string]any, error) {
	response, err := session.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("invalid Redfish response status")
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxResponse || !utf8.Valid(raw) {
		return nil, errors.New("invalid Redfish response size or encoding")
	}
	return objectJSON(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
}

// Power sends exactly the reset type discovered by Prepare for this session.
func (session *Session) Power(ctx context.Context) (int, error) {
	body, err := json.Marshal(map[string]string{"ResetType": resetTypes[session.target.Action]})
	if err != nil {
		return 0, err
	}
	response, err := session.request(ctx, http.MethodPost, session.actionURL, body)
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
	} else if err := session.checkChassis(ctx, system); err != nil {
		return Inspection{}, err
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
	state := text(system["PowerState"])
	switch state {
	case "On", "Off", "PoweringOn", "PoweringOff", "Paused":
	default:
		state = "Unknown"
	}
	return Inspection{SystemUUID: systemUUID, PowerState: state, Actions: available}, nil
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
