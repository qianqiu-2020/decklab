package stationupdate

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWebProbeManagedHTTPS(t *testing.T) {
	var redirected atomic.Bool
	other := httptest.NewUnstartedServer(http.NotFoundHandler())
	other.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			redirected.Store(true)
		}
	}
	other.StartTLS()
	defer other.Close()
	const page = "verified index"
	sha := digest([]byte(page))
	for _, tc := range []struct {
		name       string
		status     int
		want, head bool
	}{
		{"ordinary", 200, true, false},
		{"changed-body", 200, false, false},
		{"managed", 303, true, true},
		{"wrong-tag", 303, false, true},
		{"duplicate-tag", 303, false, true},
		{"oversize", 303, false, true},
		{"wrong-encoding", 303, false, true},
		{"login", 303, false, false},
		{"denied", 401, false, false},
		{"denied-head", 303, false, true},
		{"different-pid", 303, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var head atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.name == "different-pid" || r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("Accept-Encoding") != "identity" {
					t.Error("unexpected probe or authorization")
					w.WriteHeader(403)
					return
				}
				if r.URL.Path == "/healthz" {
					fmt.Fprintf(w, `{"ok":true,"role":"control","pid":%d,"web_assets_supported":true,"web_assets":null,"web_runtime":null}`, os.Getpid())
					return
				}
				if r.URL.Path != "/index.html" {
					t.Error("unexpected route")
					return
				}
				if r.Method == http.MethodGet {
					if tc.name == "login" {
						w.Header().Set("Location", "/login")
					} else {
						w.Header().Set("Location", other.URL+"/index.html")
					}
					w.WriteHeader(tc.status)
					if tc.name == "changed-body" {
						fmt.Fprint(w, "other page")
					} else {
						fmt.Fprint(w, page)
					}
					return
				}
				if r.Method != http.MethodHead || head.Swap(true) {
					t.Error("unexpected metadata probe")
				}
				w.Header().Set("ETag", `W/"`+sha+`-identity"`)
				w.Header().Set("Content-Length", fmt.Sprint(len(page)))
				switch tc.name {
				case "wrong-tag":
					w.Header().Set("ETag", `W/"`+strings.Repeat("0", 64)+`-identity"`)
				case "duplicate-tag":
					w.Header().Add("ETag", `W/"different"`)
				case "oversize":
					w.Header().Set("Content-Length", "3000000")
				case "wrong-encoding":
					w.Header().Set("Content-Encoding", "gzip")
				case "denied-head":
					w.WriteHeader(403)
				}
			}))
			defer server.Close()
			probe := webProbe{server.Listener.Addr().String(), "fixture"}
			pid := os.Getpid()
			if tc.name == "different-pid" {
				pid = 1 << 30
			}
			if ok := probe.healthy(t.Context(), pid, nil, sha); ok != tc.want || tc.head != head.Load() || redirected.Load() {
				t.Fatalf("healthy=%v, head=%v, followed redirect=%v", ok, head.Load(), redirected.Load())
			}
		})
	}
}
