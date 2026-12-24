//go:build decklab_registry_slice

package stationfleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationowner"
)

func certificatePath(base string) string {
	return filepath.Join(base, "web-tls", "center-server.pem")
}

// SetTLSMode records whether DeckLab controls the deployed certificate.
// An independent HTTPS endpoint cannot attest immediate withdrawal.
func (n *Node) SetTLSMode(mode, cert string) {
	n.mu.Lock()
	n.externalTLS = mode != "center-issued" && (mode != "" && mode != "auto" || cert != "")
	n.mu.Unlock()
}

func certificateLock(ctx context.Context, base string) (*stationowner.Lock, error) {
	path := certificatePath(base)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil, stationowner.ErrSettings
	}
	return lock(ctx, path)
}

// RetiredDomain protects a reused DNS name even on an existing TLS connection.
// IP addresses and other listeners must remain usable during re-issuance.
func (n *Node) RetiredDomain(authority string) bool {
	if strings.Contains(authority, ":") {
		if host, _, err := net.SplitHostPort(authority); err == nil {
			authority = host
		}
	}
	name := strings.ToLower(strings.TrimSuffix(authority, "."))
	if !strings.Contains(name, ".") || net.ParseIP(name) != nil {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if c := n.certificate; c != nil && slices.Contains(c.Names, name) {
		n.checkFileLocked(c)
	}
	return n.retiredDomains[name]
}

func (n *Node) rememberLocked(names []string) {
	for _, name := range names {
		if _, err := netip.ParseAddr(name); err != nil {
			if n.retiredDomains == nil {
				n.retiredDomains = make(map[string]bool)
			}
			n.retiredDomains[strings.ToLower(name)] = true
		}
	}
}

// An offline maintenance process uses the same file lock. Fail closed if a
// different process has already removed or replaced the certificate.
func (n *Node) checkFileLocked(c *Certificate) {
	if c.file == nil {
		return
	}
	if current, err := os.Lstat(certificatePath(n.base)); err == nil && os.SameFile(c.file, current) &&
		current.Size() == c.file.Size() && current.ModTime().Equal(c.file.ModTime()) {
		return
	}
	n.rememberLocked(c.Names)
	n.certificate, n.certificateStatus = nil, "checking"
}

// Caller holds the certificate file lock through the center request and local
// commit. A lost response or crash must not revive the old SAN on restart.
func (n *Node) withdraw() ([]byte, error) {
	path := certificatePath(n.base)
	data, err := stationowner.ReadPrivate(path, 1<<20)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var saved certificateRecord
	if err == nil {
		header, _, ok := bytes.Cut(data, []byte("\n"))
		if !ok || json.Unmarshal(header, &saved) != nil {
			return nil, invalidCertificate
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	n.mu.Lock()
	n.rememberLocked(saved.Names)
	if n.certificate != nil {
		n.rememberLocked(n.certificate.Names)
	}
	n.certificate, n.certificateStatus = nil, "checking"
	n.mu.Unlock()
	return data, nil
}

func (n *Node) releaseRequest(ctx context.Context, c settings, route string, body object) (object, error) {
	if !c.Automatic || !strings.HasPrefix(c.Center, "https://") {
		return n.center(ctx, c.Center, route, c.Token, body)
	}
	active, _ := n.Active()
	data, err := n.withdraw()
	if err != nil {
		return nil, err
	}
	// An explicitly configured reverse proxy may still serve this name.
	public, _ := url.Parse(n.publicOrigin)
	n.mu.Lock()
	withdrawn := !n.externalTLS && public != nil && (net.ParseIP(public.Hostname()) != nil ||
		!strings.HasPrefix(strings.ToLower(public.Hostname()), strings.ToLower(c.Name)+"."))
	n.mu.Unlock()
	reply, err := n.centerRequest(ctx, c.Center, route, c.Token, body, withdrawn)
	if err != nil && !uncertain(err) && len(data) != 0 {
		// A name conflict must not force a second signing request. Reuse
		// the original file only after confirming the complete assignment.
		answer, e := n.center(ctx, c.Center, "station-certificate", c.Token, object{})
		var previous certificateRecord
		line, _, ok := bytes.Cut(data, []byte("\n"))
		if e == nil && ok && json.Unmarshal(line, &previous) == nil &&
			previous.Identity == [2]string{c.Center, c.ID} && slices.Equal(previous.Names, certificateNames(answer)) &&
			(answer["self_enrolled_name"] == nil || answer["self_enrolled_name"] == c.Name) {
			path := certificatePath(n.base)
			if stationowner.ReplacePrivate(path, data, nil) == nil && active != nil &&
				active.Identity == previous.Identity && slices.Equal(active.Names, previous.Names) {
				// Keep an existing browser session usable on a confirmed
				// refusal. The published certificate itself is immutable.
				if file, err := os.Lstat(path); err == nil {
					restored := *active
					restored.file = file
					n.publish(&restored, "active")
				}
			}
		}
	}
	return reply, err
}

// A lost rename reply must be reconciled by querying the original station's
// registration, never by matching a DNS alias or replaying the rename.
func (n *Node) reconcileName(ctx context.Context, cfg *settings, name string) error {
	if !stationName.MatchString(name) {
		return changed
	}
	guard, err := lock(ctx, filepath.Join(n.base, "fleet-node.settings"))
	if err != nil {
		return err
	}
	defer guard.Close()
	current, err := n.config(ctx)
	if err != nil {
		return err
	}
	if !current.Enrolled || !current.Automatic || current.ID != cfg.ID || current.Center != cfg.Center ||
		current.Token != cfg.Token || current.Name != cfg.Name {
		return changed
	}
	current.Name = name
	current.Revision++
	if err := n.save(ctx, current); err != nil {
		return err
	}
	*cfg = current
	n.notify(false)
	return nil
}
