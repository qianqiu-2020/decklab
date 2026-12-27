//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"net"
	"runtime"
	"slices"
	"testing"
	"time"
)

// macOS assigns only 127.0.0.1 on lo0 by default. Exercise two actual
// listeners there without provisioning additional addresses on the host.
func secondaryLoopback() string {
	if runtime.GOOS == "darwin" {
		return "::1"
	}
	return "127.0.0.2"
}

func TestManagedHTTPSBindFailureDoesNotStopRenewal(t *testing.T) {
	for _, partial := range []bool{false, true} {
		name := "all-unavailable"
		if partial {
			name = "loopback-still-available"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := fixture(t, nil, func(c *Config) { managedFleet(t, c, dir, false) })
			busy, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer busy.Close()
			_, port, _ := net.SplitHostPort(busy.Addr().String())
			list := "127.0.0.1"
			if partial {
				list = secondaryLoopback() + "," + list
			}
			env := map[string]string{"HTTPS_PORT": port, "HTTPS_BIND": "", "HTTPS_LISTEN_ADDRESSES": list, "HTTPS_CERT_MODE": "center-issued"}
			stop := s.StartHTTPS(t.Context(), dir, "0.0.0.0", env)
			defer stop()
			status := s.httpsStatus()
			if _, message := s.cfg.Fleet.Active(); message == "" || status["certificate_status"] == nil {
				t.Fatalf("no certificate manager after bind error: %v", status)
			}
			if status["phase"] != "bind" || status["pending_listeners"] != 1 || (status["state"] == "active") != partial {
				t.Fatalf("incorrect bind status: %v", status)
			}
			if len(s.navigationOrigins()) != 0 || len(s.setupOrigins()) != 0 {
				t.Fatal("unreachable destination advertised")
			}
			if partial {
				verifyListener(t, net.JoinHostPort(secondaryLoopback(), port))
			}
		})
	}
}

func verifyListener(t *testing.T, addr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestManagedHTTPSRecoversOnlyConfiguredListeners(t *testing.T) {
	dir := t.TempDir()
	s := fixture(t, nil, func(c *Config) { managedFleet(t, c, dir, false) })
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	_, port, _ := net.SplitHostPort(busy.Addr().String())
	env := map[string]string{"HTTPS_PORT": port, "HTTPS_BIND": "", "HTTPS_LISTEN_ADDRESSES": "127.0.0.1," + secondaryLoopback(), "HTTPS_CERT_MODE": "center-issued"}
	stop := s.startHTTPS(t.Context(), dir, "0.0.0.0", env, 10*time.Millisecond)
	defer stop()
	check := func(count int) {
		t.Helper()
		policy, _ := s.tlsState()
		if policy == nil || !policy.localOnly || len(policy.loopback) != count ||
			!slices.Contains(policy.loopback, "https://"+net.JoinHostPort(secondaryLoopback(), port)) {
			t.Fatalf("wrong loopback listeners: %+v", policy)
		}
		if origins := s.navigationOrigins(); len(origins) != 0 {
			t.Fatal("advertised loopback to remote callers")
		}
	}
	check(1)
	old := s.httpsStatus()
	// The third address is available only on hosts with a loopback range.
	if runtime.GOOS != "darwin" {
		unused, err := net.Listen("tcp4", "127.0.0.3:"+port)
		if err != nil {
			t.Fatal("unexpected wildcard listener", err)
		}
		defer unused.Close()
	}
	busy.Close()
	deadline := time.Now().Add(5 * time.Second)
	for s.httpsStatus()["pending_listeners"] != nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	check(2)
	if old["pending_listeners"] != 1 || s.httpsStatus()["phase"] != nil {
		t.Fatal("stale or mutated listener snapshot")
	}
	verifyListener(t, "127.0.0.1:"+port)
	verifyListener(t, net.JoinHostPort(secondaryLoopback(), port))
}

func TestHTTPSRetryStopsWithServer(t *testing.T) {
	dir := t.TempDir()
	s := fixture(t, nil, func(c *Config) { managedFleet(t, c, dir, false) })
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	_, port, _ := net.SplitHostPort(busy.Addr().String())
	env := map[string]string{"HTTPS_PORT": port, "HTTPS_BIND": "", "HTTPS_CERT_MODE": "center-issued"}
	stop := s.startHTTPS(t.Context(), dir, "127.0.0.1", env, time.Millisecond)
	stop()
	busy.Close()
	for range 3 {
		time.Sleep(5 * time.Millisecond)
		l, err := net.Listen("tcp4", "127.0.0.1:"+port)
		if err != nil {
			t.Fatal("listener reopened after shutdown", err)
		}
		l.Close()
	}
}
