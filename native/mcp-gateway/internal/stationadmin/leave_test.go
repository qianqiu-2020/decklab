//go:build decklab_registry_slice

package stationadmin

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationowner"
)

type leaveFixture struct {
	launch, base, root string
	url, secret, id    string
	calls              atomic.Int32
	response           atomic.Int32
	withdrawn          atomic.Bool
}

func newLeaveFixture(t *testing.T) *leaveFixture {
	t.Helper()
	f := &leaveFixture{launch: t.TempDir(), base: fixture(t, false), root: t.TempDir()}
	f.id = strings.Repeat("a", 32)
	random := make([]byte, 40)
	if _, e := rand.Read(random); e != nil {
		t.Fatal(e)
	}
	f.secret = hex.EncodeToString(random)
	f.response.Store(200)
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		f.withdrawn.Store(r.Header.Get("X-DeckLab-Release-Domain") == "1")
		if _, err := os.Lstat(filepath.Join(f.base, "web-tls", "center-server.pem")); !os.IsNotExist(err) {
			t.Error("released a domain before withdrawing the local certificate")
		}
		var req object
		if r.Method != "POST" || r.URL.Path != "/api/fleet/unenroll" ||
			r.Header.Get("Authorization") != "Bearer "+f.secret ||
			json.NewDecoder(r.Body).Decode(&req) != nil || len(req) != 1 || req["node_id"] != f.id {
			t.Error("unexpected maintenance request")
			w.WriteHeader(400)
			return
		}
		switch f.response.Load() {
		case 200:
			json.NewEncoder(w).Encode(object{"retired": true, "node_id": f.id, "domain_released": f.withdrawn.Load()})
		case 201:
			json.NewEncoder(w).Encode(object{"retired": true, "node_id": "different"})
		case 202:
			json.NewEncoder(w).Encode(object{"retired": false, "node_id": f.id})
		case 203:
			json.NewEncoder(w).Encode(object{"retired": true, "node_id": f.id})
		case 204:
			json.NewEncoder(w).Encode(object{"retired": true, "node_id": f.id, "domain_released": "true"})
		default:
			w.WriteHeader(int(f.response.Load()))
		}
	}))
	t.Cleanup(s.Close)
	f.url = s.URL
	t.Setenv("DECKLAB_BASE", f.launch)
	t.Setenv("DECKLAB_STATIC", f.root)
	for _, key := range []string{"PUBLIC_ORIGIN", "HTTPS_CERT_MODE", "HTTPS_CERT"} {
		t.Setenv("DECKLAB_"+key, "")
	}
	for _, k := range []string{"DECKLAB_FLEET_CENTER_URL", "DECKLAB_FLEET_CENTER_CA"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	write(t, stationconfig.Path(f.launch), string(stationconfig.Canonical(object{
		"version": 1, "environment": object{"BASE": f.base}, "documents": object{},
	})))
	write(t, filepath.Join(f.root, "release-edition.txt"), "internal")
	if runtime.GOOS == "darwin" {
		write(t, filepath.Join(f.root, "installation.json"), string(stationconfig.Canonical(object{
			"version": "1.0.0", "profile": "macos-complete", "platform": "darwin-arm64",
			"titanx_worker": true, "offline_updates": true,
		})))
	}
	write(t, filepath.Join(f.root, "fleet-center.json"), string(stationconfig.Canonical(object{
		"url": f.url, "ca_pem": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})),
	})))
	f.registration(t, f.url, f.secret, true)
	return f
}

