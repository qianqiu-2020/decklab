//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Only a direct request to the recorded listener can use this opt-in mode.
// A client header or proxy address is never sufficient to identify the user.
var tailnetIPv4 = netip.MustParsePrefix("100.64.0.0/10")
var tailnetIPv6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")

func privateStationRequest(r *http.Request, base string) bool {
	return direct(r) && privateHeaders(r) || filepath.IsAbs(base) && tailnetOwner(r, base, nil)
}

func privateHeaders(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" || len(r.Header.Values("Origin")) > 1 {
		return false
	}
	return unforwardedHeaders(r)
}

func unforwardedHeaders(r *http.Request) bool {
	for key := range r.Header {
		k := strings.ToLower(key)
		if k == "forwarded" || k == "x-real-ip" || strings.HasPrefix(k, "x-forwarded-") || strings.HasPrefix(k, "tailscale-") {
			return false
		}
	}
	return true
}

func tailnetOwner(r *http.Request, base string, localAPI http.RoundTripper) bool {
	if len(r.Header.Values("Authorization")) != 0 || !privateHeaders(r) {
		return false
	}
	remote, e := netip.ParseAddrPort(r.RemoteAddr)
	addr, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if e != nil || addr == nil || addr.Port <= 0 || addr.Port > 65535 {
		return false
	}
	ip := addr.AddrPort().Addr().Unmap()
	family := tailnetIPv4
	if ip.Is6() {
		family = tailnetIPv6
	}
	if !family.Contains(ip) || !family.Contains(remote.Addr().Unmap()) {
		return false
	}
	scheme, port := "http", 80
	if r.TLS != nil {
		scheme, port = "https", 443
	}
	authority := ip.String()
	if ip.Is6() {
		authority = "[" + authority + "]"
	}
	if addr.Port != port {
		authority = net.JoinHostPort(ip.String(), strconv.Itoa(addr.Port))
	}
	if r.Host != authority || r.Header.Get("Origin") != "" && r.Header.Get("Origin") != scheme+"://"+authority {
		return false
	}
	path := filepath.Join(base, "tailscale-owner.json")
	fi, e := os.Lstat(path)
	if e != nil || !fi.Mode().IsRegular() || fi.Size() > 2048 {
		return false
	}
	f, e := os.Open(path)
	if e != nil {
		return false
	}
	owner, e := readObject(f, 2048)
	f.Close()
	id, ok := owner["user_id"].(json.Number)
	uid, parseErr := id.Int64()
	if e != nil || !ok || parseErr != nil || uid <= 0 || owner["address"] != ip.String() {
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	if localAPI == nil {
		tr := transport()
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/tailscale/tailscaled.sock")
		}
		localAPI = tr
	}
	req, e := http.NewRequestWithContext(ctx, "GET", "http://local-tailscaled.sock/localapi/v0/whois?addr="+url.QueryEscape(remote.Addr().Unmap().String()), nil)
	if e != nil {
		return false
	}
	res, e := localAPI.RoundTrip(req)
	if e != nil {
		return false
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return false
	}
	who, e := readObject(res.Body, 256<<10)
	if e != nil || agentObject(who["UserProfile"])["ID"] != id {
		return false
	}
	node := agentObject(who["Node"])
	if node == nil {
		return false
	}
	tags, ok := node["Tags"].([]any)
	return node["Tags"] == nil || ok && len(tags) == 0
}
