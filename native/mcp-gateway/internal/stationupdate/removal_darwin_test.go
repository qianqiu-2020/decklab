//go:build arm64 && decklab_registry_slice

package stationupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationdb"
)

func TestMacCenterRemoval(t *testing.T) {
	for _, mode := range []string{"cancel", "retain", "silent", "leave", "pending", "unconfirmed", "changed", "invited", "override", "busy", "allocated", "later-allocated", "settings", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			h := newMacHarness(t)
			const token = "synthetic-center-station-token-for-test"
			id := strings.Repeat("a", 32)
			var calls atomic.Int32
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if disk, e := h.load(); e != nil || disk.Operation != "leave-center" {
					t.Error("missing durable departure marker", e)
				}
				var req object
				if calls.Add(1) != 1 || r.URL.Path != "/api/fleet/unenroll" || r.Method != "POST" ||
					r.Header.Get("Authorization") != "Bearer "+token || json.NewDecoder(r.Body).Decode(&req) != nil ||
					len(req) != 1 || req["node_id"] != id {
					t.Error("unexpected center request")
					w.WriteHeader(400)
					return
				}
				if mode == "unconfirmed" {
					w.WriteHeader(503)
					return
				}
				json.NewEncoder(w).Encode(object{"node_id": id, "retired": true, "domain_released": mode != "pending"})
			}))
			defer s.Close()
			packageOf := func(version string) string {
				return macTeamFixture(t, version, func(root string) {
					record := installationRecord(root)
					record["offline_updates"] = true
					ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
					macFile(t, root, "installation.json", stationconfig.Canonical(record), 0600)
					macFile(t, root, "release-edition.txt", []byte("internal\n"), 0600)
					macFile(t, root, "fleet-center.json", stationconfig.Canonical(object{"url": s.URL, "ca_pem": string(ca)}), 0600)
				})
			}
			pkg := packageOf("1.0.0")
			h.commandOK(true, pkg, "install")
			version := "1.0.0"
			if mode == "unconfirmed" {
				version = "1.0.1"
				h.commandOK(true, h.root, h.writeZip(packageOf(version))...)
			}
			before, err := h.load()
			if err != nil {
				t.Fatal(err)
			}
			initialStops := h.stops
			db, err := stationdb.OpenRegistry(t.Context(), filepath.Join(h.base, "registry.sqlite3"), stationdb.AuditPolicy{})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "busy" {
				if _, err = db.Exec("INSERT INTO tasks VALUES ('a','flash','actor','','queued','{}',NULL,'',1,2,0)"); err != nil {
					t.Fatal(err)
				}
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(h.base, "fleet-node.sqlite3")
			register := func(node string, allocated bool) error {
				db, err := stationdb.OpenFleet(t.Context(), path)
				if err != nil {
					return err
				}
				defer db.Close()
				if allocated {
					if _, err = db.Exec("INSERT INTO allocations VALUES ('b','board','key','ONE','','actor','','lease',1,'active','[]')"); err != nil {
						return err
					}
				}
				saved := object{"node_id": node, "self_enrolled": mode != "invited", "enrolled": true, "center_url": s.URL,
					"name": "desk", "revision": 1, "token": token}
				_, err = db.Exec("INSERT OR REPLACE INTO settings VALUES (1,?)", string(stationconfig.Canonical(saved)))
				return err
			}
			if err = register(id, mode == "allocated"); err != nil {
				t.Fatal(err)
			}
			if mode == "changed" || mode == "later-allocated" || mode == "settings" {
				h.launch = func(ctx context.Context, args ...string) error {
					if err := h.launchFake(ctx, args...); err != nil {
						return err
					}
					if args[0] == "bootout" {
						switch mode {
						case "later-allocated":
							return register(id, true)
						case "settings":
							return os.WriteFile(stationconfig.Path(h.base), stationconfig.Canonical(object{"version": 1, "environment": object{"PUBLIC_ORIGIN": "https://example.test"}, "documents": object{}}), 0600)
						default:
							return register(strings.Repeat("b", 32), false)
						}
					}
					return nil
				}
			}
			if mode == "override" {
				t.Setenv("DECKLAB_FLEET_CENTER_URL", s.URL)
			}
			args := []string{"uninstall", "--confirm"}
			answer := "leave\n"
			switch mode {
			case "cancel":
				answer = "\n"
			case "retain":
				answer = "y\n"
			case "silent":
				args = []string{"uninstall", "--yes"}
			case "invalid":
				args = []string{"uninstall", "--yes --leave-center"}
			case "pending", "override":
				args = []string{"uninstall", "--yes", "--leave-center"}
			}
			var out bytes.Buffer
			_, _, err = h.command(t.Context(), pkg, args, strings.NewReader(answer), &out)
			confirmed := mode == "leave" || mode == "pending"
			eligible := mode != "busy" && mode != "allocated" && mode != "invited" && mode != "override"
			blocked := !eligible || mode == "invalid" || mode == "unconfirmed" || mode == "changed" || mode == "later-allocated" || mode == "settings"
			wantCalls := int32(0)
			if confirmed || mode == "unconfirmed" {
				wantCalls = 1
			}
			if calls.Load() != wantCalls || (err != nil) != blocked || strings.Contains(out.String(), token) ||
				(strings.Contains(out.String(), "已卸载。") != (mode != "cancel" && !blocked)) {
				t.Fatalf("result %v requests %d", err, calls.Load())
			}
			if args[1] == "--confirm" && strings.Contains(out.String(), "输入 leave") != eligible {
				t.Fatal("departure choice availability")
			}
			if mode == "pending" && !strings.Contains(out.String(), "域名尚未确认") {
				t.Fatal("unverified domain release")
			}
			if blocked || mode == "cancel" {
				h.expect(version, true)
				if after, e := h.load(); e != nil || after != before {
					t.Fatal("installation journal changed", e)
				}
				if before.Previous.Hash != "" {
					if _, err := h.inspect(before.Previous); err != nil {
						t.Fatal("lost previous build", err)
					}
				}
			} else {
				h.expect("", false)
			}
			if (mode == "cancel" || mode == "invalid" || !eligible) && h.stops != initialStops {
				t.Fatal("unexpected service stop")
			}
			fleet, err := stationdb.ExistingRegistry(path, true)
			if err != nil {
				t.Fatal(err)
			}
			defer fleet.Close()
			var data string
			var saved object
			if err = fleet.QueryRow("SELECT data FROM settings WHERE id=1").Scan(&data); err != nil || json.Unmarshal([]byte(data), &saved) != nil ||
				saved["enrolled"] != !confirmed || strings.Contains(data, token) == confirmed {
				t.Fatal("unexpected saved enrollment", err)
			}
			if mode == "changed" && saved["node_id"] != strings.Repeat("b", 32) {
				t.Fatal("replaced newer enrollment")
			}
			if _, err = os.Stat(filepath.Join(h.base, "registry.sqlite3")); err != nil {
				t.Fatal("lost registry", err)
			}
		})
	}
}
