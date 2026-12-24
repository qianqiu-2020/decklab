//go:build decklab_registry_slice

package stationfleet

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Exercise the same self-enroll request the guide sends on a retained data
// directory and on a clean one. The only issuer and credentials are fixtures.
func TestReinstallAfterAutomaticDeparture(t *testing.T) {
	for _, mode := range []string{"retained", "clean"} {
		t.Run(mode, func(t *testing.T) {
			ctx, base, root := t.Context(), t.TempDir(), t.TempDir()
			sign := sampleIssuer(t)
			var mu sync.Mutex
			var holder, id, previous string
			var issues int64
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				body, auth := fixtureBody(t, r), r.Header.Get("Authorization")
				out := object{}
				switch r.URL.Path {
				case "/api/fleet/self-enroll":
					if holder != "" || auth == "" || auth == previous || body["name"] != "desk" {
						t.Error("reused a credential or occupied name")
						w.WriteHeader(409)
						return
					}
					holder, id = auth, newID()
					out["node_id"] = id
				case "/api/fleet/station-certificate":
					if holder == "" || auth != holder {
						t.Error("wrong issuer identity")
						w.WriteHeader(401)
						return
					}
					out["names"] = []string{"desk.example.test", "192.0.2.8"}
					out["self_enrolled_name"] = "desk"
					out["crl_url"] = "https://ca.example.test/list.crl"
					if csr := str(body, "csr"); csr != "" {
						issues++
						sign(out, csr, issues, 48*time.Hour, str(out, "crl_url"))
					}
				case "/api/fleet/unenroll":
					if holder == "" || auth != holder || id != body["node_id"] || r.Header.Get("X-DeckLab-Release-Domain") != "1" {
						t.Error("retirement not bound to original station")
						w.WriteHeader(403)
						return
					}
					previous, holder = holder, ""
					out = object{"node_id": id, "retired": true, "domain_released": true}
				default:
					t.Error("unexpected fixture operation")
					w.WriteHeader(404)
					return
				}
				json.NewEncoder(w).Encode(out)
			}))
			defer server.Close()
			t.Setenv("DECKLAB_FLEET_CENTER_URL", server.URL)
			ca := filepath.Join(root, "ca.pem")
			checked(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600))
			t.Setenv("DECKLAB_FLEET_CENTER_CA", ca)
			checked(t, os.WriteFile(filepath.Join(root, "release-edition.txt"), []byte("internal"), 0600))
			install := func(dir string) *Certificate {
				t.Helper()
				n := testNode(t, dir, nil)
				n.defaults = deploymentCenter(root)
				cfg, err := n.config(ctx)
				checked(t, err)
				if !n.automatic() || cfg.Enrolled || cfg.ID != "" || cfg.Token != "" || cfg.Name != "" {
					t.Fatal("old identity restored before setup")
				}
				state, err := n.Apply(ctx, object{"action": "self-enroll", "name": "desk"})
				checked(t, err)
				m := manager{node: n, path: certificatePath(dir), port: 8443, automatic: true}
				m.refresh(ctx)
				c, status := n.Active()
				if c == nil || status != "active" || state["node_id"] != c.Identity[1] || n.PublicOrigin() != "https://desk.example.test:8443" {
					t.Fatal("name not available on freshly issued certificate")
				}
				checked(t, n.closeDB())
				return c
			}
			old := install(base)
			result, err := LeaveCenter(ctx, base, root, nil, true)
			checked(t, err)
			if result["retired"] != true || result["domain_released"] != true {
				t.Fatal("missing domain receipt")
			}
			if _, err := os.Lstat(certificatePath(base)); !os.IsNotExist(err) {
				t.Fatal("managed leaf and private key survived departure")
			}
			if mode == "clean" {
				base = t.TempDir()
			}
			next := install(base)
			if old.Identity == next.Identity || bytes.Equal(old.Pair.Leaf.RawSubjectPublicKeyInfo, next.Pair.Leaf.RawSubjectPublicKeyInfo) {
				t.Fatal("reinstall revived prior station or TLS identity")
			}
		})
	}
}
