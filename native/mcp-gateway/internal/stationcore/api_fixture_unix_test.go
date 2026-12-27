//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
	"golang.org/x/sys/unix"
)

type apiFixture struct {
	s      *Station
	v      testPort
	a      *attachment
	server *httptest.Server
	client *http.Client
}

// These fixtures need an attachment ID or a flash target from a running
// collector. Wait for its journal writer at transaction start, just as the
// registry does. Never create a new registry if the path is wrong.
func openFixtureRegistry(s *Station) (*sql.DB, error) {
	opts := url.Values{"mode": {"rw"}, "_pragma": {"busy_timeout(10000)"}, "_txlock": {"immediate"}}
	path := filepath.Join(s.config.Base, "registry.sqlite3")
	dsn := url.URL{Scheme: "file", Path: path, OmitHost: true, RawQuery: opts.Encode()}
	return sql.Open("sqlite", dsn.String())
}

func apiStation(t *testing.T, perBoard bool) *apiFixture {
	t.Helper()
	return apiStationWithHistory(t, perBoard, 0)
}
func apiStationWithHistory(t *testing.T, perBoard bool, scrollback int) *apiFixture {
	t.Helper()
	opts, v := prepareAPIStation(t, perBoard, scrollback)
	return openAPIStation(t, opts, v)
}
func stationTestBase(t *testing.T) string {
	t.Helper()
	// Flash workspaces require a physical root. On macOS the system temp
	// directory may start with /tmp or /var, both links into /private.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return base
}
func prepareAPIStation(t *testing.T, perBoard bool, scrollback int) (Options, testPort) {
	t.Helper()
	opts := Options{Scrollback: scrollback, Base: stationTestBase(t), Directory: t.TempDir(), TerminalWorker: os.Getenv("DECKLAB_TEST_TERMINAL_WORKER")}
	opts.AuditPolicy.FreshDefault = perBoard
	v := virtualPort(t, opts.Directory, "demo")
	prepareStation(t, opts, v)
	return opts, v
}
func openAPIStation(t *testing.T, opts Options, v testPort) *apiFixture {
	t.Helper()
	s := newTestStation(t, opts)
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	a := s.ports["demo"]
	if a == nil || a.board == nil {
		t.Fatal("missing attachment")
	}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	return &apiFixture{s, v, a, server, &http.Client{Timeout: 5 * time.Second}}
}
func (f *apiFixture) call(t *testing.T, endpoint string, data object, want int) object {
	t.Helper()
	var body io.Reader
	method := "GET"
	if data != nil {
		raw, _ := json.Marshal(data)
		body = bytes.NewReader(raw)
		method = "POST"
	}
	req, e := http.NewRequest(method, f.server.URL+"/api/"+endpoint, body)
	if e != nil {
		t.Fatal(e)
	}
	req.Header.Set("X-DeckLab-Owner", "1")
	resp, e := f.client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	var result object
	if e = json.NewDecoder(resp.Body).Decode(&result); e != nil || resp.StatusCode != want {
		t.Fatalf("%s HTTP %d, want %d: %s (%v)", endpoint, resp.StatusCode, want, text(result, "error"), e)
	}
	return result
}
func (f *apiFixture) expect(t *testing.T, data string) {
	t.Helper()
	var b [4096]byte
	n, e := unix.Read(f.v.fd, b[:])
	if data == "" && e == unix.EAGAIN {
		return
	}
	if e != nil || string(b[:n]) != data {
		t.Errorf("physical write mismatch: %d, %v", n, e)
	}
}

func (f *apiFixture) readWire(t *testing.T, id, end string) string {
	t.Helper()
	return f.readWireTimeout(t, id, end, 2*time.Second)
}
func (f *apiFixture) readWireTimeout(t *testing.T, id, end string, timeout time.Duration) string {
	t.Helper()
	var b [4096]byte
	wire := ""
	for until := time.Now().Add(timeout); time.Now().Before(until); {
		n, e := unix.Read(f.v.fd, b[:])
		if e == unix.EAGAIN {
			time.Sleep(time.Millisecond * 5)
			continue
		}
		if e != nil {
			t.Fatal(e)
		}
		wire += string(b[:n])
		if strings.HasSuffix(wire, end) {
			return wire
		}
	}
	if id == "" {
		t.Fatalf("no complete private serial frame after %s (%d bytes)", timeout, len(wire))
	}
	receipt := f.call(t, "task?id="+id, nil, 200)["task"].(object)
	t.Fatalf("no frame after %d bytes; task %v %v", len(wire), receipt["state"], receipt["error"])
	return ""
}
func (f *apiFixture) waitJob(t *testing.T, id string) object {
	t.Helper()
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
		row := f.call(t, "task?id="+id, nil, 200)["task"].(object)
		switch row["state"] {
		case "completed", "failed", "cancelled", "interrupted":
			return row
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job did not stop")
	return nil
}

// These routes register the local worker before acknowledging admission.
// Wait for that exact worker to leave the pool, then verify its durable receipt
// over HTTP. Repeated receipt reads would compete with the registry writer.
func (f *apiFixture) waitLocalJob(t *testing.T, id string) object {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		f.s.jobs.mu.Lock()
		active := f.s.jobs.active[id]
		f.s.jobs.mu.Unlock()
		if active == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("local %s worker %s still active: %v", active.kind, id, ctx.Err())
		case <-ticker.C:
		}
	}
	row := f.call(t, "task?id="+id, nil, 200)["task"].(object)
	switch row["state"] {
	case "completed", "failed", "cancelled", "interrupted":
		return row
	default:
		t.Fatalf("local worker %s exited without a terminal receipt: state=%v progress=%v", id, row["state"], child(row, "progress")["phase"])
		return nil
	}
}

