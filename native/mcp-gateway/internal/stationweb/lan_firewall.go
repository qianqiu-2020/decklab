//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// Use the same listener snapshot as the addresses shown to the owner. Never
// ask a browser to supply a program path, interface or port to inspect.
func (s *Server) addFirewallNotice(r *http.Request, payload object, policy *webTLS, status object) {
	if payload["admin_browser_session"] != true || payload["admin_signed_in"] != true {
		return
	}
	if s.cfg.PublicOrigin != "" && s.cfg.Fleet == nil {
		// A separately managed reverse proxy can terminate on another machine.
		return
	}
	port := s.cfg.LocalPort
	switch status["state"] {
	case "active":
		pending, _ := status["pending_listeners"].(int)
		if policy == nil || policy.localOnly || pending != 0 {
			return
		}
		port, _ = status["port"].(int)
	case nil, "disabled":
		if s.cfg.LocalBind == nil || s.cfg.LocalBind.IsLoopback() || s.publicOrigin() != "" {
			return
		}
	default:
		return
	}
	if port < 1 || port > 65535 {
		return
	}
	notice := object{"port": port}
	payload["windows_firewall"] = notice
	// The normal access poll is cheap. Only a visible owner view asks for
	// the read-only check, using a same-origin-only custom request header.
	if r.Header.Get("X-DeckLab-Check") != "windows-firewall" {
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return
	}
	if r.Header.Get("Origin") != "" && !s.sameOrigin(r) {
		return
	}
	if result := s.firewall.read(r.Context(), port, inspectFirewall); result != nil {
		notice["profiles"] = result
	}
}

type firewallChecks struct {
	mu     sync.Mutex
	active *firewallReading
}
type firewallReading struct {
	port     int
	ready    chan struct{}
	profiles map[string]string
}

// A registration redirect and opening another sharing panel can overlap.
// Bound the single read, even when all clients navigate away.
func (c *firewallChecks) read(ctx context.Context, port int, probe func(context.Context, int) []byte) map[string]string {
	if ctx.Err() != nil {
		return nil
	}
	c.mu.Lock()
	f := c.active
	if f == nil || f.port != port {
		f = &firewallReading{port: port, ready: make(chan struct{})}
		c.active = f
		go func() {
			check, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			f.profiles = parseFirewallProfiles(probe(check, port), port)
			// A manual recheck after editing the rules must see fresh data.
			c.mu.Lock()
			if c.active == f {
				c.active = nil
			}
			close(f.ready)
			c.mu.Unlock()
		}()
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil
	case <-f.ready:
		return f.profiles
	}
}

// Never expose a command error, adapter name, program path or rule text.
func parseFirewallProfiles(data []byte, port int) map[string]string {
	var rows []struct {
		Profile, Status string
		TCP             int
	}
	if json.Unmarshal(data, &rows) != nil || len(rows) < 1 || len(rows) > 3 {
		return nil
	}
	out := map[string]string{}
	for _, row := range rows {
		if row.TCP != port || out[row.Profile] != "" {
			return nil
		}
		switch row.Profile {
		case "Domain", "Private", "Public":
		default:
			return nil
		}
		switch row.Status {
		case "Allowed", "Subnet", "Review", "Missing", "FirewallOff":
		default:
			return nil
		}
		out[row.Profile] = row.Status
	}
	return out
}
