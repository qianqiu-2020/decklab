//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationtask"
)

type localFileChannel struct {
	calls, closed atomic.Int32
	runDir        string
}

func (*localFileChannel) Engine() string  { return "test" }
func (ch *localFileChannel) Close() error { ch.closed.Add(1); return nil }
func (ch *localFileChannel) Run(ctx context.Context, script string, input io.Reader, out, stderr io.Writer) (int, error) {
	ch.calls.Add(1)
	if script == stationadb.HostKeyProbe {
		_, e := io.WriteString(out, "serial=BOARD-1\nboot_id="+sampleBoot+"\nssh-ed25519 synthetic\n")
		return 0, e
	}
	before, command, ok := strings.Cut(script, "\nexec /bin/sh -c ")
	if !ok || !strings.Contains(before, "BOARD-1") || !strings.Contains(before, sampleBoot) {
		return -1, errors.New("missing identity")
	}
	if ch.runDir != "" {
		command = strings.ReplaceAll(command, "/run/", ch.runDir+"/")
		if !strings.Contains(command, ch.runDir+"/") {
			return -1, errors.New("expected a simulated runtime path")
		}
	}
	c := exec.CommandContext(ctx, "/bin/sh", "-c", "exec /bin/sh -c "+command)
	c.Stdin, c.Stdout, c.Stderr = input, out, stderr
	e := c.Run()
	if c.ProcessState == nil {
		return -1, e
	}
	return c.ProcessState.ExitCode(), e
}

