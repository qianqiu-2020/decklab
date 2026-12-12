//go:build decklab_registry_slice

package stationaccess

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/strictjson"
)

var (
	ErrTicket  = errors.New("维护票据无效或属于其他工位")
	ErrExpired = errors.New("维护票据已过期，请回中心重新获取")
	fleetID    = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func rawURL(value string, length int) []byte {
	b, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || len(b) == 0 || length > 0 && len(b) != length || base64.RawURLEncoding.EncodeToString(b) != value {
		return nil
	}
	return b
}

func sameOrigin(claim, trusted string) bool {
	a, e := hostnetwork.HTTPSOrigin(claim)
	if e != nil || a == "" {
		return false
	}
	b, e := hostnetwork.HTTPSOrigin(trusted)
	return e == nil && a == b
}

// VerifyTicket authenticates both audiences before a grant can be issued.
// Issue rechecks expiry under the same transaction that consumes the nonce.
func VerifyTicket(value, key, center, station, node, purpose string, now time.Time) (Ticket, error) {
	if len(value) > 4096 || len(key) != 43 || !fleetID.MatchString(node) || purpose != "mcp" && purpose != "web" {
		return Ticket{}, ErrTicket
	}
	version, rest, _ := strings.Cut(value, ".")
	claims, sig, _ := strings.Cut(rest, ".")
	schema := ""
	switch version {
	case "decklab-fleet-v1":
		schema = "1"
	case "decklab-fleet-v2":
		schema = "2"
	default:
		return Ticket{}, ErrTicket
	}
	pub := rawURL(key, ed25519.PublicKeySize)
	if pub == nil || !ed25519.Verify(pub, []byte(version+"."+claims), rawURL(sig, ed25519.SignatureSize)) {
		return Ticket{}, ErrTicket
	}
	decoded := rawURL(claims, 0)
	if !utf8.Valid(decoded) {
		return Ticket{}, ErrTicket
	}
	v, err := strictjson.Decode(decoded)
	data, ok := v.(map[string]any)
	if !ok || err != nil {
		return Ticket{}, ErrTicket
	}
	str := func(k string) string { s, _ := data[k].(string); return s }
	allocation := ""
	fields := 13
	if schema == "2" {
		fields++
		allocation = str("allocation_id")
		if !fleetID.MatchString(allocation) {
			return Ticket{}, ErrTicket
		}
	}
	if len(data) != fields || data["version"] != json.Number(schema) || str("purpose") != purpose || str("node_id") != node ||
		str("role") != "maintainer" || !sameOrigin(str("issuer"), center) || !sameOrigin(str("station_origin"), station) || rawURL(str("nonce"), 24) == nil {
		return Ticket{}, ErrTicket
	}
	for _, k := range []string{"serial", "connection_id", "resource_id", "project"} {
		s := str(k)
		if strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > 128 || strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			return Ticket{}, ErrTicket
		}
	}
	i, _ := data["issued"].(json.Number)
	x, _ := data["expires"].(json.Number)
	issued, e := i.Int64()
	expires, f := x.Int64()
	if e != nil || f != nil || issued >= expires || uint64(expires)-uint64(issued) > 120 {
		return Ticket{}, ErrTicket
	}
	if n := now.Unix(); n >= expires || n < issued && uint64(issued)-uint64(n) > 15 {
		return Ticket{}, ErrExpired
	}
	return Ticket{Maintenance: Maintenance{Node: node, Purpose: purpose, Allocation: allocation, Resource: str("resource_id"), Connection: str("connection_id")}, Nonce: str("nonce"), Serial: str("serial"), Project: str("project"), Expires: expires}, nil
}
