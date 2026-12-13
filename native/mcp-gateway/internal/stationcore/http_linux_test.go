//go:build decklab_registry_slice

package stationcore

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type apiFixture struct {
	s      *Station
	v      testPort
	a      *attachment
	server *httptest.Server
	client *http.Client
}

func apiStation(t *testing.T, perBoard bool) *apiFixture {
	t.Helper()
	return apiStationWithHistory(t, perBoard, 0)
}
func apiStationWithHistory(t *testing.T, perBoard bool, scrollback int) *apiFixture {
	t.Helper()
	opts := Options{Scrollback: scrollback, Base: t.TempDir(), Directory: t.TempDir(), TerminalWorker: os.Getenv("DECKLAB_TEST_TERMINAL_WORKER")}
	opts.AuditPolicy.FreshDefault = perBoard
	v := virtualPort(t, opts.Directory, "demo")
	prepareStation(t, opts, v)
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
func TestCoreSerialInputAndAudit(t *testing.T) {
	for _, shard := range []bool{false, true} {
		t.Run(fmt.Sprint("perBoard=", shard), func(t *testing.T) {
			f := apiStation(t, shard)
			if f.s.db.WriteAudit != shard {
				t.Fatal("wrong audit mode")
			}
			args := object{"serial": "BOARD-1", "client_id": "first", "connection_id": f.a.id, "scope": "serial"}
			owner := f.call(t, "input-claim", args, 200)["input_owner"].(object)
			args["client_id"] = "second"
			args["data"] = "ls\r"
			f.call(t, "session-send", args, 423)
			f.expect(t, "")
			args["client_id"] = "first"
			for _, data := range []string{"ec", "ho hi\r", " ignore-this\r", "SAMPLE_KEY=1\r", "api_key=example\r"} {
				args["data"] = data
				f.call(t, "send", args, 200)
				f.expect(t, data)
			}
			f.v.feed(t, "Password: ")
			awaitBytes(t, f.a, "Password: ")
			args["data"] = "synthetic-value\r"
			f.call(t, "send", args, 200)
			f.expect(t, args["data"].(string))
			commands := f.call(t, "commands?serial=BOARD-1", nil, 200)["commands"].([]any)
			if len(commands) != 2 || commands[1].(object)["command"] != "echo hi" {
				t.Fatal("input audit incorrect", len(commands))
			}
			args["id"] = owner["id"]
			f.call(t, "input-release", args, 200)
			args["connection_id"] = randomID()
			f.call(t, "send", args, 404)
			f.expect(t, "")
		})
	}
}

func TestCoreExecutionLease(t *testing.T) {
	f := apiStation(t, false)
	data := object{"scope": "board", "serial": "BOARD-1", "connection_id": f.a.id, "client_id": "first"}
	proof := f.call(t, "input-claim", data, 200)["execution_lease"].(object)
	devices := f.call(t, "devices", nil, 200)["devices"].([]any)
	if len(devices) != 1 || devices[0].(object)["input_owner"].(object)["client_id"] != "first" {
		t.Fatal("missing lease")
	}
	data["client_id"] = "second"
	data["data"] = "df\r"
	f.call(t, "send", data, 423)
	f.expect(t, "")
	data["client_id"] = "first"
	data["execution_lease"] = proof
	f.call(t, "input-renew", data, 200)
	f.call(t, "send", data, 200)
	f.expect(t, "df\r")
	f.call(t, "input-release", data, 200)
	f.call(t, "send", data, 423)
	f.expect(t, "")
}

func TestCoreTerminalReadAndEvents(t *testing.T) {
	f := apiStation(t, false)
	f.v.feed(t, "one\r\ntwo")
	awaitBytes(t, f.a, "one\r\ntwo")
	arg := "?serial=BOARD-1&connection_id=" + f.a.id
	page := f.call(t, "session"+arg+"&window=page&max_bytes=3", nil, 200)
	if page["data"] != "one" || page["off"] != float64(3) || page["more"] != true {
		t.Fatal("incorrect page")
	}
	tail := f.call(t, "session"+arg+"&window=tail&max_bytes=3", nil, 200)
	if tail["data"] != "two" || tail["start_off"] != float64(5) {
		t.Fatal("incorrect tail")
	}
	for _, q := range []string{"&window=tail", "&window=other&max_bytes=2", "&off=-1", "&window=page&max_bytes=2&screen=1", "&wait_seconds=0"} {
		f.call(t, "session"+arg+q, nil, 400)
	}
	f.call(t, "session?serial=BOARD-1&window=tail&wait_seconds=1&max_bytes=3", nil, 400)
	req, _ := http.NewRequest("GET", f.server.URL+"/api/session-events"+arg+"&off=0", nil)
	req.Header.Set("Last-Event-ID", "5")
	resp, e := f.client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	input := bufio.NewScanner(resp.Body)
	read := func() object {
		t.Helper()
		for input.Scan() {
			if line := input.Text(); strings.HasPrefix(line, "data: ") {
				var m object
				if json.Unmarshal([]byte(line[6:]), &m) != nil {
					t.Fatal("invalid SSE")
				}
				return m
			}
		}
		t.Fatalf("missing event %v", input.Err())
		return nil
	}
	if first := read(); first["data_b64"] != "dHdv" || first["off"] != float64(8) {
		t.Fatal("SSE reconnect cursor")
	}
	f.s.degraded.Store(true)
	f.call(t, "send", object{"serial": "BOARD-1", "data": "x"}, 503)
	f.expect(t, "")
	f.v.feed(t, "aa")
	if degraded := read(); degraded["data_b64"] != "YWE=" || degraded["registry_degraded"] != true {
		t.Fatal("degraded stream")
	} else if _, exists := degraded["input_owner"]; exists {
		t.Fatal("false release")
	}
	f.s.degraded.Store(false)
	f.v.feed(t, "bb")
	if restored := read(); restored["data_b64"] != "YmI=" {
		t.Fatal("stream did not resume")
	} else if _, exists := restored["input_owner"]; !exists {
		t.Fatal("owner was not resent")
	}
	if e := os.Remove(filepath.Join(f.s.config.Directory, "demo")); e != nil {
		t.Fatal(e)
	}
	next := virtualPort(t, f.s.config.Directory, "demo")
	if e = f.s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	next.feed(t, "unrelated")
	for input.Scan() {
		if strings.HasPrefix(input.Text(), "data:") {
			t.Fatal("old stream survived replacement")
		}
	}
	if input.Err() != nil {
		t.Fatal(input.Err())
	}
	f.call(t, "session"+arg, nil, 404)
}
