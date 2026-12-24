//go:build decklab_registry_slice

package stationfleet

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fixtureCRL = "https://ca.example.test/desktop.crl"

func registeredNode(t *testing.T, server *httptest.Server, base string) (*Node, manager) {
	t.Helper()
	n := testNode(t, base, nil)
	n.defaults = trusted(server)
	cfg, err := n.config(t.Context())
	checked(t, err)
	if !cfg.Enrolled {
		cfg = settings{Enrolled: true, Automatic: true, Name: "desk", Revision: 2, ID: newID(), Token: token(40), Center: server.URL}
		checked(t, n.save(t.Context(), cfg))
	}
	return n, manager{node: n, port: 8443, path: certificatePath(n.base), automatic: true}
}

func TestManagedNameTransition(t *testing.T) {
	for _, mode := range []string{"rename", "unenroll", "lost-rename", "lost-unenroll", "old-center", "offline", "conflict", "conflict-offline", "same-name", "stale", "busy", "external", "proxy", "cache-error"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			sign := sampleIssuer(t)
			base := t.TempDir()
			var issued, mutations atomic.Int64
			var first, other *Node
			var moved, retired, offline atomic.Bool
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := fixtureBody(t, r)
				header := r.Header.Get("X-DeckLab-Release-Domain")
				if r.URL.Path == "/api/fleet/station-certificate" {
					if header != "" {
						t.Error("release header on certificate request")
					}
					if offline.Load() {
						w.WriteHeader(503)
						return
					}
					if retired.Load() {
						w.WriteHeader(401)
						return
					}
					label := "desk"
					if moved.Load() {
						label = "bench"
					}
					answer := object{"names": []string{label + ".example.test", "192.0.2.7"}}
					if csr := str(body, "csr"); csr != "" {
						sign(answer, csr, issued.Add(1), 48*time.Hour, "")
					} else if mode != "old-center" {
						answer["self_enrolled_name"] = label
					}
					json.NewEncoder(w).Encode(answer)
					return
				}
				mutations.Add(1)
				if (header == "1") != (mode != "external" && mode != "proxy") {
					t.Errorf("wrong release consent %q", header)
				}
				for _, n := range []*Node{first, other} {
					if active, _ := n.Active(); active != nil || n.PublicOrigin() != "" || !n.RetiredDomain("DESK.example.test.:8443") || n.RetiredDomain("192.0.2.7:8443") || n.RetiredDomain("alias.example.test") {
						t.Error("retired identity still active or unrelated address withdrawn")
					}
				}
				if _, e := os.Lstat(certificatePath(base)); !errors.Is(e, os.ErrNotExist) {
					t.Error("cached certificate remains at request time")
				}
				if strings.HasPrefix(mode, "conflict") {
					offline.Store(mode == "conflict-offline")
					w.WriteHeader(409)
					json.NewEncoder(w).Encode(object{"error": "station-name-in-use"})
					return
				}
				if mode == "offline" {
					offline.Store(true)
					w.WriteHeader(503)
					return
				}
				result := object{}
				switch r.URL.Path {
				case "/api/fleet/self-rename":
					if !exact(body, "name") || body["name"] != "bench" {
						t.Error("unexpected rename request")
					}
					moved.Store(true)
					result["name"] = "bench"
				case "/api/fleet/unenroll":
					if !exact(body, "node_id") {
						t.Error("unexpected unenroll request")
					}
					retired.Store(true)
					result["node_id"], result["retired"] = body["node_id"], true
				default:
					t.Error("unexpected request")
					w.WriteHeader(404)
					return
				}
				if strings.HasPrefix(mode, "lost-") {
					panic(http.ErrAbortHandler)
				}
				if mode != "old-center" && header == "1" {
					result["domain_released"] = true
				}
				json.NewEncoder(w).Encode(result)
			}))
			defer server.Close()
			var m, second manager
			first, m = registeredNode(t, server, base)
			m.refresh(ctx)
			other, second = registeredNode(t, server, base)
			second.refresh(ctx)
			if first.PublicOrigin() != "https://desk.example.test:8443" || other.PublicOrigin() != first.PublicOrigin() || issued.Load() != 1 {
				t.Fatal("initial assignment not cached")
			}
			input := object{"action": "rename", "name": "bench", "revision": 2}
			switch mode {
			case "busy":
				_, err := first.db.Exec("INSERT INTO commands(id,signature,allocation,kind) VALUES('operation','sig','allocation','renew')")
				checked(t, err)
				fallthrough
			case "lost-unenroll", "unenroll":
				input = object{"action": "unenroll", "revision": 2}
			case "same-name":
				input["name"] = " DESK "
			case "stale":
				input["revision"] = 1
			case "external":
				first.SetTLSMode("auto", "provided.pem")
			case "proxy":
				first.publicOrigin = "https://desk.example.test"
			case "cache-error":
				checked(t, os.Remove(m.path))
				checked(t, os.Mkdir(m.path, 0700))
			}
			response, err := first.Apply(ctx, asJSON(t, input))
			switch mode {
			case "busy", "stale", "same-name", "cache-error":
				if (err == nil) != (mode == "same-name") || mutations.Load() != 0 {
					t.Fatal("invalid or unchanged registration contacted center")
				}
				if mode != "cache-error" && (first.PublicOrigin() != "https://desk.example.test:8443" || first.RetiredDomain("desk.example.test")) {
					t.Fatal("local refusal affected certificate")
				}
				if mode == "same-name" && response["revision"] != int64(2) {
					t.Fatal("same name changed revision")
				}
				if mode == "same-name" && len(first.refresh) != 0 {
					t.Fatal("same name triggered a certificate request")
				}
				return
			case "conflict", "conflict-offline":
				wantStatus(t, err, 409)
				if first.RetiredDomain("desk.example.test") != (mode == "conflict-offline") {
					t.Fatal("incorrect authority decision on name conflict")
				}
			case "lost-rename", "lost-unenroll":
				wantStatus(t, err, 502)
			case "offline":
				wantStatus(t, err, 503)
			default:
				checked(t, err)
			}
			if (response["domain_released"] == true) != (mode == "rename" || mode == "unenroll") {
				t.Fatal("release not tied to confirmed response")
			}
			if snapshot, e := first.Snapshot(ctx); e != nil || snapshot["domain_released"] != nil {
				t.Fatal("release leaked into persisted snapshot")
			}
			m.refresh(ctx)
			if mutations.Load() != 1 {
				t.Fatal("unexpected operation replay")
			}
			if retired.Load() || offline.Load() {
				if active, _ := first.Active(); active != nil || !first.RetiredDomain("desk.example.test") {
					t.Fatal("restored offline or retired identity")
				}
				if _, e := os.Lstat(m.path); !errors.Is(e, os.ErrNotExist) {
					t.Fatal("stale certificate on disk")
				}
				return
			}
			if mode == "conflict" {
				if first.PublicOrigin() != "https://desk.example.test:8443" || first.RetiredDomain("desk.example.test") || issued.Load() != 1 {
					t.Fatal("failed to restore confirmed assignment")
				}
				return
			}
			state, e := first.Snapshot(ctx)
			checked(t, e)
			if state["name"] != "bench" || state["revision"] != int64(3) || !first.RetiredDomain("desk.example.test") || first.PublicOrigin() != "https://bench.example.test:8443" {
				t.Fatal("new name was not reconciled")
			}
			second.refresh(ctx)
			if other.PublicOrigin() != first.PublicOrigin() || issued.Load() != 2 || mutations.Load() != 1 {
				t.Fatal("replica did not recover from committed name")
			}
		})
	}
}

