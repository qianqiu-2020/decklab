//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

func TestMacSerialRescue(t *testing.T) {
	for _, scenario := range []string{"reopen", "before-issue", "before-reopen", "after-open", "unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			_, v, s := calloutFixture(t)
			a := s.ports[v.port.Key]
			var samples atomic.Int32
			s.rescue = rescueHelper{reopen: true, snapshot: func(dir string, p stationuart.Port) *stationtask.RescueAttachment {
				if p != v.port || !stationuart.Attached(dir, p) {
					return nil
				}
				const dev, slot = "/dev/cu.usbserial-A", "1-2.3"
				client := uint64(180)
				n := samples.Add(1)
				switch scenario {
				case "before-issue":
					if n >= 2 {
						client++
					}
				case "before-reopen":
					if n >= 4 {
						client++
					}
				case "after-open":
					if n >= 5 {
						client++
					}
				case "unavailable":
					client = 0
				}
				if n >= 4 && n <= 5 && !a.capturePaused() {
					t.Error("reader was not paused")
				}
				tree := &stationusb.MacTree{SerialPorts: map[string]string{dev: slot}, CalloutIDs: map[string]uint64{dev: client}, Instances: map[string]stationusb.Instance{slot: {Node: 171, Address: 7}}}
				p.Device = dev // simulated IORegistry entry for the test PTY
				return macRescueAttachment(tree, p)
			}}
			requestID := randomID()
			input, _ := json.Marshal(object{"key": a.key(), "connection_id": a.id, "serial": a.serial(), "mode": "rebind", "request_id": requestID})
			call := func(method, path string, code int) object {
				t.Helper()
				var data []byte
				if method == "POST" {
					data = input
				}
				req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(data))
				req.Header.Set("X-DeckLab-Owner", "1")
				res := httptest.NewRecorder()
				s.ServeHTTP(res, req)
				var body object
				if json.Unmarshal(res.Body.Bytes(), &body) != nil || res.Code != code {
					t.Fatalf("%s: status %d %s", path, res.Code, res.Body.String())
				}
				return body
			}
			if scenario == "unavailable" {
				call("POST", "/api/rescue", 409)
				return
			}
			task := child(call("POST", "/api/rescue", 202), "task")
			id := text(task, "id")
			for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
				task = child(call("GET", "/api/task?id="+id, 200), "task")
				if state := text(task, "state"); state == "completed" || state == "failed" || state == "interrupted" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if task["kind"] != "serial-rescue" || task["request_id"] != requestID {
				t.Fatal(task)
			}
			switch scenario {
			case "before-reopen", "after-open":
				if task["outcome"] != "unknown" || !a.stopping.Load() {
					t.Fatal(task)
				}
				return
			case "before-issue":
				if task["outcome"] != "not-issued" {
					t.Fatal(task)
				}
				return
			}
			if task["outcome"] != "acknowledged" || child(task, "result")["recovered"] != false || a.capturePaused() {
				t.Fatal(task)
			}
			original := samples.Load()
			if next := child(call("POST", "/api/rescue", 202), "task"); next["id"] != id || samples.Load() != original {
				t.Fatal("a retry reopened the port")
			}
			v.feed(t, "one reader\r\n")
			awaitBytes(t, a, "one reader\r\n")
		})
	}
}
