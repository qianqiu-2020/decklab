package stationboard

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/redfish"
	"decklab/mcp-gateway/internal/spacemitbmc"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
)

var (
	ErrCredentials = errors.New("BMC credentials require a private JSON file containing username and password")
	ErrPreflight   = errors.New("board controller preflight failed; no control request sent")
	ErrUnknown     = errors.New("board control outcome unknown; inspect the original task and system")
)

func (c *Control) credentials() (string, string, error) {
	raw, err := stationowner.ReadPrivate(c.Credentials, 4096)
	if err != nil {
		return "", "", ErrCredentials
	}
	defer clear(raw)
	v, err := strictjson.Decode(bytes.TrimPrefix(raw, []byte("\ufeff")))
	m, _ := v.(object)
	user, password := str(m, "username"), str(m, "password")
	if err != nil || len(m) != 2 || len(user) == 0 || len(user) > 2048 || len(password) == 0 || len(password) > 2048 {
		return "", "", ErrCredentials
	}
	return user, password, nil
}

// Never include the server address, transport errors, or raw response data.
func publicError(err error) error {
	switch err {
	case redfish.ErrSystemIdentity, redfish.ErrSystemMapping, redfish.ErrChassisIdentity, redfish.ErrProcessorIdentity, redfish.ErrProcessorAbsent, redfish.ErrTLSVerification, redfish.ErrResetCapability, spacemitbmc.ErrMappingChanged:
		return err
	}
	return ErrPreflight
}

func (c *Control) Inspect(ctx context.Context) object {
	state := object{"provider": c.Provider, "reachable": false}
	defer func() { state["checked_at"] = float64(time.Now().UnixNano()) / 1e9 }()
	user, password, err := c.credentials()
	if err != nil {
		state["error"] = ErrCredentials.Error()
	}
	if c.BMC != nil {
		t := *c.BMC
		state["identity_verified"], state["availability"] = false, "unknown"
		if t.ExpectedSerial != "" {
			state["source"] = "bmc-inventory"
		}
		if err != nil {
			return state
		}
		ctx, cancel := context.WithTimeout(ctx, min(5*time.Second, c.Timeout))
		defer cancel()
		t.Username, t.Password = user, password
		obs := spacemitbmc.Observe(ctx, t)
		state["reachable"], state["identity_verified"], state["availability"] = obs.Reachable, obs.IdentityVerified, obs.Availability
		return state
	}
	t := *c.Redfish
	state["system_uuid"], state["resource_id"], state["power_state"], state["actions"] = t.SystemUUID, c.Resource, "Unknown", []string{}
	if err != nil {
		return state
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	t.Username, t.Password = user, password
	if !t.Valid() {
		state["error"] = ErrCredentials.Error()
		return state
	}
	_, info, err := redfish.Prepare(ctx, t)
	if err != nil {
		state["error"] = publicError(err).Error()
		if state["error"] == ErrPreflight.Error() {
			state["error"] = "Redfish discovery failed"
		}
		return state
	}
	if info.SystemUUID != "" && t.ProcessorID == "" {
		state["resource_id"] = "redfish:" + info.SystemUUID
	}
	state["reachable"], state["system_uuid"], state["power_state"], state["actions"] = true, info.SystemUUID, info.PowerState, info.Actions
	return state
}

// Prepare verifies the pinned mapping and advertised capability again. The
// caller commits the task journal's issue transition before calling send.
func (c *Control) Prepare(ctx context.Context, action string) (send func() (int, error), err error) {
	user, password, e := c.credentials()
	if e != nil {
		return nil, e
	}
	if c.BMC != nil {
		t := *c.BMC
		t.Action, t.Username, t.Password = action, user, password
		if !t.Valid() {
			return nil, ErrPreflight
		}
		session, e := spacemitbmc.Prepare(ctx, t)
		if e != nil {
			return nil, publicError(e)
		}
		return func() (int, error) {
			if session.Execute(ctx) != nil {
				return 0, ErrUnknown
			}
			return 0, nil
		}, nil
	}
	t := *c.Redfish
	t.Action, t.Username, t.Password = action, user, password
	if action == "" || strings.Contains(user, ":") || !t.Valid() {
		return nil, ErrPreflight
	}
	session, _, e := redfish.Prepare(ctx, t)
	if e != nil {
		return nil, publicError(e)
	}
	return func() (int, error) {
		status, e := session.Power(ctx)
		if e != nil {
			return 0, ErrUnknown
		}
		return status, nil
	}, nil
}
