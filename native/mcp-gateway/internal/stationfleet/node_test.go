//go:build decklab_registry_slice

package stationfleet

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testNode(t *testing.T, base string, collector Collector) *Node {
	t.Helper()
	n := &Node{base: base, collector: collector, version: "fixture", refresh: make(chan struct{}, 1), wake: make(chan struct{}, 1)}
	t.Cleanup(func() { n.closeDB() })
	return n
}
func trusted(server *httptest.Server) deployment {
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	return deployment{url: server.URL, roots: pool, internal: true}
}
func fixtureBody(t *testing.T, r *http.Request) object {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	m, e := decode(raw)
	if err != nil || e != nil {
		t.Error("invalid fixture payload")
	}
	return m
}
func asJSON(t *testing.T, m object) object {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	data, err := decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func checked(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func wantStatus(t *testing.T, err error, code int) {
	t.Helper()
	if err == nil || failure(err).Status != code {
		t.Fatalf("want HTTP %d, got %v", code, err)
	}
}

func TestFleetEnrollmentRecoveryAndRetirement(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	id := newID()
	code := token(18)
	var requests atomic.Int32
	var retirement atomic.Bool
	var station atomic.Value
	center := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := fixtureBody(t, r)
		switch r.URL.Path {
		case "/api/fleet/enroll":
			if r.Header.Get("Authorization") != "Bearer "+code || m["name"] != "Demo" || str(m, "token") == "" {
				t.Error("incorrect enrollment")
			}
			if requests.Add(1) == 1 {
				station.Store(str(m, "token"))
				w.WriteHeader(502)
				return
			}
			if str(m, "token") != station.Load() {
				t.Error("failed enrollment lost its station secret")
			}
			json.NewEncoder(w).Encode(object{"node_id": id})
		case "/api/fleet/unenroll":
			if m["node_id"] != id || r.Header.Get("Authorization") != "Bearer "+station.Load().(string) {
				t.Error("incorrect retirement identity")
			}
			json.NewEncoder(w).Encode(object{"node_id": id, "retired": retirement.Load()})
		default:
			t.Error("unexpected request")
			w.WriteHeader(404)
		}
	}))
	defer center.Close()
	first := testNode(t, base, nil)
	state, err := first.Snapshot(ctx)
	checked(t, err)
	if state["enrolled"] != false || first.db != nil {
		t.Fatal("idle installation created a registration database")
	}
	body := object{"action": "enroll", "name": " Demo ", "registration_code": code, "center_url": center.URL + "/"}
	_, err = first.Apply(ctx, body)
	wantStatus(t, err, 502)
	info, err := os.Stat(filepath.Join(base, "fleet-node.sqlite3"))
	checked(t, err)
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("unsafe outbox permissions")
	}
	checked(t, first.closeDB())
	n := testNode(t, base, nil)
	state, err = n.Apply(ctx, body)
	checked(t, err)
	if state["revision"] != int64(1) || state["node_id"] != id || state["token"] != nil || state["invite_hash"] != nil {
		t.Fatal("invalid public enrollment state")
	}
	_, err = n.Apply(ctx, asJSON(t, object{"action": "rename", "name": "another", "revision": 1}))
	wantStatus(t, err, 409)
	m := asJSON(t, object{"action": "configure", "revision": 1, "paused": false, "share_all": false, "shared_serials": []string{"b", "a", "a"}})
	_, err = n.Apply(ctx, extend(m, object{"maintenance_serials": []any{"a"}}))
	wantStatus(t, err, 400)
	other := testNode(t, base, nil)
	var wg sync.WaitGroup
	var ok, conflict atomic.Int32
	for _, replica := range []*Node{n, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := replica.Apply(ctx, m)
			if err == nil {
				ok.Add(1)
			} else if failure(err).Status == 409 {
				conflict.Add(1)
			} else {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || conflict.Load() != 1 {
		t.Fatal("revision compare-and-set was not atomic across replicas")
	}
	current, err := n.config(ctx)
	checked(t, err)
	if !slices.Equal(current.Shared, []string{"a", "b"}) {
		t.Fatal("shared serial normalization")
	}
	leave := asJSON(t, object{"action": "unenroll", "revision": 2})
	_, err = n.db.Exec("INSERT INTO commands(id,signature,allocation,kind) VALUES('operation','sig','allocation','renew')")
	checked(t, err)
	_, err = n.Apply(ctx, leave)
	wantStatus(t, err, 409)
	_, err = n.db.Exec("UPDATE commands SET receipt='{}'")
	checked(t, err)
	_, err = n.Apply(ctx, leave)
	wantStatus(t, err, 502)
	retirement.Store(true)
	state, err = n.Apply(ctx, leave)
	checked(t, err)
	if state["enrolled"] != false || state["revision"] != int64(3) {
		t.Fatal("retirement not reflected")
	}
	var pending int
	checked(t, n.db.QueryRow("SELECT pending FROM commands WHERE id='operation'").Scan(&pending))
	if pending != 0 {
		t.Fatal("old receipt still queued")
	}
}

func TestFleetSelfEnrollmentBootstrapAndTrust(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	id := newID()
	var direct, automatic atomic.Int32
	var stored atomic.Value
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := fixtureBody(t, r)
		switch r.URL.Path {
		case "/api/fleet/self-enroll":
			if m["address"] != "127.0.0.1" || m["name"] != "demo-1" {
				t.Error("incorrect source address or station name")
			}
			if automatic.Add(1) == 1 {
				stored.Store(r.Header.Get("Authorization"))
				w.WriteHeader(502)
				return
			}
			if stored.Load() != r.Header.Get("Authorization") {
				t.Error("self-enrollment secret changed after lost response")
			}
		case "/api/fleet/self-rename":
			if stored.Load() != r.Header.Get("Authorization") {
				t.Error("rename did not use workstation token")
			}
			json.NewEncoder(w).Encode(object{"name": m["name"]})
			return
		case "/api/fleet/enroll":
			direct.Add(1)
		default:
			t.Error("unexpected center request")
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(object{"node_id": id})
	}))
	defer server.Close()
	t.Setenv("DECKLAB_FLEET_CENTER_URL", server.URL)
	caPath := filepath.Join(base, "ca.pem")
	t.Setenv("DECKLAB_FLEET_CENTER_CA", caPath)
	checked(t, os.WriteFile(filepath.Join(base, "release-edition.txt"), []byte("internal"), 0600))
	n := testNode(t, base, nil)
	n.defaults = deploymentCenter(base)
	if n.automatic() {
		t.Fatal("missing CA allowed automatic enrollment")
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	checked(t, os.WriteFile(caPath, append(cert, []byte("unexpected material")...), 0600))
	if deploymentCenter(base).problem == "" {
		t.Fatal("extraneous trust material accepted")
	}
	checked(t, os.WriteFile(caPath, cert, 0600))
	n.defaults = deploymentCenter(base)
	if !n.automatic() {
		t.Fatal("private trusted center unavailable")
	}
	body := object{"action": "self-enroll", "name": " Demo-1 "}
	_, err := n.Apply(ctx, body)
	wantStatus(t, err, 502)
	state, err := n.Apply(ctx, body)
	checked(t, err)
	if state["self_enrolled"] != true {
		t.Fatal("self-enrollment not persisted")
	}
	state, err = n.Apply(ctx, asJSON(t, object{"action": "rename", "revision": 1, "name": "renamed"}))
	checked(t, err)
	if state["name"] != "renamed" || state["revision"] != int64(2) {
		t.Fatal("rename failed")
	}
	replica := testNode(t, t.TempDir(), nil)
	replica.defaults = n.defaults
	path := filepath.Join(replica.base, "fleet-bootstrap.json")
	profile, _ := json.Marshal(object{"station_name": "Station", "registration_code": token(20)})
	checked(t, os.WriteFile(path, profile, 0600))
	if runtime.GOOS != "windows" {
		checked(t, os.Chmod(path, 0644))
		if replica.bootstrap(ctx) == nil || direct.Load() != 0 {
			t.Fatal("unsafe bootstrap file accepted")
		}
		checked(t, os.Chmod(path, 0600))
		replica.retryBootstrap = time.Time{}
	}
	checked(t, replica.bootstrap(ctx))
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) || direct.Load() != 1 {
		t.Fatal("bootstrap file not consumed after confirmation")
	}
}

