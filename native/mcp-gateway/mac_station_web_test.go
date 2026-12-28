//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationsettings"
)

func TestMacWebOrigins(t *testing.T) {
	for _, tc := range []struct {
		bind, host string
		local      bool
	}{
		{"0.0.0.0", "127.0.0.1", true},
		{"::", "[::1]", true},
		{"127.0.0.1", "127.0.0.1", true},
		{"::1", "[::1]", true},
		{"192.0.2.1", "192.0.2.1", false},
	} {
		addr, worker := macWebOrigins(tc.bind, 8898)
		want := "http://" + tc.host + ":8898"
		if addr != want+"/" || tc.local && worker != want || !tc.local && worker != "" {
			t.Fatal("incorrect browser or worker origin", tc.bind, addr, worker)
		}
	}
}

// The first browser visit must actually reach the local setup form. Use a
// loopback alias as the configured address so even a regression stays local.
func TestMacStationFirstSetupAddress(t *testing.T) {
	for _, mode := range []string{"foreground", "managed", "fresh"} {
		t.Run(mode, func(t *testing.T) {
			managed := mode != "foreground"
			root, base := macStationFixture(t)
			bind := "127.0.0.2"
			var target string
			if mode == "fresh" {
				bind = "0.0.0.0"
				listener, err := net.Listen("tcp4", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				target = listener.Addr().String()
				listener.Close()
				// A list of local addresses is valid only with a wildcard
				// primary bind. Exercise the real listener without LAN access.
				t.Setenv("DECKLAB_HTTPS_LISTEN_ADDRESSES", "127.0.0.1")
				t.Setenv("DECKLAB_HTTPS_PORT", strings.TrimPrefix(target, "127.0.0.1:"))
				t.Setenv("DECKLAB_HTTPS_CERT_MODE", "self-signed")
			} else if managed {
				if err := os.MkdirAll(base, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(stationconfig.Path(base), []byte(`{"version":1,"environment":{"BIND":"127.0.0.2"}}`), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv("DECKLAB_BIND", bind)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			ready := make(chan string, 1)
			done := make(chan error, 1)
			go func() {
				done <- serveMacStation(ctx, root, base, []string{"--port", "0"}, managed, func(origin, _ string) {
					if origin != "" {
						select {
						case ready <- origin:
						case <-ctx.Done():
						}
					}
				})
				close(ready)
			}()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			origin := <-ready
			if !strings.HasPrefix(origin, "http://127.0.0.1:") {
				t.Fatalf("incorrect initial setup origin: %s", origin)
			}
			client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			page, err := client.Get(origin + "setup")
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(page.Body)
			page.Body.Close()
			if err != nil || page.StatusCode != 200 || !strings.Contains(string(body), "<form") {
				t.Fatal("first visit cannot set a password")
			}
			if target != "" {
				if c, err := net.DialTimeout("tcp", target, time.Second); err == nil {
					c.Close()
					t.Fatal("HTTPS active before password")
				}
			}
			value := rand.Text()
			form := url.Values{"password": {value}, "confirm": {value}}
			req, err := http.NewRequestWithContext(ctx, "POST", origin+"setup", strings.NewReader(form.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", strings.TrimSuffix(origin, "/"))
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != 303 || res.Header.Get("Location") != "/?setup=workstation" {
				t.Fatalf("first setup failed: %s", res.Status)
			}
			if target != "" {
				ca, err := client.Get(origin + "DeckLab-Root-CA.cer")
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(ca.Body)
				ca.Body.Close()
				roots := x509.NewCertPool()
				if err != nil || ca.StatusCode != 200 {
					t.Fatalf("local root: %d, %v", ca.StatusCode, err)
				}
				if !roots.AppendCertsFromPEM(raw) {
					root, err := x509.ParseCertificate(raw)
					if err != nil {
						t.Fatal(err)
					}
					roots.AddCert(root)
				}
				c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", target, &tls.Config{RootCAs: roots})
				if err != nil {
					t.Fatal("fresh setup did not activate HTTPS", err)
				}
				c.Close()
			}
			saved, err := stationconfig.Saved(stationconfig.Path(base))
			env := stationconfig.ObjectAt(saved, "environment")
			if err != nil || env["AUTH_TOKEN"] != value || (managed && env["BIND"] != bind) || (!managed && env["BIND"] != nil) {
				t.Fatal("failed setup or listener preferences changed")
			}
			if managed {
				if got, err := stationsettings.MacInstallAddress(base); err != nil || got != bind+":8898" {
					t.Fatal("saved address not restored after setup", got, err)
				}
			}
		})
	}
}
