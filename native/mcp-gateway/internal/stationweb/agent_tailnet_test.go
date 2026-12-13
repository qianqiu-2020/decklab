//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
)

func TestAgentDirectTailnetOnly(t *testing.T) {
	base := t.TempDir()
	for _, family := range []netip.Prefix{tailnetIPv4, tailnetIPv6} {
		src := family.Addr().Next()
		dst := src.Next()
		local := net.TCPAddrFromAddrPort(netip.AddrPortFrom(dst, 8898))
		r := request("/api/device-agent", "")
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, local))
		r.RemoteAddr = netip.AddrPortFrom(src, 5555).String()
		r.Host = local.String()
		r.Header.Set("Origin", "http://"+r.Host)
		lookups := 0
		id := 42
		tags := []string{}
		api := backendFn(func(req *http.Request) (*http.Response, error) {
			lookups++
			if req.URL.Query().Get("addr") != src.String() || req.URL.Host != "local-tailscaled.sock" || req.URL.Path != "/localapi/v0/whois" {
				t.Fatal("wrong identity request")
			}
			w := httptest.NewRecorder()
			reply(w, 200, object{"UserProfile": object{"ID": id}, "Node": object{"Tags": tags}})
			return w.Result(), nil
		})
		if tailnetOwner(r, base, api) || lookups != 0 {
			t.Fatal("unconfigured listener trusted")
		}
		path := filepath.Join(base, "tailscale-owner.json")
		if e := os.WriteFile(path, []byte(agentBody(object{"address": dst.String(), "user_id": id})), 0600); e != nil {
			t.Fatal(e)
		}
		if !tailnetOwner(r, base, api) || lookups != 1 {
			t.Fatal("direct user rejected")
		}
		for _, h := range []string{"Forwarded", "X-Forwarded-Host", "X-Real-IP", "Tailscale-User-Login", "Authorization", "Origin", "Sec-Fetch-Site"} {
			other := r.Clone(r.Context())
			other.Header.Set(h, "cross-site")
			if tailnetOwner(other, base, api) || lookups != 1 {
				t.Fatal("untrusted header", h)
			}
		}
		id = 43
		if tailnetOwner(r, base, api) {
			t.Fatal("foreign identity")
		}
		id = 42
		tags = []string{"tag:fixture"}
		if tailnetOwner(r, base, api) {
			t.Fatal("tagged node")
		}
		r.RemoteAddr = "192.0.2.1:1234"
		if tailnetOwner(r, base, api) || lookups != 3 {
			t.Fatal("indirect source")
		}
	}
}
func TestAgentAllocationCannotStartSeparateWork(t *testing.T) {
	base := t.TempDir()
	s := agentFixture(t, AgentOptions{Base: base, Root: base}, nil)
	p := principal{actor: "test", grant: &stationaccess.Grant{Scope: "device", Role: "maintainer", Fleet: &stationaccess.Maintenance{Allocation: "reserved"}}}
	for _, path := range []string{"/api/device-agent", "/api/device-agent/check", "/api/board-agent", "/api/board-visual-test", "/api/visual-case-run"} {
		w := httptest.NewRecorder()
		if !s.agentRoute(w, request(path, "{}"), p) || w.Code != 409 || output(t, w)["code"] != "maintenance-lease-route-unavailable" {
			t.Fatal("allocation accepted an independent task", path)
		}
	}
}
