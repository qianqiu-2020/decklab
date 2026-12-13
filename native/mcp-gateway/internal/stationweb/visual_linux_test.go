//go:build decklab_registry_slice

package stationweb

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationagent"
)

func visualPicture(level byte) []byte {
	im := image.NewGray(image.Rect(0, 0, 216, 142))
	for i := range im.Pix {
		im.Pix[i] = level
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, im)
	return buf.Bytes()
}

func colorOrder(body object) ([]string, error) {
	messages, _ := body["messages"].([]any)
	if len(messages) == 0 {
		return nil, fmt.Errorf("missing messages")
	}
	message, _ := messages[0].(object)
	parts, _ := message["content"].([]any)
	for _, v := range parts {
		item, _ := v.(object)
		imageURL, _ := item["image_url"].(object)
		url := str(imageURL, "url")
		if url == "" {
			continue
		}
		_, data, _ := strings.Cut(url, ",")
		raw, e := base64.StdEncoding.DecodeString(data)
		if e != nil {
			return nil, e
		}
		picture, e := png.Decode(bytes.NewReader(raw))
		if e != nil {
			return nil, e
		}
		palette := map[color.RGBA]string{{255, 0, 0, 255}: "red", {0, 255, 0, 255}: "green", {0, 0, 255, 255}: "blue", {255, 255, 0, 255}: "yellow"}
		var names []string
		for i := 0; i < 4; i++ {
			pixel := color.RGBAModel.Convert(picture.At(i%2*64+20, i/2*64+20)).(color.RGBA)
			names = append(names, palette[pixel])
		}
		return names, nil
	}
	return nil, fmt.Errorf("missing calibration image")
}