func (f *apiFixture) serialArgs(t *testing.T) object {
	args := object{"scope": "board", "serial": "BOARD-1", "connection_id": f.a.id, "client_id": "first"}
	proof := f.call(t, "input-claim", args, 200)["execution_lease"]
	delete(args, "scope")
	args["kind"], args["request_id"], args["command"], args["timeout"], args["execution_lease"] = "serial-command", randomID(), "printf '中文' > /dev/null", 1, proof
	return args
}

type fakePTY struct {
	out    chan string
	input  chan string
	resize chan [2]int
	closed chan struct{}
	once   sync.Once
	count  atomic.Int32
}

func (p *fakePTY) Receive() ([]byte, error) {
	select {
	case <-p.closed:
		return nil, io.EOF
	case line := <-p.out:
		return []byte(line), nil
	}
}
func (p *fakePTY) Send(data []byte) error {
	select {
	case <-p.closed:
		return io.ErrClosedPipe
	case p.input <- string(data):
		return nil
	}
}
func (p *fakePTY) Resize(rows, cols int) error {
	p.resize <- [2]int{rows, cols}
	return nil
}
func (p *fakePTY) Close() error { p.once.Do(func() { close(p.closed) }); return nil }
func (f *apiFixture) interactive() *fakePTY {
	p := &fakePTY{out: make(chan string, 4), input: make(chan string, 8), resize: make(chan [2]int, 2), closed: make(chan struct{})}
	f.s.config.ADB = (&simulatedCommand{}).client()
	f.s.config.ADBTerminal = func(_ context.Context, d stationadb.Device, rows, cols int) (stationadb.Terminal, error) {
		if d.Serial != "BOARD-1" || d.BootID != sampleBoot || d.Transport != "8" || cols != 120 || rows != 32 {
			return nil, stationadb.ErrChanged
		}
		p.count.Add(1)
		return p, nil
	}
	f.s.config.SSHTerminal = func(_ context.Context, o stationadb.SSHOptions, rows, cols int, check func() error) (stationadb.Terminal, error) {
		if o.Address != "192.0.2.12" && o.Address != "192.0.2.1" || cols != 120 || rows != 32 {
			return nil, stationadb.ErrSSHConnect
		}
		if e := check(); e != nil {
			return nil, e
		}
		p.count.Add(1)
		return p, nil
	}
	return p
}
func (f *apiFixture) openArgs(kind string) object {
	return object{"serial": f.a.serial(), "connection_id": f.a.id, "kind": kind + "-connect", "request_id": randomID(), "client_id": "first"}
}
func (f *apiFixture) openShell(t *testing.T, args object) string {
	t.Helper()
	id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	task := f.waitLocalJob(t, id)
	result, _ := task["result"].(object)
	if task["state"] != "completed" || text(result, "sid") == "" {
		t.Fatal("open", task["state"], task["error"], task["progress"], result["code"])
	}
	if f.call(t, "task-start", args, 202)["task"].(object)["id"] != id {
		t.Fatal("session opened twice")
	}
	return text(result, "sid")
}

func (f *apiFixture) adapter(actor string) (*stationapi.Session, stationapi.Attachment) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-DeckLab-Actor", actor)
		if actor == "web" {
			r.Header.Set("X-DeckLab-Owner", "1")
		}
		f.s.ServeHTTP(w, r)
	})
	return stationapi.InProcess(h).Session("Bearer fixture", actor, "fixture-tab"), stationapi.Attachment{Key: f.a.key(), Serial: f.a.serial(), Connection: f.a.id}
}
