//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"net"
	"os"
	"reflect"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestLANFirewallBrowserScope(t *testing.T) {
	s := fixture(t, nil, func(c *Config) {
		c.LocalBind = net.IPv4zero
		c.LocalPort = 8898
	})
	active := object{"state": "active", "port": 9443}
	lan := &webTLS{dedicated: true, center: true}
	for _, tc := range []struct {
		name           string
		owner, session bool
		tls            *webTLS
		status         object
		port           int
	}{
		{"managed HTTPS", true, true, lan, active, 9443},
		{"local cert", true, true, &webTLS{}, active, 9443},
		{"HTTP only", true, true, nil, object{"state": "disabled"}, 8898},
		{"local HTTPS", true, true, &webTLS{localOnly: true}, active, 0},
		{"unbound HTTPS", true, true, nil, active, 0},
		{"waiting", true, true, lan, object{"state": "active", "port": 9443, "pending_listeners": 1}, 0},
		{"failure", true, true, lan, object{"state": "failed", "port": 9443}, 0},
		{"invalid port", true, true, lan, object{"state": "active", "port": 65536}, 0},
		{"bearer", true, false, lan, active, 0},
		{"collaborator", false, true, lan, active, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := object{"admin_signed_in": tc.owner, "admin_browser_session": tc.session}
			s.addFirewallNotice(request("/api/access?port=22", ""), payload, tc.tls, tc.status)
			x, ok := payload["windows_firewall"].(object)
			if ok != (tc.port != 0) || ok && (x["port"] != tc.port || len(x) != 1) || s.firewall.active != nil {
				t.Fatal("unexpected automatic inspection", x)
			}
		})
	}
	s.cfg.LocalBind = net.IPv4(127, 0, 0, 1)
	owner := object{"admin_signed_in": true, "admin_browser_session": true}
	s.addFirewallNotice(request("/api/access", ""), owner, nil, nil)
	if owner["windows_firewall"] != nil {
		t.Fatal("promoted a loopback listener")
	}
	s.cfg.PublicOrigin = "https://gateway.example.test"
	s.addFirewallNotice(request("/api/access", ""), owner, lan, active)
	if owner["windows_firewall"] != nil {
		t.Fatal("guessed a reverse proxy port")
	}
	s.cfg.PublicOrigin = ""
	r := request("/api/access", "")
	r.Header.Set("X-DeckLab-Check", "windows-firewall")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	s.addFirewallNotice(r, owner, lan, active)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Origin", "https://other.example.test")
	s.addFirewallNotice(r, owner, lan, active)
	if s.firewall.active != nil {
		t.Fatal("started a cross-origin check")
	}
}

func TestLANFirewallResult(t *testing.T) {
	ok := []byte(`[{"Profile":"Domain","Status":"Subnet","TCP":9443},{"Profile":"Private","Status":"Missing","TCP":9443,"Name":"ignored"}]`)
	if profiles := parseFirewallProfiles(ok, 9443); !reflect.DeepEqual(profiles, map[string]string{"Private": "Missing", "Domain": "Subnet"}) {
		t.Fatal(profiles)
	}
	for _, x := range []string{
		"Access denied", "[]", "null",
		`[{"Profile":"Public","Status":"Allowed","TCP":8443}]`,
		`[{"Profile":"Guest","Status":"Allowed","TCP":9443}]`,
		`[{"Profile":"Public","Status":"unexpected","TCP":9443}]`,
		`[{"Profile":"Public","Status":"Review","TCP":9443},{"Profile":"Public","Status":"Allowed","TCP":9443}]`,
	} {
		if parseFirewallProfiles([]byte(x), 9443) != nil {
			t.Fatal("accepted ambiguous results")
		}
	}
}

func TestLANFirewallConcurrentAndCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var checks firewallChecks
		var count atomic.Int32
		release := make(chan struct{})
		probe := func(ctx context.Context, port int) []byte {
			n := count.Add(1)
			select {
			case <-release:
			case <-ctx.Done():
				return nil
			}
			if port == 8443 {
				if n == 1 {
					return []byte(`[{"Profile":"Private","Status":"Missing","TCP":8443}]`)
				}
				return []byte(`[{"Profile":"Private","Status":"Allowed","TCP":8443}]`)
			}
			return nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first, second := make(chan map[string]string, 1), make(chan map[string]string, 1)
		go func() { first <- checks.read(ctx, 8443, probe) }()
		go func() { second <- checks.read(t.Context(), 8443, probe) }()
		synctest.Wait()
		cancel()
		if <-first != nil || checks.read(ctx, 8443, probe) != nil {
			t.Fatal("canceled")
		}
		close(release)
		if got := <-second; got["Private"] != "Missing" || count.Load() != 1 {
			t.Fatal("concurrent check was not shared", got)
		}
		if got := checks.read(t.Context(), 8443, probe); got["Private"] != "Allowed" {
			t.Fatal("recheck reused an old result", got)
		}
		if checks.read(t.Context(), 9443, probe) != nil || count.Load() != 3 {
			t.Fatal("reused a result for another port")
		}
	})
}

// Explicit opt-in only on a Windows test host. No listener or rule is created.
func TestWindowsFirewallReadOnly(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("DECKLAB_TEST_WINDOWS_FIREWALL") != "1" {
		t.Skip("needs an isolated Windows network profile")
	}
	s := fixture(t, nil, func(c *Config) {
		c.LocalBind = net.IPv4zero
		c.LocalPort = 8898
		c.HTTPS = object{"state": "active", "port": 19443}
	})
	s.https = &webTLS{center: true, dedicated: true}
	login := request("/login", "password=test+password+only")
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	login.Header.Set("Origin", "http://"+login.Host)
	signed := call(t, s, login, 303)
	r := request("/api/access", "")
	r.AddCookie(signed.Result().Cookies()[0])
	first := output(t, call(t, s, r, 200))
	if first["windows_firewall"] == nil || s.firewall.active != nil {
		t.Fatal("ordinary access poll")
	}
	r.Header.Set("X-DeckLab-Check", "windows-firewall")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	start := time.Now()
	response := output(t, call(t, s, r, 200))
	notice, _ := response["windows_firewall"].(object)
	profiles, _ := notice["profiles"].(object)
	if len(profiles) == 0 {
		t.Fatal("no verified profiles", notice)
	}
	t.Logf("read only, took %v: %v", time.Since(start), notice)
}