// This opt-in integration test runs a real Rust binary against a loopback TLS
// completion fixture. The subprocess inherits no credentials or proxy settings.
func TestVisualNativeRust(t *testing.T) {
	path := os.Getenv("DECKLAB_TEST_VISUAL_RUNNER")
	if path == "" {
		t.Skip("set DECKLAB_TEST_VISUAL_RUNNER to a local visual runner")
	}
	if os.Getenv("DECKLAB_TEST_RUST_CHILD") == "" {
		home := t.TempDir()
		binary, e := os.Executable()
		if e != nil {
			t.Fatal(e)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "-test.run=^TestVisualNativeRust$", "-test.v")
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "TMPDIR=" + home, "DECKLAB_TEST_VISUAL_RUNNER=" + path, "DECKLAB_TEST_RUST_CHILD=1", "GOMAXPROCS=2", "NO_PROXY=127.0.0.1"}
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("isolated visual test: %v\n%s", e, out)
		}
		return
	}
	root := t.TempDir()
	data, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(root, "decklab-visual-runner"), data, 0700); e != nil {
		t.Fatal(e)
	}
	key := stationagent.NewID()
	proof := object{"id": stationagent.NewID(), "generation": 1, "token": stationagent.NewID()}
	var requests, frames, clicks, releases, revocations atomic.Int32
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer "+key || bytes.Contains(raw, []byte(str(proof, "token"))) {
			t.Error("model authentication or isolation failed")
			w.WriteHeader(400)
			return
		}
		body, e := decode(raw)
		if e != nil {
			w.WriteHeader(400)
			return
		}
		n := requests.Add(1)
		name := ""
		args := object{}
		switch n {
		case 1:
			colors, e := colorOrder(body)
			if e != nil {
				t.Error(e)
				w.WriteHeader(400)
				return
			}
			name, args = "report_colors", object{"colors": colors}
		case 2:
			name, args = "capture_desktop", object{"reason": "inspect the desktop"}
		case 3:
			if !bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString(visualPicture(70)))) {
				t.Error("original input frame missing")
			}
			name, args = "click_desktop", object{"x": 12, "y": 32, "frame_id": "screen-1", "reason": "select the menu"}
		case 4:
			if !bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString(visualPicture(140)))) {
				t.Error("result frame missing")
			}
			name, args = "report_test_result", object{"verdict": "PASS", "reason": "Menu appeared"}
		default:
			w.WriteHeader(400)
			return
		}
		arguments, _ := json.Marshal(args)
		tool := object{"id": fmt.Sprintf("call-%d", n), "type": "function", "function": object{"name": name, "arguments": string(arguments)}}
		reply(w, 200, object{"id": "test", "object": "chat.completion", "created": 1, "model": body["model"], "choices": []object{{"index": 0, "message": object{"role": "assistant", "content": "", "tool_calls": []object{tool}}, "finish_reason": "tool_calls"}}})
	}))
	defer endpoint.Close()
	cert := filepath.Join(root, "local.crt")
	if e = os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: endpoint.Certificate().Raw}), 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("SSL_CERT_FILE", cert)
	t.Setenv("DECKLAB_DEVICE_AGENT_URL", endpoint.URL+"/v1")
	t.Setenv("DECKLAB_DEVICE_AGENT_KEY", key)
	board := object{"key": "demo", "serial": "BOARD", "connection_id": "current", "alive": true}
	backend := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/devices" {
			reply(w, 200, object{"devices": []object{board}})
			return
		}
		var d object
		if json.NewDecoder(r.Body).Decode(&d) != nil {
			t.Error("invalid collector request")
			w.WriteHeader(400)
			return
		}
		if r.URL.Path == "/api/agent-revoke" {
			revocations.Add(1)
			reply(w, 200, object{"actor": d["actor"], "revocation_generation": d["revocation_generation"], "sessions_closed": true})
			return
		}
		if !strings.HasPrefix(str(d, "actor"), "shared-agent/") || r.Header.Get("X-DeckLab-Actor") != d["actor"] || d["serial"] != board["serial"] || d["connection_id"] != board["connection_id"] {
			t.Error("authority or selected board missing")
			w.WriteHeader(403)
			return
		}
		if r.URL.Path != "/api/input-claim" {
			lease, _ := d["execution_lease"].(object)
			if lease["token"] != proof["token"] {
				t.Error("original lease missing")
				w.WriteHeader(409)
				return
			}
		}
		result := object{"ok": true}
		switch r.URL.Path {
		case "/api/input-claim", "/api/input-renew":
			result["execution_lease"] = proof
		case "/api/input-release":
			releases.Add(1)
		case "/api/desktop/reserved-open", "/api/desktop/reserved-frame":
			result["session"] = object{"id": d["sid"], "serial": "BOARD", "provider": "rdp"}
			if strings.HasSuffix(r.URL.Path, "frame") {
				n := frames.Add(1)
				result["frame"] = object{"id": fmt.Sprintf("screen-%d", n), "width": 216, "height": 142}
				result["png_base64"] = base64.StdEncoding.EncodeToString(visualPicture(byte(n * 70)))
			}
		case "/api/desktop/reserved-input":
			if d["frame_id"] != "screen-1" || d["action"] != "click" || d["x"] != float64(12) || d["y"] != float64(32) {
				t.Error("wrong coordinates or input frame")
			}
			clicks.Add(1)
			result["task"] = object{"id": "one-click", "state": "completed", "outcome": "acknowledged", "kind": "desktop-input", "request_id": d["request_id"]}
		case "/api/desktop/reserved-close":
		default:
			t.Error("unexpected collector route", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		reply(w, 200, result)
	}
	s := fixture(t, backend, func(c *Config) {
		if e := ConfigureAgent(c, AgentOptions{Base: c.StaticRoot, Root: root}); e != nil {
			t.Fatal(e)
		}
	})
	defer s.CloseAgent()
	// Use the private worker route for execution. The public service reads the
	// completed archive from shared storage after the worker stops.
	workerConfig := s.cfg
	workerConfig.Agent.worker = true
	worker, err := New(workerConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.CloseAgent()
	service := httptest.NewServer(http.HandlerFunc(worker.agentPrivate))
	defer service.Close()
	s.cfg.Agent.link = &Link{origin: service.URL, transport: service.Client().Transport}
	catalog := `{"gui_checks":[{"id":"DESKTOP","title":"Menu","session":"desktop","desktop":"interact","steps":"Select the menu","assertion":"Menu appears","required_inputs":["click_desktop"],"input_limits":{"click_desktop":1}}]}`
	if e = os.WriteFile(filepath.Join(s.cfg.Agent.Base, "visual-cases.json"), []byte(catalog), 0600); e != nil {
		t.Fatal(e)
	}
	get := func(path, body string, status int) object {
		r := request(path, body)
		r.Header.Set("Authorization", "Bearer "+s.admin())
		return output(t, call(t, s, r, status))
	}
	catalogue := get("/api/visual-case-catalog", "", 200)
	id := stationagent.NewID()
	payload, _ := json.Marshal(object{"key": "demo", "connection_id": "current", "run_id": id, "stage": "desktop", "revision": catalogue["revision"]})
	get("/api/visual-case-run", string(payload), 202)
	deadline := time.Now().Add(25 * time.Second)
	var run object
	for time.Now().Before(deadline) {
		run = get("/api/visual-case-run?run_id="+id, "", 200)
		if run["state"] != "running" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	results, _ := run["results"].([]any)
	if len(results) != 1 || run["state"] != "completed" {
		t.Fatalf("run failed (%v, %v, model calls %d)", run["state"], run["error"], requests.Load())
	}
	row := results[0].(object)
	if row["verdict"] != "PASS" || requests.Load() != 4 || clicks.Load() != 1 || frames.Load() != 2 || releases.Load() != 1 || revocations.Load() != 1 {
		t.Fatalf("verdict=%v answer=%v calls=%d clicks=%d frames=%d releases=%d revoke=%d", row["verdict"], row["answer"], requests.Load(), clicks.Load(), frames.Load(), releases.Load(), revocations.Load())
	}
	service.Close()
	pathReplay := "/api/visual-case-replay?run_id=" + id + "&case_id=DESKTOP"
	replay := get(pathReplay, "", 200)
	steps, _ := replay["steps"].([]any)
	pics, _ := replay["frames"].(object)
	if len(steps) < 6 || len(pics) != 2 {
		t.Fatalf("lost replay steps %d frames %d", len(steps), len(pics))
	}
	screen := get(pathReplay+"&frame_id=screen-1", "", 200)
	if screen["png_base64"] != base64.StdEncoding.EncodeToString(visualPicture(70)) {
		t.Fatal("original frame changed")
	}
}
