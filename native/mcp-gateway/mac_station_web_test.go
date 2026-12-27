//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"crypto/rand"
	"io"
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
	for _, managed := range []bool{false, true} {
		t.Run(map[bool]string{true: "managed", false: "foreground"}[managed], func(t *testing.T) {
			root, base := macStationFixture(t)
			const bind = "127.0.0.2"
			if managed {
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