func (f *apiFixture) fileClient(t *testing.T, mode string) *localFileChannel {
	ch := &localFileChannel{}
	f.ip()
	d := (&simulatedCommand{mode: mode}).client()
	d.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return ch, nil }
	f.s.config.ADB = d
	f.s.config.OpenSSH = func(ctx context.Context, opts stationadb.SSHOptions, keys string) (stationadb.Channel, error) {
		if !strings.Contains(keys, "ssh-ed25519") {
			return nil, errors.New("unverified key")
		}
		return ch, nil
	}
	return ch
}
func (f *apiFixture) submitFile(t *testing.T, m object) string {
	t.Helper()
	return text(f.call(t, "task-start", m, 202)["task"].(object), "id")
}
func (f *apiFixture) fileResult(t *testing.T, id string) object {
	t.Helper()
	task := f.waitJob(t, id)
	if task["state"] != "completed" {
		t.Fatalf("file task %s: %v %v %v", id, task["state"], task["error"], task["progress"])
	}
	result := task["result"].(object)
	tr, ok := result["transfer"].(object)
	if !ok || tr["sha256"] != result["sha256"] || task["progress"].(object)["phase"] != "completed" || tr["source"].(object)["verified_bytes"] != result["size"] || tr["destination"].(object)["verified_bytes"] != result["size"] {
		t.Fatal("inconsistent receipt")
	}
	return result
}
func TestFileTask(t *testing.T) {
	for _, mode := range []string{"serial", "adb", "leased-adb", "ssh", "changed", "reboot", "no-overwrite"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			ch := f.fileClient(t, mode)
			size := 32768
			channel := "adb"
			switch mode {
			case "serial":
				f.transferPeer(t)
				channel = "serial"
			case "ssh":
				channel = "ssh"
				size = 1<<20 + 27
			}
			data := make([]byte, size)
			rand.Read(data)
			a := f.stageFile(t, data)
			path := filepath.Join(t.TempDir(), "hello '世界")
			if mode == "no-overwrite" {
				if e := os.WriteFile(path, []byte("preserve"), 0600); e != nil {
					t.Fatal(e)
				}
			}
			m := object{"kind": "file-upload", "client_id": "first", "connection_id": f.a.id, "serial": "BOARD-1", "path": path, "channel": channel, "request_id": randomID(), "artifact_id": a["id"]}
			var proof object
			if mode == "leased-adb" {
				proof = f.call(t, "input-claim", object{"scope": "board", "serial": "BOARD-1", "connection_id": f.a.id, "client_id": "first"}, 200)["execution_lease"].(object)
				m["execution_lease"] = proof
			}
			id := f.submitFile(t, m)
			if id != f.submitFile(t, m) {
				t.Fatal("in-flight replay")
			}
			bad := maps.Clone(m)
			bad["path"] = path + ".wrong"
			f.call(t, "task-start", bad, 409)
			if mode == "changed" || mode == "reboot" || mode == "no-overwrite" {
				row := f.waitJob(t, id)
				if row["state"] != "failed" {
					t.Fatal(row["state"])
				}
				b, e := os.ReadFile(path)
				if mode == "no-overwrite" {
					if e != nil || string(b) != "preserve" {
						t.Fatal("overwrote existing file")
					}
				} else if !errors.Is(e, os.ErrNotExist) || ch.calls.Load() != 0 {
					t.Fatal("wrote to replacement board")
				}
				if f.call(t, "artifact?id="+text(a, "id")+"&serial=BOARD-1", nil, 200)["artifact"].(object)["state"] != "ready" {
					t.Fatal("failed upload consumed input")
				}
				return
			}
			result := f.fileResult(t, id)
			if proof != nil {
				if result["boot_id"] != sampleBoot || result["reservation_id"] != proof["id"] || result["lease_generation"] != proof["generation"] ||
					result["artifact_id"] != a["id"] || result["overwrite"] != false {
					t.Fatal("upload receipt lost its exact binding")
				}
			} else if result["artifact_id"] != nil || result["boot_id"] != nil {
				t.Fatal("unexpected upload proof")
			}
			if b, e := os.ReadFile(path); e != nil || !bytes.Equal(b, data) || result["sha256"] != a["sha256"] {
				t.Fatal("upload differed", e)
			}
			if id != f.submitFile(t, m) {
				t.Fatal("terminal replay")
			}
			delete(m, "artifact_id")
			m["request_id"], m["kind"] = randomID(), "file-download"
			download := f.submitFile(t, m)
			result = f.fileResult(t, download)
			serial := "BOARD-1"
			_, r, e := f.s.artifacts.Read(t.Context(), text(result, "artifact_id"), stationartifact.Owner{Actor: "web", Serial: &serial}, "")
			if e != nil {
				t.Fatal(e)
			}
			defer r.Close()
			b, e := io.ReadAll(r)
			if e != nil || !bytes.Equal(b, data) || result["sha256"] != a["sha256"] {
				t.Fatal("download differed", e)
			}
			if n := ch.calls.Load(); n != ch.closed.Load() || mode == "adb" && n != 6 || mode == "ssh" && n != 12 {
				t.Fatal(n, ch.closed.Load())
			}
		})
	}
}

func TestSmallSerialUploadOnMinimalShell(t *testing.T) {
	for _, mode := range []string{"minimal", "managed-port", "missing-count", "no-byte-reader"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			if mode == "managed-port" {
				f.a = f.changeMode(t, f.a, "port")
				f.v.feed(t, "~ # ")
				awaitBytes(t, f.a, "~ # ")
			}
			prefix := `head(){ return 127; }; sha256sum(){ return 127; }; base64(){ return 127; }
od(){ return 127; }; hexdump(){ return 127; }; dd(){ return 127; }
`
			switch mode {
			case "missing-count":
				prefix += "wc(){ return 127; }\n"
			case "no-byte-reader":
				prefix += "read(){ return 1; }\n"
			}
			busybox, _ := exec.LookPath("busybox")
			f.transferShell(t, func(ctx context.Context, script string) *exec.Cmd {
				if busybox != "" {
					return exec.CommandContext(ctx, busybox, "ash", "-c", prefix+script)
				}
				return exec.CommandContext(ctx, "/bin/bash", "-c", prefix+script)
			})
			data := make([]byte, 659)
			rand.Read(data)
			a := f.stageFile(t, data)
			path := filepath.Join(t.TempDir(), "sample.bat")
			id := f.submitFile(t, object{"kind": "file-upload", "client_id": "first", "connection_id": f.a.id,
				"serial": f.a.serial(), "path": path, "channel": "serial", "request_id": randomID(), "artifact_id": a["id"]})
			success := mode == "minimal" || mode == "managed-port"
			if success {
				result := f.fileResult(t, id)
				if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, data) || result["sha256"] != a["sha256"] {
					t.Fatal("unverified serial upload", err)
				}
			} else {
				task := f.waitJob(t, id)
				want := map[string]string{"missing-count": "wc -c", "no-byte-reader": "无法回读文件"}[mode]
				tr := child(child(task, "progress"), "transfer")
				if task["state"] != "failed" || !strings.Contains(text(task, "error"), want) ||
					tr["failed_operation"] != "preparing" || child(tr, "destination")["attempted_bytes"] != float64(0) {
					t.Fatalf("unexpected preflight: %v %v %v", task["state"], task["error"], tr)
				}
			}
			files, err := os.ReadDir(filepath.Dir(path))
			if err != nil || len(files) > 0 && (!success || len(files) != 1) {
				t.Fatal("unexpected files after upload", err, files)
			}
		})
	}
}

