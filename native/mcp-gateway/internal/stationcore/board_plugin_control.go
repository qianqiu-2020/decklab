//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"time"

	"decklab/mcp-gateway/internal/modbusrtu"
	"decklab/mcp-gateway/internal/redfish"
	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

type managedControl struct {
	provider         string
	action, revision string
	allowAgent       bool
	config           *stationboard.Control
	job              *job
	receipt          object
}

func (s *Station) managedRoute(doc *object, serial, action string) *managedControl {
	if stationtask.IsPortControlKey(serial) {
		return nil
	}
	b := s.managementBook(doc)
	if b == nil {
		return nil
	}
	c := b.Routes[serial][action]
	if c == nil || s.controlPortExcluded(c.Port) {
		return nil
	}
	return &managedControl{provider: c.Provider, allowAgent: c.AllowAgent, config: c}
}
func (h hardwareRoute) managedReceipt(out object) {
	if h.managed == nil {
		return
	}
	c := h.managed.config
	switch h.provider {
	case serialProvider:
		out["slot"], out["unit"], out["driver"], out["driver_action"] = c.Slot, c.Unit, c.Profile.ID, h.managed.action
		// Keep the selected profile's public name with this task. The
		// wiring may have been changed or removed by the time it is read.
		if h.action == "driver" {
			for _, action := range c.Profile.Actions {
				if action.ID == h.managed.action {
					out["driver_action_label"] = action.Label
					break
				}
			}
		}
	case "external":
		out["slot"], out["driver"] = c.Slot, c.Driver.ID
	case "serial-relay":
		out["slot"], out["unit"] = c.Slot, c.Unit
	}
}
func (h *hardwareRoute) bindManagedJob(j *job, receipt object) {
	if h.managed != nil {
		h.managed.job, h.managed.receipt = j, receipt
	}
}

func (h *hardwareRoute) dispatchManaged(parent context.Context, s *Station, check checkControl, event controlEvent) (object, error) {
	c := h.managed.config
	j := h.managed.job
	if j == nil || j.target.b == nil || j.target.serial() != h.serial || s.wiring.Load() != h.wiring {
		return nil, staleWiring()
	}
	if c.Redfish != nil && j.target.b.info["serial_source"] == "redfish" && j.target.b.info["management_id"] != c.Resource {
		return nil, problem(409, wrongSystem)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, c.Timeout)
	defer cancel()
	issued := false
	issue := func() error {
		if ctx.Err() != nil {
			return problem(504, "controller timed out before dispatch")
		}
		if e := check(); e != nil {
			return e
		}
		if e := event("issue"); e != nil {
			return e
		}
		issued = true
		return ctx.Err()
	}
	result := object{"provider": c.Provider}
	var err error
	switch h.provider {
	case "redfish", "bmc":
		send, e := c.Prepare(ctx, h.action)
		if e != nil {
			switch e {
			case stationboard.ErrCredentials:
				return nil, problem(503, e.Error())
			case stationboard.ErrPreflight, redfish.ErrTLSVerification:
				return nil, problem(502, e.Error())
			default:
				return nil, problem(409, e.Error())
			}
		}
		if err = issue(); err == nil {
			var status int
			status, err = send()
			if status != 0 {
				result["http_status"] = status
			}
		}
	case "serial-relay", "external", serialProvider:
		err = h.runBus(ctx, s, issue, check, result)
	case "command":
		err = h.commandHelper(ctx, s, issue, check)
		result["exit_code"] = 0
	default:
		return nil, staleWiring()
	}
	if err != nil {
		if issued {
			if e := event("unknown"); e != nil {
				return nil, e
			}
			return nil, problem(502, stationboard.ErrUnknown.Error())
		}
		return nil, err
	}
	if e := event("acknowledged"); e != nil {
		return nil, e
	}
	result["duration_ms"] = time.Since(start).Round(time.Millisecond).Milliseconds()
	return result, nil
}

// One bus lock spans descriptor acquisition, validation, the exact receipt
// and confirmed cleanup. Changed wiring cannot redirect a queued request.
func (h *hardwareRoute) runBus(ctx context.Context, s *Station, issue, check checkControl, result object) error {
	c := h.managed.config
	key := c.Bus()
	raw, _ := s.management.buses.LoadOrStore(key, make(chan struct{}, 1))
	gate := raw.(chan struct{})
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		return problem(504, "controller busy or timed out")
	}
	verify := func() error {
		if ctx.Err() != nil {
			return problem(504, "controller timed out")
		}
		if e := check(); e != nil {
			return e
		}
		if _, blocked := s.management.blocked.Load(key); blocked {
			return problem(423, "previous driver cleanup is unverified")
		}
		b := s.managementBook(h.wiring)
		if b == nil || c.Bus() != key || s.controlPortExcluded(c.Port) || b.CheckBuses() != nil {
			return staleWiring()
		}
		if c.Port != "" {
			rows, _ := s.views()
			for _, row := range rows {
				if row.a != nil && stationboard.PortKey(row.a.port.Device) == key {
					return problem(423, "control port in use by terminal capture")
				}
			}
		}
		return nil
	}
	if e := verify(); e != nil {
		return e
	}
	guarded := func() error {
		if e := verify(); e != nil {
			return e
		}
		return issue()
	}
	result["slot"] = c.Slot
	if c.Profile != nil {
		return h.runSerialDriver(ctx, guarded, result)
	}
	if c.Driver != nil {
		result["driver"] = c.Driver.ID
		return h.externalHelper(ctx, s, key, guarded, verify, result)
	}
	result["unit"] = c.Unit
	req := c.Framing
	id, ok := stationboard.PortIdentity(c.Port)
	if !ok {
		return staleWiring()
	}
	req.Identity = id
	port, e := stationuart.OpenRelay(req, c.Timeout)
	if e != nil {
		if errors.Is(e, stationuart.ErrRelayUnsupported) {
			return problem(409, "unsupported relay port")
		}
		return problem(502, "relay port unavailable; no command sent")
	}
	defer port.Close()
	select {
	case <-ctx.Done():
		return problem(504, "relay timed out")
	case <-time.After(modbusrtu.RelayGap(req.Baud)):
	}
	if same, ok := stationboard.PortIdentity(c.Port); !ok || same != id {
		return staleWiring()
	}
	if e = guarded(); e != nil {
		return e
	}
	return port.Exchange(ctx, modbusrtu.WriteCoil(c.Unit, c.Slot, c.Energized))
}
