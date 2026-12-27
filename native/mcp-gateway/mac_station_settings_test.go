//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
)

func TestMacStationServicePaths(t *testing.T) {
	for _, managed := range []bool{false, true} {
		t.Run(map[bool]string{true: "managed", false: "foreground"}[managed], func(t *testing.T) {
			root, base := macStationFixture(t)
			token := rand.Text()
			t.Setenv("DECKLAB_AUTH_TOKEN", token)
			ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
			ready := make(chan string, 1)
			done := make(chan error, 1)
			go func() {
				done <- serveMacStation(ctx, root, base, []string{"--port", "0"}, managed, func(url, collector string) {
					if url == "" && collector == "" && managed {
						// The managed process temporarily withdraws its status on relocation.
						return
					}
					if fi, err := os.Stat(collector); err != nil || fi.Mode()&os.ModeSocket == 0 {
						t.Error("published listener without its active collector", err)
					}
					select {
					case ready <- url:
					case <-ctx.Done():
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
			var origin string
			next := func() {
				t.Helper()
				select {
				case origin = <-ready:
					if origin == "" {
						t.Fatal("station stopped before readiness")
					}
				case <-ctx.Done():
					t.Fatal("no station readiness")
				}
			}
			next()
			type doc = map[string]any
			client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}
			api := func(path string, body doc, want int) doc {
				t.Helper()
				method := "GET"
				var input bytes.Buffer
				if body != nil {
					method = "POST"
					if err := json.NewEncoder(&input).Encode(body); err != nil {
						t.Fatal(err)
					}
				}
				req, err := http.NewRequestWithContext(ctx, method, origin+"api/"+path, &input)
				if err != nil {
					t.Fatal(err)
				}
				req.SetBasicAuth("decklab", token)
				req.Header.Set("Content-Type", "application/json")
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				var result doc
				if err = json.NewDecoder(res.Body).Decode(&result); err != nil {
					t.Fatal(path, res.StatusCode, err)
				}
				if res.StatusCode != want {
					t.Fatalf("%s returned %d want %d, %v", path, res.StatusCode, want, result["error"])
				}
				return result
			}
			get := func() doc { return api("settings", nil, 200) }
			settings := get()
			var socketLimit, readOnly bool
			for _, raw := range settings["fields"].([]any) {
				f := raw.(doc)
				switch f["name"] {
				case "BASE":
					readOnly = f["read_only"] == true
				case "SOCKET":
					socketLimit = f["max_bytes"] == float64(103)
				}
			}
			if readOnly != managed || !socketLimit {
				t.Fatal("incorrect service path capabilities")
			}
			edit := func(action string, env doc, code int) any {
				t.Helper()
				return api("settings", doc{"action": action, "revision": get()["revision"], "configuration": doc{"version": 1, "environment": env}}, code)["revision"]
			}
			apply := func(revision any, code int) {
				t.Helper()
				api("settings", doc{"action": "activate", "revision": revision}, code)
				if code == 202 {
					next()
					status := get()
					if status["active_revision"] != revision || status["activation"].(doc)["state"] != "applied" {
						t.Fatal("activation not confirmed", status["activation"])
					}
				}
			}
			other := filepath.Join(root, "other")
			for _, action := range []string{"preview", "save"} {
				for _, value := range []string{filepath.Join(base, "agent.sock"), filepath.Join(root, strings.Repeat("界", 36))} {
					edit(action, doc{"SOCKET": value}, 400)
				}
				if managed {
					edit(action, doc{"BASE": other}, 400)
				}
			}
			if settings["revision"] != get()["revision"] {
				t.Fatal("invalid paths must not be saved")
			}
			// A Web-only change must leave the existing worker listening.
			agent := filepath.Join(base, "agent.sock")
			before, err := os.Stat(agent)
			if err != nil {
				t.Fatal(err)
			}
			apply(edit("save", doc{"UI_LANGUAGE": "en"}, 200), 202)
			if after, e := os.Stat(agent); e != nil || !os.SameFile(before, after) {
				t.Fatal("ordinary web restart replaced the Agent")
			}
			model := func(dir string) {
				t.Helper()
				status := api("device-agent", nil, 200)
				if status["configured"] != false {
					t.Fatal("unexpected existing Agent data")
				}
				value := strings.Repeat("7", 32)
				api("device-agent/config", doc{"url": "https://127.0.0.1:1/chat/completions", "key": rand.Text(), "expected_revision": status["config_revision"], "request_id": value}, 200)
				if _, err := os.Stat(filepath.Join(dir, "device-agent.json")); err != nil || api("device-agent", nil, 200)["config_revision"] != value {
					t.Fatal("Agent is not using the active base")
				}
			}
			model(base)
			// A failed activation keeps the old Agent and listener available.
			if !managed {
				lock, err := stationowner.Acquire(other)
				if err != nil {
					t.Fatal(err)
				}
				rev := edit("save", doc{"BASE": other}, 200)
				apply(rev, 409)
				if err = lock.Close(); err != nil {
					t.Fatal(err)
				}
				// The proposed base is now available. Starting again with
				// the same launch directory must fail before opening it.
				duplicate, stop := context.WithTimeout(ctx, 5*time.Second)
				err = serveMacStation(duplicate, root, base, []string{"--port", "0"}, false, func(string, string) {
					t.Error("duplicate station became ready")
				})
				stop()
				if !errors.Is(err, stationowner.ErrBusy) {
					t.Fatal("second start after a pending edit", err)
				}
				if _, err = os.Stat(filepath.Join(other, "registry.sqlite3")); !os.IsNotExist(err) {
					t.Fatal("duplicate station already opened the proposed collector", err)
				}
				if api("device-agent", nil, 200)["configured"] != true {
					t.Fatal("Agent unavailable after rejected activation")
				}
				apply(rev, 202)
				model(other)
				base = other
			}
			socket := filepath.Join(root, "new.sock")
			apply(edit("save", doc{"SOCKET": socket}, 200), 202)
			if _, err = os.Lstat(filepath.Join(base, "decklab.sock")); !os.IsNotExist(err) {
				t.Fatal("old collector socket remains")
			}
			for _, p := range []string{socket, agent} {
				if st, e := os.Stat(p); e != nil || st.Mode()&os.ModeSocket == 0 {
					t.Fatal("private service listener missing", p, e)
				}
			}
			if api("device-agent", nil, 200)["configured"] != true {
				t.Fatal("Agent lost after collector socket change")
			}
			api("devices", nil, 200)
		})
	}
}
