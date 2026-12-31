//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/transferfixture"
	"golang.org/x/sys/unix"
)

// A private PTY connects to a shell whose only input is the generated test
// protocol. Never open a physical port. Echo frames and split diagnostics
// across reads, just as a UART peer would do.
func (f *apiFixture) transferPeer(t *testing.T) *atomic.Int32 {
	return f.transferShell(t, func(ctx context.Context, script string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", script)
	})
}

func (f *apiFixture) transferShell(t *testing.T, shell func(context.Context, string) *exec.Cmd) *atomic.Int32 {
	transferfixture.LinuxTools(t)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	count := new(atomic.Int32)
	t.Cleanup(func() { stop(); <-done })
	go func() {
		defer close(done)
		var input strings.Builder
		var buf [4096]byte
		send := func(b string) bool {
			for b != "" && ctx.Err() == nil {
				n, e := unix.Write(f.v.fd, []byte(b[:min(len(b), 500)]))
				if errors.Is(e, unix.EAGAIN) {
					time.Sleep(time.Millisecond)
					continue
				}
				if e != nil {
					return false
				}
				b = b[n:]
			}
			return b == ""
		}
		for ctx.Err() == nil {
			n, e := unix.Read(f.v.fd, buf[:])
			if errors.Is(e, unix.EAGAIN) {
				time.Sleep(time.Millisecond)
				continue
			}
			if e != nil {
				return
			}
			input.Write(buf[:n])
			line := input.String()
			if line == "\r" {
				send("\r\nroot@fixture:~# ")
				input.Reset()
				continue
			}
			if !strings.HasSuffix(line, "unset __decklab_transfer __decklab_transfer_nl\r") {
				continue
			}
			if !strings.HasPrefix(line, "__decklab_transfer=''") {
				t.Error("unexpected PTY command")
				return
			}
			count.Add(1)
			cmd := shell(ctx, strings.ReplaceAll(line, "\r", "\n"))
			out, e := cmd.CombinedOutput()
			if e != nil {
				if ctx.Err() == nil {
					t.Errorf("fixture shell frame %d: %v", count.Load(), e)
				}
				return
			}
			input.Reset()
			if !send(line+"\r\n[  123.") || !send("000000] test kernel message\r\n"+string(out)+"root@fixture:~# ") {
				return
			}
		}
	}()
	return count
}