func TestFileTaskCopy(t *testing.T) {
	opts := Options{Base: t.TempDir(), Directory: t.TempDir(), TerminalWorker: os.Getenv("DECKLAB_TEST_TERMINAL_WORKER")}
	v1, v2 := virtualPort(t, opts.Directory, "a"), virtualPort(t, opts.Directory, "b")
	prepareStation(t, opts, v1, v2)
	s := newTestStation(t, opts)
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	f := &apiFixture{s, v1, s.ports["a"], server, &http.Client{Timeout: 5 * time.Second}}
	dest := &apiFixture{s, v2, s.ports["b"], server, f.client}
	f.fileClient(t, "")
	sent := dest.transferPeer(t)
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "destination")
	data := make([]byte, 50000)
	rand.Read(data)
	if e := os.WriteFile(src, data, 0600); e != nil {
		t.Fatal(e)
	}
	m := object{"kind": "file-copy", "serial": "BOARD-1", "connection_id": f.a.id, "source_channel": "adb", "path": src, "to_path": dst, "to_key": dest.a.key(), "to_serial": "BOARD-2", "to_connection_id": dest.a.id, "request_id": randomID()}
	result := f.fileResult(t, f.submitFile(t, m))
	if b, e := os.ReadFile(dst); e != nil || !bytes.Equal(b, data) || result["source_channel"] != "adb" || result["destination_channel"] != "serial" || sent.Load() != 4 {
		t.Fatal(e, sent.Load())
	}
	m["to_connection_id"], m["request_id"] = randomID(), randomID()
	f.call(t, "task-start", m, 409)
	if sent.Load() != 4 {
		t.Fatal("wrote to wrong destination")
	}
}

type interruptFileChannel struct {
	*localFileChannel
	sent        chan struct{}
	loseCleanup bool
}

func (ch *interruptFileChannel) Run(ctx context.Context, script string, in io.Reader, out, stderr io.Writer) (int, error) {
	if in == nil {
		select {
		case <-ch.sent:
			if ch.loseCleanup {
				ch.calls.Add(1)
				return -1, errors.New("simulated disconnect during cleanup")
			}
		default:
		}
		return ch.localFileChannel.Run(ctx, script, in, out, stderr)
	}
	ch.calls.Add(1)
	close(ch.sent)
	<-ctx.Done()
	return -1, ctx.Err()
}
func TestFileTaskCancellation(t *testing.T) {
	t.Run("confirmed", func(t *testing.T) { fileTaskCancellation(t, false) })
	t.Run("unconfirmed", func(t *testing.T) { fileTaskCancellation(t, true) })
}

