//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/redfish"
	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

type boardManagement struct {
	mu      sync.Mutex
	doc     *object
	book    *stationboard.Book
	status  map[string]object
	polling map[string]bool
	market  stationboard.Market
	buses   sync.Map
	blocked sync.Map
	// Keep only the last valid port list for capture. A failed wiring
	// rollback must disable routes without handing their UARTs to readers.
	ports atomic.Pointer[[]string]
}

func validateManagedWiring(doc object) error {
	if stationboard.Validate(doc) != nil {
		return problem(409, "板控配置无效或动作重复，请检查板卡映射和控制器接线")
	}
	return nil
}

// Wiring is immutable between settings transactions. Do not repeatedly
// reopen driver manifests on a directory read or re-resolve them at dispatch.
func (s *Station) managementBook(doc *object) *stationboard.Book {
	if doc == nil {
		return nil
	}
	m := &s.management
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.wiring.Load() != doc {
		return nil
	}
	if m.doc != doc {
		b, err := stationboard.Compile(*doc)
		if err != nil {
			b = nil
		} else {
			ports := b.Ports
			m.ports.Store(&ports)
		}
		m.doc, m.book, m.status = doc, b, map[string]object{}
	}
	return m.book
}
func (s *Station) validateManagement() error {
	if doc := s.wiring.Load(); doc != nil && s.managementBook(doc) == nil {
		return problem(409, "invalid board control settings")
	}
	return nil
}
func (s *Station) managedPorts() func(string) bool {
	s.managementBook(s.wiring.Load())
	return s.management.reservedPorts()
}

// Build a fresh endpoint snapshot for each scan and again around open.
// Never take the scan or management locks in a paused reader. A caller
// holding the UART writer can be waiting for that reader to resume.
func (m *boardManagement) reservedPorts() func(string) bool {
	reserved := map[string]bool{}
	if ports := m.ports.Load(); ports != nil {
		for _, p := range *ports {
			reserved[stationboard.PortKey(p)] = true
		}
	}
	return func(port string) bool {
		// Exclusive helpers retain a device name, bus helpers a PortKey.
		if _, blocked := m.blocked.Load(port); blocked {
			return true
		}
		key := stationboard.PortKey(port)
		_, blocked := m.blocked.Load(key)
		return reserved[key] || blocked
	}
}