func TestSerialTransferHTTP(t *testing.T) {
	f := apiStationWithHistory(t, false, 4096)
	count := f.transferPeer(t)
	args := f.serialArgs(t)
	delete(args, "kind")
	delete(args, "command")
	delete(args, "timeout")
	delete(args, "request_id")
	args["path"] = filepath.Join(t.TempDir(), "file '界")
	data := make([]byte, 30720)
	rand.Read(data)
	sum := sha256.Sum256(data)
	args["direction"], args["size"] = "upload", len(data)
	call := func(op string, args object, want int) object {
		t.Helper()
		return f.call(t, "file-transfer/"+op, args, want)
	}
	row := call("start", args, 200)
	active := f.call(t, "devices?session_activity=1", nil, 200)["devices"].([]any)[0].(object)
	if projection := child(active, "transfer_activity"); projection["channel"] != "serial" || projection["actor"] != "web" || len(projection) != 3 || child(active, "session_counts")["transfer"] != float64(1) {
		t.Fatal("missing direct transfer", projection)
	}
	if row["sha256"] != nil || row["offset"] != float64(0) || row["batch_size"] != float64(30720) {
		t.Fatal(row)
	}
	args["id"] = row["id"]
	upload := maps.Clone(args)
	upload["offset"], upload["data_b64"] = 0, base64.StdEncoding.EncodeToString(data)
	call("start", args, 409)
	stale := maps.Clone(upload)
	stale["client_id"] = "another"
	call("batch", stale, 409)
	stale = maps.Clone(upload)
	stale["data_b64"] = "bad\r\n!"
	call("batch", stale, 400)
	f.call(t, "input-renew", args, 200)
	if count.Load() != 1 {
		t.Fatal("invalid input reached the wire")
	}
	if got := call("batch", upload, 200); got["offset"] != float64(len(data)) {
		t.Fatal(got)
	}
	call("batch", upload, 409)
	if got := call("finish", args, 200); got["sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatal("upload digest")
	}
	if count.Load() != 3 || f.a.transfer.Load() != nil {
		t.Fatal("upload replay or stale lock")
	}
	if raw, e := os.ReadFile(text(args, "path")); e != nil || !bytes.Equal(raw, data) {
		t.Fatal("invalid upload", e)
	}
	args["direction"] = "download"
	row = call("start", args, 200)
	args["id"] = row["id"]
	var downloaded []byte
	for len(downloaded) < len(data) {
		args["offset"] = len(downloaded)
		next := call("chunk", args, 200)
		b, e := base64.StdEncoding.DecodeString(text(next, "data_b64"))
		if e != nil || len(b) == 0 {
			t.Fatal("empty chunk", e)
		}
		downloaded = append(downloaded, b...)
	}
	call("finish", args, 200)
	if !bytes.Equal(downloaded, data) || count.Load() != 8 {
		t.Fatal("invalid download")
	}
	if os.Getenv("DECKLAB_TEST_TERMINAL_WORKER") != "" {
		display := f.a.screen.Present(object{}, 0, 0, true)
		snap, _ := display["terminal_snapshot"].(object)
		raw, e := base64.StdEncoding.DecodeString(text(snap, "data"))
		if e != nil || bytes.Contains(raw, []byte("__decklab")) || bytes.Contains(raw, []byte("SD_DATA")) || !bytes.Contains(raw, []byte("test kernel message")) {
			t.Fatalf("screen leaked payload or lost message, size=%d err=%v", len(raw), e)
		}
	}
	args["direction"], args["path"] = "upload", filepath.Join(t.TempDir(), "abort")
	args["id"] = call("start", args, 200)["id"]
	if call("abort", args, 200)["aborted"] != true || f.a.transfer.Load() != nil {
		t.Fatal("failed abort")
	}
	items, e := os.ReadDir(filepath.Dir(text(args, "path")))
	if e != nil || len(items) != 0 {
		t.Fatal("aborted staging path retained")
	}
	call("abort", args, 409)
}

func TestSerialTransferDisconnect(t *testing.T) {
	f := apiStationWithHistory(t, false, 4096)
	f.transferPeer(t)
	file := filepath.Join(t.TempDir(), "source")
	if e := os.WriteFile(file, []byte("ok"), 0600); e != nil {
		t.Fatal(e)
	}
	args := object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "first", "direction": "download", "path": file}
	serial := f.channelClaim(t, "serial")
	f.call(t, "file-transfer/start", args, 423)
	f.call(t, "input-release", serial, 200)

	// UART ownership and remote command sessions are independent in
	// both admission orders. Only a probe using this UART must wait.
	adb := &simulatedCommand{sent: make(chan string, 4)}
	f.s.config.ADB = adb.client()
	other := f.channelClaim(t, "adb")
	f.call(t, "file-transfer/start", args, 200)
	for _, channel := range []string{"serial", ""} {
		req := object{"serial": f.a.serial(), "scope": "board", "client_id": "peer", "connection_id": f.a.id}
		if channel != "" {
			req["scope"], req["channel"] = "channel", channel
		}
		f.call(t, "input-claim", req, 423)
	}
	task := child(f.call(t, "task-start", channelCommand(other), 202), "task")
	if done := f.waitJob(t, text(task, "id")); done["state"] != "completed" || child(child(done, "result"), "adb_receipt")["exit_code"] != float64(7) {
		t.Fatal(done)
	}
	f.call(t, "input-release", other, 200)
	for _, channel := range []string{"adb", "ssh"} {
		f.call(t, "input-release", f.channelClaim(t, channel), 200)
	}
	if f.a.write.TryLock() {
		f.a.write.Unlock()
		t.Fatal("overlapping serial input")
	}
	f.a.halt()
	select {
	case <-f.a.done:
	case <-time.After(2 * time.Second):
		t.Fatal("transfer blocked disconnect")
	}
	if f.a.transfer.Load() != nil {
		t.Fatal("transfer survived disconnect")
	}
}