func TestFleetTransportBoundary(t *testing.T) {
	for _, raw := range []string{"http://example.test", "http://192.0.2.6", "https://user@example.test", "https://example.test/path", "https://example.test/#fragment", "https://example.test?a", "https://example.test:0", "https://example.test\\test"} {
		if _, err := origin(raw); err == nil {
			t.Error("invalid center origin accepted")
		}
	}
	for raw, want := range map[string]string{"http://localhost:443": "http://localhost:443", "http://[::1]:80/": "http://[::1]", "HTTPS://Example.test:443/": "https://example.test"} {
		if got, err := origin(raw); err != nil || got != want {
			t.Errorf("origin %q: %q %v", raw, got, err)
		}
	}
	n := testNode(t, t.TempDir(), nil)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect followed") }))
	defer sink.Close()
	center := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fleet/redirect":
			http.Redirect(w, r, sink.URL, 307)
		case "/api/fleet/big":
			io.WriteString(w, strings.Repeat(" ", 1<<20)+"{}")
		default:
			io.WriteString(w, `{"ok":false,"ok":true}`)
		}
	}))
	defer center.Close()
	for _, route := range []string{"redirect", "big", "duplicate"} {
		_, err := n.center(t.Context(), center.URL, route, token(12), object{})
		wantStatus(t, err, 502)
	}
}