func TestManagedNameConcurrentRenewal(t *testing.T) {
	sign := sampleIssuer(t)
	started := make(chan struct{})
	finish := make(chan struct{})
	var issued, attempts atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := fixtureBody(t, r)
		if r.URL.Path == "/api/fleet/self-rename" {
			attempts.Add(1)
			reply := object{"name": "bench", "domain_released": true}
			json.NewEncoder(w).Encode(reply)
			return
		}
		answer := object{"names": []string{"desk.example.test", "192.0.2.7"}}
		if csr := str(body, "csr"); csr != "" {
			close(started)
			select {
			case <-finish:
			case <-r.Context().Done():
				return
			}
			sign(answer, csr, issued.Add(1), 48*time.Hour, "")
		}
		json.NewEncoder(w).Encode(answer)
	}))
	defer server.Close()
	base := t.TempDir()
	first, m := registeredNode(t, server, base)
	second, _ := registeredNode(t, server, base)
	complete := make(chan struct{})
	go func() { m.refresh(t.Context()); close(complete) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(finish)
		t.Fatal("no signing request")
	}
	// A second process must wait through publication, not just disk write.
	input := asJSON(t, object{"action": "rename", "name": "bench", "revision": 2})
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	_, err := second.Apply(ctx, input)
	cancel()
	close(finish)
	<-complete
	if !errors.Is(err, context.DeadlineExceeded) || attempts.Load() != 0 || issued.Load() != 1 || first.PublicOrigin() == "" {
		t.Fatal("mutation was not serialized with the outstanding certificate request")
	}
	_, err = second.Apply(t.Context(), input)
	checked(t, err)
	if attempts.Load() != 1 || !first.RetiredDomain("desk.example.test") || first.PublicOrigin() != "" {
		t.Fatal("other process retained withdrawn issuance")
	}
}

func TestManagedCertificateCRLMigration(t *testing.T) {
	for _, value := range []string{"", "not-a-url", "file:///revoked.crl", "https://ca.example.test", "https://ca.example.test:0/test.crl", fixtureCRL + "?token", fixtureCRL + "#"} {
		if validDistributionPoint(value) {
			t.Errorf("invalid distribution point accepted: %q", value)
		}
	}
	sign := sampleIssuer(t)
	var issued atomic.Int64
	var enabled, omitPoint atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := fixtureBody(t, r)
		answer := object{"names": []string{"desk.example.test", "192.0.2.7"}}
		if csr := str(m, "csr"); csr != "" {
			crl := ""
			if enabled.Load() && !omitPoint.Load() {
				crl = fixtureCRL
			}
			sign(answer, csr, issued.Add(1), 48*time.Hour, crl)
		} else if enabled.Load() {
			answer["crl_url"] = fixtureCRL
		}
		json.NewEncoder(w).Encode(answer)
	}))
	defer server.Close()
	n, m := registeredNode(t, server, t.TempDir())
	m.refresh(t.Context())
	m.refresh(t.Context())
	first, _ := n.Active()
	if first == nil || issued.Load() != 1 {
		t.Fatal("legacy center failed")
	}
	enabled.Store(true)
	omitPoint.Store(true)
	m.refresh(t.Context())
	active, status := n.Active()
	if active != first || status != "retrying" || issued.Load() != 2 {
		t.Fatal("accepted a nonconforming replacement")
	}
	omitPoint.Store(false)
	m.refresh(t.Context())
	m.refresh(t.Context())
	got, status := n.Active()
	if got == nil || status != "active" || !slices.Equal(got.Pair.Leaf.CRLDistributionPoints, []string{fixtureCRL}) || issued.Load() != 3 {
		t.Fatal("migration failed or CSR repeated")
	}
	checked(t, got.Pair.Leaf.VerifyHostname("desk.example.test"))
	checked(t, got.Pair.Leaf.VerifyHostname("192.0.2.7"))
}
