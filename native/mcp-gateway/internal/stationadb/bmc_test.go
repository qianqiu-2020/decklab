package stationadb

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/spacemitbmc"
)

func TestBMCObserveReadyAndSingleSanitizedFrame(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" || r.URL.RequestURI() != "/api/v1/devices/name/fixture" || r.ContentLength != 0 {
			t.Errorf("unexpected controller request: %s %s, body length %d", r.Method, r.URL.RequestURI(), r.ContentLength)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if user, pass, ok := r.BasicAuth(); !ok || user != "fixture-user" || pass != "fixture-password" {
			t.Error("expected the configured Basic credentials")
		}
		fmt.Fprint(w, `{"code":0,"data":{"name":"fixture","module_index":0,"adb_port":"usb:3-4.2","status":"offline","PowerState":"On","ip":"192.0.2.1","opaque":"private"}}`)
	}))
	defer server.Close()
	input, control := io.Pipe()
	output, banner := io.Pipe()
	defer output.Close()
	finished := make(chan error, 1)
	go func() {
		err := Run(input, banner)
		_ = banner.CloseWithError(err)
		finished <- err
	}()
	defer func() {
		control.Close()
		input.Close()
		if err := <-finished; err != nil {
			t.Errorf("worker shutdown: %v", err)
		}
	}()
	line, err := bufio.NewReader(output).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var ready struct {
		Version    int    `json:"version"`
		Port       int    `json:"port"`
		Key        string `json:"key"`
		BMCObserve bool   `json:"bmc_observe"`
	}
	t.Logf("native readiness line: %d bytes", len(line))
	if err := json.Unmarshal(line, &ready); err != nil || ready.Version != 1 || !ready.BMCObserve || len(line) > 512 {
		t.Fatalf("invalid native readiness (%d bytes): %v", len(line), err)
	}
	client, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", ready.Port), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	target := &spacemitbmc.Target{Origin: server.URL, Board: "fixture", ModuleIndex: 0, USBPort: "3-4.2",
		Username: "fixture-user", Password: "fixture-password", TimeoutMS: 1000}
	if err := json.NewEncoder(client).Encode(request{Key: ready.Key, Operation: "bmc-observe", BMC: target}); err != nil {
		t.Fatal(err)
	}
	reply, err := readFrame(client)
	if err != nil || reply.channel != 23 || string(reply.data) != `{"reachable":true,"identity_verified":true,"availability":"offline"}` {
		t.Fatalf("unexpected observation reply %+v: %v", reply, err)
	}
	if _, err := readFrame(client); err != io.EOF {
		t.Fatalf("expected a single observation frame and EOF; got %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("controller received %d requests, want 1", got)
	}
}

func TestBMCObservationRejectsAnActionBeforeDialing(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer server.Close()
	service, client := pair(t)
	finished := make(chan error, 1)
	go func() {
		finished <- serve(service, testKey, func() {}, nil, nil, nil, nil)
	}()
	target := &spacemitbmc.Target{Origin: server.URL, Board: "fixture", USBPort: "3-4.2", Action: "power-off",
		Username: "fixture-user", Password: "fixture-password", TimeoutMS: 1000}
	if err := json.NewEncoder(client).Encode(request{Key: testKey, Operation: "bmc-observe", BMC: target}); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err == nil {
		t.Fatal("observation accepted control parameters")
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("malformed observation reached the controller %d times", got)
	}
}