func TestFleetWorkerCancelsIdleWait(t *testing.T) {
	t.Setenv("DECKLAB_FLEET_CENTER_URL", "")
	t.Setenv("DECKLAB_FLEET_CENTER_CA", "")
	ctx := t.Context()
	base := t.TempDir()
	entered := make(chan struct{}, 4)
	posted := make(chan bool, 4)
	var polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fleet/enroll":
			json.NewEncoder(w).Encode(object{"node_id": newID()})
		case "/api/fleet/sync":
			m := fixtureBody(t, r)
			if r.Header.Get("X-DeckLab-Station-Version") != "fixture" {
				t.Error("station version missing")
			}
			posted <- m["paused"] == true
			io.WriteString(w, `{"commands":[]}`)
		case "/api/fleet/work":
			polls.Add(1)
			entered <- struct{}{}
			<-r.Context().Done()
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	n, err := Open(ctx, base, base, "fixture", "", func(_ context.Context, route, actor string, query, body object) (object, int, error) {
		if route != "devices" {
			t.Error("unexpected collector probe")
		}
		return object{"devices": []any{}}, 200, nil
	})
	checked(t, err)
	defer n.Close()
	_, err = n.Apply(ctx, object{"action": "enroll", "center_url": server.URL, "registration_code": token(20), "name": "Demo"})
	checked(t, err)
	if n.DisplayName() != "Demo" {
		t.Fatalf("unexpected registered name %q", n.DisplayName())
	}
	wait := func() {
		t.Helper()
		select {
		case <-entered:
		case <-time.After(4 * time.Second):
			t.Fatal("idle wait not reached")
		}
	}
	wait()
	_, err = n.Apply(ctx, asJSON(t, object{"action": "configure", "paused": true, "share_all": false, "shared_serials": []string{}, "revision": 1}))
	checked(t, err)
	wait()
	if polls.Load() != 2 {
		t.Fatal("unexpected polling behavior")
	}
	for {
		select {
		case paused := <-posted:
			if paused {
				return
			}
		default:
			t.Fatal("settings change did not wake idle request")
		}
	}
}

func TestFleetPackagedCenterAndSavedStation(t *testing.T) {
	for _, key := range []string{"DECKLAB_FLEET_CENTER_URL", "DECKLAB_FLEET_CENTER_CA"} {
		t.Setenv(key, "")
		checked(t, os.Unsetenv(key))
	}
	ctx, base := t.Context(), t.TempDir()
	write := func(root, name string, data []byte) {
		t.Helper()
		checked(t, os.WriteFile(filepath.Join(root, name), data, 0600))
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected center request") }))
	defer server.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	team := func(url string) string {
		root := t.TempDir()
		write(root, "release-edition.txt", []byte("internal\n"))
		write(root, "installation.json", []byte(`{"profile":"macos-complete","platform":"darwin-arm64","version":"1.0.0","titanx_worker":true,"offline_updates":true}`))
		if url != "" {
			raw, _ := json.Marshal(object{"url": url, "ca_pem": string(cert)})
			write(root, "fleet-center.json", raw)
		}
		return root
	}
	first, next, empty := team("https://one.example.test/"), team("https://two.example.test"), team("")
	snapshot := func(root string) *Node {
		t.Helper()
		n := testNode(t, base, nil)
		n.defaults = deploymentCenter(root)
		if n.defaults.problem != "" || !ValidPackagedCenter(root) {
			t.Fatal(n.defaults.problem)
		}
		return n
	}
	n := snapshot(first)
	state, err := n.Snapshot(ctx)
	checked(t, err)
	if state["center_url"] != "https://one.example.test" || state["enrolled"] != false || state["self_enrollment"] != true || n.defaults.roots == nil {
		t.Fatal(state)
	}
	const saved = "https://saved.example.test"
	checked(t, n.save(ctx, settings{Center: saved, Name: "station", Enrolled: true, ID: strings.Repeat("1", 32), Token: "fixture", Revision: 3}))
	checked(t, n.closeDB())
	for _, root := range []string{next, first, empty} {
		n := snapshot(root)
		state, err = n.Snapshot(ctx)
		checked(t, err)
		if state["center_url"] != saved || state["enrolled"] != true || state["revision"] != int64(3) {
			t.Fatal(state)
		}
		checked(t, n.closeDB())
	}
	t.Setenv("DECKLAB_FLEET_CENTER_URL", "https://override.example.test")
	write(next, "fleet-center.json", []byte(`{"url":"https://one.example.test","ca_pem":"invalid"}`))
	if deploymentCenter(next).url != "https://override.example.test" || ValidPackagedCenter(next) {
		t.Fatal("override masked broken package")
	}
	write(first, "release-edition.txt", []byte("community\n"))
	if ValidPackagedCenter(first) {
		t.Fatal("community center accepted")
	}
}