func (f *leaveFixture) registration(t *testing.T, center, secret string, automatic bool) {
	t.Helper()
	db, err := stationdb.OpenFleet(t.Context(), filepath.Join(f.base, "fleet-node.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := object{"enrolled": true, "revision": 7, "self_enrolled": automatic, "name": "example",
		"node_id": f.id, "token": secret}
	if center != "" {
		m["center_url"] = center
	}
	if _, err = db.Exec("INSERT OR REPLACE INTO settings VALUES (1, ?)", string(stationconfig.Canonical(m))); err != nil {
		t.Fatal(err)
	}
}

func TestLeaveCenterUninstall(t *testing.T) {
	f := newLeaveFixture(t)
	cert := filepath.Join(f.base, "web-tls", "center-server.pem")
	header := stationconfig.Canonical(object{"identity": []string{f.url, f.id}, "names": []string{"example.example.test"}})
	write(t, cert, string(header)+"\nfixture")
	path := filepath.Join(f.base, "fleet-node.sqlite3")
	before := read(t, path)
	report := run(t, f.launch, "leave-center")
	if report["applied"] != false || report["name"] != "example" || report["enrolled"] != true ||
		strings.Contains(string(stationconfig.Canonical(report)), f.secret) || read(t, path) != before || read(t, cert) != string(header)+"\nfixture" || f.calls.Load() != 0 {
		t.Fatal("preview touched the registration or disclosed credentials")
	}
	for _, lock := range []string{"fleet-node.settings.lock", "fleet-node.dispatch.lock", ".collector-owner.lock"} {
		if _, err := os.Lstat(filepath.Join(f.base, lock)); !os.IsNotExist(err) {
			t.Fatal("preview acquired", lock)
		}
	}
	result := run(t, f.launch, "leave-center", "--apply", "--uninstall")
	if result["applied"] != true || result["retired"] != true || result["domain_released"] != true || result["enrolled"] != false ||
		strings.Contains(string(stationconfig.Canonical(result)), f.secret) || f.calls.Load() != 1 || !f.withdrawn.Load() {
		t.Fatal("missing original retirement receipt")
	}
	if r := run(t, f.launch, "leave-center", "--apply"); r["applied"] != false || r["enrolled"] != false || f.calls.Load() != 1 {
		t.Fatal("repeated retirement during purge")
	}
}

func TestLeaveCenterRefusesStaleBusyOrUntrusted(t *testing.T) {
	f := newLeaveFixture(t)
	reject := func() {
		t.Helper()
		if err := fail(t, f.launch, "leave-center", "--apply"); strings.Contains(err.Error(), f.secret) || f.calls.Load() != 0 {
			t.Fatal("unsafe retirement")
		}
	}
	f.registration(t, "", f.secret, true)
	reject()
	f.registration(t, f.url+"/", f.secret, true)
	reject()
	f.registration(t, f.url, "", true)
	reject()
	f.registration(t, f.url, "invalid", true)
	reject()
	f.registration(t, f.url, f.secret, false)
	if m := run(t, f.launch, "leave-center", "--apply"); m["applied"] != false || m["enrolled"] != true || f.calls.Load() != 0 {
		t.Fatal("removed invitation registration")
	}
	f.registration(t, f.url, f.secret, true)
	collector, err := stationowner.Acquire(f.base)
	if err != nil {
		t.Fatal(err)
	}
	reject()
	collector.Close()
	saved, err := stationconfig.Saved(stationconfig.Path(f.launch))
	if err != nil {
		t.Fatal(err)
	}
	web, err := lockPasswordReset(f.launch, &stationconfig.Snapshot{Saved: saved})
	if err != nil {
		t.Fatal(err)
	}
	reject()
	web.Close()
	reg, err := stationdb.ExistingRegistry(filepath.Join(f.base, "registry.sqlite3"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	for _, stmt := range []string{
		"INSERT INTO tasks VALUES ('a','command-session','actor','','running','{}',NULL,'',1,2,0)",
		"INSERT INTO tasks VALUES ('a','flash','actor','','queued','{}',NULL,'',1,2,0)",
		"INSERT INTO tasks VALUES ('a','flash','actor','','interrupted','{}',NULL,'',1,2,0);" +
			"INSERT INTO flash_resource_holds VALUES ('board:ONE','a','recovery',1)",
		"INSERT INTO board_input_owners VALUES ('ONE','r','actor','',2,'h','active',1,1)",
	} {
		if _, err := reg.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		reject()
		if _, err := reg.Exec("DELETE FROM flash_resource_holds; DELETE FROM tasks; DELETE FROM board_input_owners"); err != nil {
			t.Fatal(err)
		}
	}
	db, err := stationdb.OpenFleet(t.Context(), filepath.Join(f.base, "fleet-node.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		"INSERT INTO allocations VALUES ('b','board','key','ONE','','actor','','lease',1,'active','[]')",
		"DELETE FROM allocations; INSERT INTO commands(id,signature,allocation,kind) VALUES ('a','x','b','open')",
		"DELETE FROM commands; UPDATE settings SET data=json_set(data,'$.enrolled',json('false'))",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		reject()
	}
}

func TestLeaveCenterDoesNotAttestExternalTLS(t *testing.T) {
	for _, env := range []object{
		{"PUBLIC_ORIGIN": "https://example.example.test"},
		{"HTTPS_CERT_MODE": "provided", "HTTPS_CERT": "externally-managed.pem"},
		{"HTTPS_CERT_MODE": "auto", "HTTPS_CERT": "custom.pem"},
	} {
		f := newLeaveFixture(t)
		env["BASE"] = f.base
		write(t, stationconfig.Path(f.launch), string(stationconfig.Canonical(object{
			"version": 1, "environment": env, "documents": object{},
		})))
		if m := run(t, f.launch, "leave-center", "--apply"); m["retired"] != true || m["domain_released"] != false || f.calls.Load() != 1 || f.withdrawn.Load() {
			t.Fatal("station claimed control of externally configured TLS")
		}
	}
}

func TestLeaveCenterOldOrMalformedDomainReceipt(t *testing.T) {
	for _, response := range []int32{203, 204} {
		f := newLeaveFixture(t)
		f.response.Store(response)
		fail(t, f.launch, "leave-center", "--uninstall")
		var result bytes.Buffer
		var status interface{ RegistryExitCode() int }
		var report object
		err := Run(t.Context(), []string{"leave-center", "--apply", "--uninstall"}, &result)
		if !errors.As(err, &status) || status.RegistryExitCode() != 3 || f.calls.Load() != 1 ||
			json.Unmarshal(result.Bytes(), &report) != nil || report["retired"] != true || report["domain_released"] != false {
			t.Fatal("domain and registration outcomes were not distinguished")
		}
		if m := run(t, f.launch, "leave-center", "--apply", "--uninstall"); m["applied"] != false || f.calls.Load() != 1 {
			t.Fatal("replayed an acknowledged retirement")
		}
	}
}

func TestLeaveCenterUnconfirmedKeepsOriginal(t *testing.T) {
	f := newLeaveFixture(t)
	before := read(t, filepath.Join(f.base, "fleet-node.sqlite3"))
	for i, response := range []int32{409, 503, 201, 202} {
		f.response.Store(response)
		err := fail(t, f.launch, "leave-center", "--apply")
		if strings.Contains(err.Error(), f.secret) || f.calls.Load() != int32(i+1) ||
			read(t, filepath.Join(f.base, "fleet-node.sqlite3")) != before {
			t.Fatal("unconfirmed request must keep original enrollment and never retry automatically")
		}
	}
	f.response.Store(200)
	if result := run(t, f.launch, "leave-center", "--apply"); result["retired"] != true || f.calls.Load() != 5 {
		t.Fatal("unable to reconcile the original registration")
	}
}

func TestLeaveCenterRequiresMacTeamPackage(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS installation metadata")
	}
	f := newLeaveFixture(t)
	path := filepath.Join(f.base, "fleet-node.sqlite3")
	before := read(t, path)
	metadata := filepath.Join(f.root, "installation.json")
	valid := []byte(read(t, metadata))
	changes := object{"": nil, "profile": "macos-usb-preview", "titanx_worker": false, "offline_updates": false}
	for field, value := range changes {
		if field == "" {
			if err := os.Remove(metadata); err != nil {
				t.Fatal(err)
			}
		} else {
			var record object
			if err := json.Unmarshal(valid, &record); err != nil {
				t.Fatal(err)
			}
			record[field] = value
			write(t, metadata, string(stationconfig.Canonical(record)))
		}
		fail(t, f.launch, "leave-center")
		fail(t, f.launch, "leave-center", "--apply", "--uninstall")
		if f.calls.Load() != 0 || read(t, path) != before {
			t.Fatal("untrusted installation changed the original registration")
		}
	}
}

func TestLeaveCenterFreshUninstall(t *testing.T) {
	dir := t.TempDir()
	if result := run(t, dir, "leave-center", "--apply"); result["applied"] != false || result["retired"] != false {
		t.Fatal("claimed a retirement without an enrolled workstation")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("created a registry on an unused workstation")
	}
}