func fileTaskCancellation(t *testing.T, loseCleanup bool) {
	t.Helper()
	f := apiStation(t, false)
	ch := &interruptFileChannel{f.fileClient(t, ""), make(chan struct{}), loseCleanup}
	f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return ch, nil }
	path := filepath.Join(t.TempDir(), "dest")
	a := f.stageFile(t, []byte("do not publish"))
	m := object{"kind": "file-upload", "connection_id": f.a.id, "serial": "BOARD-1", "path": path, "channel": "adb", "request_id": randomID(), "artifact_id": a["id"]}
	id := f.submitFile(t, m)
	select {
	case <-ch.sent:
	case <-time.After(3 * time.Second):
		t.Fatal("never entered binary channel")
	}
	f.call(t, "task-cancel", object{"id": id}, 200)
	row := f.waitJob(t, id)
	if !strings.HasPrefix(text(row, "state"), "cancel") || text(row["progress"].(object)["transfer"].(object), "failed_side") != "destination" {
		t.Fatal(row["state"], row["error"], row["progress"])
	}
	if (child(row, "result")["cleanup_confirmed"] == false) != loseCleanup {
		t.Fatalf("missing or incorrect staging cleanup evidence: %v", row)
	}
	if _, e := os.Stat(path); !errors.Is(e, os.ErrNotExist) {
		t.Fatalf("published cancelled upload: %v", e)
	}
	if items, e := os.ReadDir(filepath.Dir(path)); e != nil || (len(items) > 0) != loseCleanup {
		t.Fatalf("partial upload: %d %v", len(items), e)
	}
	if id != f.submitFile(t, m) || ch.calls.Load() != 3 || ch.closed.Load() != 3 {
		t.Fatal("unexpected dispatch or closure", ch.calls.Load(), ch.closed.Load())
	}
}

func TestPlanTemporaryUploadAdmission(t *testing.T) {
	f := apiStation(t, false)
	f.fileClient(t, "adb").runDir = t.TempDir()
	data := []byte("test upload")
	a := f.stageFile(t, data)
	req := strings.Repeat("d", 32)
	scope := object{"scope": "board", "client_id": "first", "serial": "BOARD-1", "connection_id": f.a.id}
	scope["execution_lease"] = f.call(t, "input-claim", scope, 200)["execution_lease"]
	args := maps.Clone(scope)
	delete(args, "scope")
	args["kind"], args["path"], args["channel"], args["artifact_id"], args["request_id"] = "file-upload", "/run/decklab-"+req, "adb", a["id"], req
	result := f.fileResult(t, f.submitFile(t, args))
	f.call(t, "input-release", scope, 200)
	u := object{"request_id": req, "boot_id": sampleBoot, "sha256": result["sha256"], "size": len(data)}
	p := stationtask.PlanAdmission{Actor: "web", Client: "first", RequestID: "test-upload-parent", TaskID: randomID(), Digest: strings.Repeat("f", 64), Serial: "BOARD-1", ConnectionID: f.a.id, Steps: 3}
	definition := func() json.RawMessage {
		b, err := json.Marshal(object{"name": "file", "steps": []object{{"kind": "shell"}, {"kind": "titanx", "temporary_upload": u}, {"kind": "shell"}}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for key, bad := range (object{"request_id": strings.Repeat("f", 32), "boot_id": "changed", "sha256": strings.Repeat("0", 64), "size": len(data) + 1}) {
		orig := u[key]
		u[key] = bad
		p.Definition = definition()
		u[key] = orig
		if _, e := f.s.registry.AdmitPlan(t.Context(), p); e == nil {
			t.Fatal("accepted changed upload", key)
		}
	}
	p.Definition = definition()
	if r, e := f.s.registry.AdmitPlan(t.Context(), p); e != nil || r.Replayed {
		t.Fatal(r, e)
	}
	if _, e := f.s.registry.PlanCheckpoint(t.Context(), p.TaskID, p.Actor, "failed", "observed", "failed", json.RawMessage("{}"), json.RawMessage("[]")); e != nil {
		t.Fatal(e)
	}
	if r, e := f.s.registry.AdmitPlan(t.Context(), p); e != nil || !r.Replayed || r.TaskID != p.TaskID {
		t.Fatal("lost original", r, e)
	}
	p.RequestID, p.TaskID = "next-upload-parent", randomID()
	if _, e := f.s.registry.AdmitPlan(t.Context(), p); e == nil || !strings.Contains(e.Error(), "原请求") {
		t.Fatal("accepted used upload", e)
	}
}