func (s *Station) startManagement(parent context.Context) {
	s.workers.Go(func() {
		ctx, cancel := context.WithCancel(parent)
		stop := context.AfterFunc(s.ctx, cancel)
		defer stop()
		defer cancel()
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		for ctx.Err() == nil {
			s.pollManagement(ctx)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
}

// Network I/O never holds the scan or directory lock. Only the configured
// systems are inspected, with at most four in flight and one poll per system.
func (s *Station) pollManagement(ctx context.Context) {
	doc := s.wiring.Load()
	b := s.managementBook(doc)
	if b == nil || len(b.Targets) == 0 {
		return
	}
	m := &s.management
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.doc != doc {
		return
	}
	if m.polling == nil {
		m.polling = map[string]bool{}
	}
	due := slices.Sorted(maps.Keys(b.Targets))
	checked := func(id string) float64 { v, _ := m.status[id]["checked_at"].(float64); return v }
	slices.SortStableFunc(due, func(a, b string) int {
		if checked(a) < checked(b) {
			return -1
		}
		if checked(a) > checked(b) {
			return 1
		}
		return 0
	})
	for _, serial := range due {
		if len(m.polling) >= 4 || epoch()-checked(serial) < 30 {
			break
		}
		if m.polling[serial] {
			continue
		}
		m.polling[serial] = true
		s.workers.Go(func() {
			defer func() { m.mu.Lock(); delete(m.polling, serial); m.mu.Unlock() }()
			target := b.Targets[serial]
			status := target.Inspect(ctx)
			if ctx.Err() == nil && s.ctx.Err() == nil {
				s.recordManagement(ctx, doc, serial, target, status)
			}
		})
	}
}

const wrongSystem = "configured Redfish system no longer matches the registered board"

func (s *Station) recordManagement(ctx context.Context, doc *object, serial string, c *stationboard.Control, status object) {
	valid := func() bool { return s.wiring.Load() == doc && ctx.Err() == nil && s.ctx.Err() == nil }
	if !valid() {
		return
	}
	s.mu.RLock()
	b := s.boards[serial]
	s.mu.RUnlock()
	observe := c.BMC != nil && c.BMC.ExpectedSerial != "" && status["identity_verified"] == true
	if observe || c.Redfish != nil && b == nil && status["reachable"] == true {
		host := ""
		if observe {
			host = c.BMC.Board
		}
		// Take scan only after acquiring the registry writer. When discovery
		// holds scan, release the writer before waiting and reuse this
		// observation. Both workers tick every three seconds, so discarding
		// the observation can repeatedly collide with the same scan.
		wait, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		var record *stationtask.BoardRecord
		var err error
		for valid() {
			locked, busy := false, false
			record, err = s.registry.RegisterManaged(ctx, serial, c.Provider, c.Resource, host, func() bool {
				locked = s.scan.TryLock()
				busy = !locked
				return locked && valid()
			})
			if locked {
				defer s.scan.Unlock()
				b = s.boards[serial]
				break
			}
			if s.degrading() {
				break
			}
			if !busy {
				return
			}
			if s.lockScan(wait) != nil {
				return
			}
			s.scan.Unlock()
		}
		if !valid() {
			return
		}
		if err == nil && record != nil {
			var candidate *board
			candidate, err = newBoard(*record, "")
			if err == nil && observe && text(candidate.info, "management_id") != "" && candidate.info["management_id"] != c.Resource {
				err = staleWiring()
			}
			if err == nil && b == nil {
				b = candidate
				s.mu.Lock()
				s.boards[serial] = b
				s.mu.Unlock()
			}
		}
		if err != nil || record == nil {
			if observe {
				status["identity_verified"], status["availability"], status["error"] = false, "unknown", "configured BMC module could not be associated with the registered board"
			} else {
				status["reachable"], status["actions"], status["power_state"], status["error"] = false, []string{}, "Unknown", "Redfish registration failed"
			}
		}
	}
	if c.Redfish != nil && b != nil && b.info["serial_source"] == "redfish" && b.info["management_id"] != c.Resource {
		status["reachable"], status["actions"], status["power_state"], status["error"] = false, []string{}, "Unknown", wrongSystem
	}
	m := &s.management
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.doc == doc && valid() {
		m.status[serial] = status
	}
}

func (s *Station) managementStatus(serial string) (*stationboard.Control, object) {
	doc := s.wiring.Load()
	b := s.managementBook(doc)
	if b == nil {
		return nil, nil
	}
	m := &s.management
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.doc != doc {
		return nil, nil
	}
	return b.Targets[serial], maps.Clone(m.status[serial])
}

func (s *Station) managementDiagnostics() []object {
	out := []object{}
	b := s.managementBook(s.wiring.Load())
	if b == nil {
		return out
	}
	for _, serial := range slices.Sorted(maps.Keys(b.Targets)) {
		c, state := s.managementStatus(serial)
		if c == nil {
			continue
		}
		label := "pending"
		if state["reachable"] == true {
			label = "verified"
			if c.BMC != nil {
				label = "identity-unverified"
				if state["identity_verified"] == true {
					label = "mapping-verified"
				}
			}
		} else if state != nil {
			switch state["error"] {
			case redfish.ErrTLSVerification.Error():
				label = "certificate-unverified"
			case redfish.ErrProcessorAbsent.Error():
				label = "processor-absent"
			case redfish.ErrSystemIdentity.Error(), redfish.ErrSystemMapping.Error(), redfish.ErrProcessorIdentity.Error(), redfish.ErrChassisIdentity.Error(), wrongSystem:
				label = "identity-unverified"
			default:
				label = "read-failed"
			}
		}
		out = append(out, object{"id": fingerprint(serial)[:16], "provider": c.Provider, "state": label, "checked_at": state["checked_at"]})
	}
	return out
}

func (s *Station) managementCapabilities(serial string, out object) {
	c, status := s.managementStatus(serial)
	if c == nil {
		return
	}
	if c.BMC != nil {
		if status == nil {
			status = object{"provider": "bmc"}
		}
		out["management"] = status
		return
	}
	supported, _ := status["actions"].([]string)
	actions, _ := out["actions"].([]string)
	providers, routes := child(out, "providers"), child(out, "routes")
	out["actions"] = slices.DeleteFunc(actions, func(action string) bool {
		if providers[action] != "redfish" || slices.Contains(supported, action) {
			return false
		}
		delete(providers, action)
		delete(routes, action)
		return true
	})
}

func (s *Station) managementLinks(v view, row object) {
	c, status := s.managementStatus(v.serial())
	if c == nil || status == nil && c.BMC != nil {
		return
	}
	if c.BMC != nil {
		observation := object{}
		for _, key := range []string{"provider", "reachable", "identity_verified", "availability", "checked_at", "source"} {
			if value, ok := status[key]; ok {
				observation[key] = value
			}
		}
		row["management_observation"] = observation
		return
	}
	if status != nil {
		row["management"] = status
	}
	links, ok := row["links"].(stationuart.BoardLinks)
	if !ok || links.Control == nil {
		return
	}
	link := links.Control
	supported, _ := status["actions"].([]string)
	hasRedfish := false
	link.Capabilities = slices.DeleteFunc(link.Capabilities, func(capability string) bool {
		action := strings.TrimPrefix(capability, "hardware-")
		if !slices.Contains(link.Routes[action], "redfish") {
			return false
		}
		if slices.Contains(supported, action) {
			hasRedfish = true
			return false
		}
		delete(link.Routes, action)
		return true
	})
	if !hasRedfish && link.Providers != nil {
		*link.Providers = slices.DeleteFunc(*link.Providers, func(p string) bool { return p == "redfish" })
	}
	if status["reachable"] == true {
		link.State = "connected"
	} else if len(link.Capabilities) == 0 {
		link.State = "unknown"
	}
}
