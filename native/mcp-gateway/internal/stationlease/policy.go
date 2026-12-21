// Package stationlease decides board execution lease transitions. The collector
// applies the decision inside its existing SQLite and maintenance transaction.
package stationlease

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strings"
)

type proof struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
	Token      string `json:"token"`
	Delegate   string `json:"delegate,omitempty"`
	Channel    string `json:"channel,omitempty"`
}

// A blank channel is the historical board scope. Only the three managed
// command transports can be reserved separately on an identified board.
func ValidChannel(channel string) bool {
	return channel == "serial" || SharedChannel(channel)
}

// A remote transport can open a fresh stream for each independent session.
// The UART has only one input stream, regardless of the number of viewers.
func SharedChannel(channel string) bool { return channel == "adb" || channel == "ssh" }

var sessionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func ValidSessionName(channel, name string) bool {
	return SharedChannel(channel) && sessionName.MatchString(name)
}

type owner struct {
	ID         string `json:"id"`
	Actor      string `json:"actor"`
	Client     string `json:"client_id"`
	Generation int64  `json:"generation"`
	TokenHash  string `json:"token_hash"`
	State      string `json:"state"`
}

type allocation struct {
	ID            string `json:"id"`
	Token         string `json:"token"`
	ExpiresBefore int64  `json:"expires_before"`
}

type request struct {
	Action             string      `json:"action"`
	Owner              *owner      `json:"owner"`
	Actor              string      `json:"actor"`
	Client             string      `json:"client_id"`
	Proof              *proof      `json:"proof"`
	Allocation         *allocation `json:"allocation"`
	Now                float64     `json:"now"`
	TTL                int         `json:"ttl"`
	Stopped            bool        `json:"stopped"`
	ExpectedID         string      `json:"expected_id"`
	ExpectedGeneration int64       `json:"expected_generation"`
}

type decision struct {
	Code      string  `json:"code"`
	Proof     *proof  `json:"proof,omitempty"`
	TokenHash string  `json:"token_hash,omitempty"`
	Expires   float64 `json:"expires,omitempty"`
}

func tokenHash(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

var grantedActor = regexp.MustCompile(`^shared-agent/[a-f0-9]{16}$`)

func matches(req request) bool {
	a, p := req.Owner, req.Proof
	if a == nil || p == nil || a.ID != p.ID || a.Generation != p.Generation ||
		subtle.ConstantTimeCompare([]byte(a.TokenHash), []byte(tokenHash(p.Token))) != 1 {
		return false
	}
	if p.Delegate != "" {
		return req.Action == "check" && p.Delegate == req.Actor && grantedActor.MatchString(req.Actor) &&
			strings.HasPrefix(a.Actor, "fleet/")
	}
	return a.Actor == req.Actor && (req.Actor != "web" || a.Client == req.Client)
}

func deadline(req request) (float64, error) {
	if req.TTL < 30 || req.TTL > 3600 || req.Now <= 0 || math.IsNaN(req.Now) || math.IsInf(req.Now, 0) {
		return 0, errors.New("invalid lease clock or duration")
	}
	return req.Now + float64(req.TTL), nil
}

func claim(req request) (decision, error) {
	expires, err := deadline(req)
	if err != nil {
		return decision{}, err
	}
	generation := int64(1)
	if req.Owner != nil {
		if req.Owner.State != "released" {
			return decision{Code: "input-owned"}, nil
		}
		if req.Owner.Generation < 1 || req.Owner.Generation == math.MaxInt64 {
			return decision{}, errors.New("invalid lease generation")
		}
		generation += req.Owner.Generation
	}
	p := proof{Generation: generation}
	if grant := req.Allocation; grant != nil {
		if grant.ExpiresBefore > 0 {
			expires = math.Min(expires, float64(grant.ExpiresBefore))
		}
		if expires <= req.Now {
			return decision{Code: "not-issued"}, nil
		}
		p.ID, p.Token = grant.ID, grant.Token
	} else {
		var key [48]byte
		if _, err := rand.Read(key[:]); err != nil {
			return decision{}, err
		}
		p.ID, p.Token = hex.EncodeToString(key[:16]), base64.RawURLEncoding.EncodeToString(key[16:])
	}
	return decision{Code: "issued", Proof: &p, TokenHash: tokenHash(p.Token), Expires: expires}, nil
}

func evaluate(req request) (decision, error) {
	result := decision{Code: "allow"}
	owner := req.Owner
	switch req.Action {
	case "claim":
		return claim(req)
	case "match":
		if !matches(req) {
			result.Code = "stale-lease"
		}
	case "check":
		if owner == nil || owner.State == "released" {
			if req.Proof != nil {
				result.Code = "stale-lease"
			}
		} else if owner.State != "active" {
			result.Code = "lease-recovery"
		} else if !matches(req) {
			result.Code = "input-owned"
		}
	case "renew":
		if owner == nil || owner.State != "active" || !matches(req) {
			result.Code = "stale-lease"
			break
		}
		expires, err := deadline(req)
		if err != nil {
			return decision{}, err
		}
		result.Expires = expires
	case "release":
		switch {
		case !matches(req):
			result.Code = "stale-lease"
		case owner.State == "released":
			result.Code = "already-released"
		case owner.State == "recovery" && !req.Stopped:
			result.Code = "lease-recovery"
		}
	case "recover":
		if owner == nil || owner.State == "released" || owner.Generation != req.ExpectedGeneration ||
			(req.ExpectedID != "" && (owner.ID != req.ExpectedID || owner.State != "recovery")) {
			result.Code = "stale-lease"
		}
	default:
		return decision{}, errors.New("invalid lease action")
	}
	return result, nil
}

// Evaluate accepts a snapshot from the authenticated collector and returns a
// decision without storing its credentials or mutating the board.
func Evaluate(payload json.RawMessage) ([]byte, error) {
	var req request
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, errors.New("invalid board lease request")
	}
	result, err := evaluate(req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}
