//go:build decklab_registry_slice

package stationdemo

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtransfer"
)

func TestDemoNativeShell(t *testing.T) {
	b := Boards()[0]
	dir := t.TempDir()
	existing, missing := filepath.Join(dir, "host.txt"), filepath.Join(dir, "output")
	if e := os.WriteFile(existing, []byte("host-only"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, command := range []string{"uname -a", stationshell.ReadOSID, "echo 'quoted text'", "echo " + strings.Repeat("demo", 256), "cat " + stationshell.Quote(existing), "echo $(touch " + stationshell.Quote(missing) + ")", "evil; cmd"} {
		expected, rc := b.command(command)
		if command == stationshell.ReadOSID && (expected != "demo\n" || rc != 0) {
			t.Fatal("expected the synthetic demo system ID")
		}
		if strings.HasPrefix(command, "cat") && rc != 1 || strings.HasPrefix(command, "evil") && rc != 127 {
			t.Fatal("unsupported command")
		}
		nonce := "e775ba"
		frame := stationshell.Frame(stationshell.Command(command, nonce), "1a2b", "\r", false)
		raw, ok := b.frame(frame)
		if !ok {
			t.Fatalf("no reply for %.20s", command)
		}
		response, ok := stationshell.Response([]byte(raw), "1a2b")
		stdout, status, complete := stationshell.Exit(response, nonce)
		if !ok || !complete || stdout != expected || status != rc {
			t.Fatalf("unexpected reply: %.80q", response)
		}
	}
	if _, e := os.Stat(missing); !os.IsNotExist(e) {
		t.Fatal("host command executed")
	}
}

func TestDemoNativeFiles(t *testing.T) {
	b := Boards()[0]
	link := stationtransfer.Link{Eval: func(ctx context.Context, s string, d time.Duration) (string, error) {
		cmd := stationshell.Frame(s, "aa", "\r", true)
		raw, ok := b.frame(cmd)
		if !ok {
			t.Fatalf("unsupported frame %.60q", s)
		}
		v, valid := stationshell.Response([]byte(raw), "aa")
		if !valid {
			t.Fatal("no response")
		}
		return v, nil
	}}
	ctx := t.Context()
	data := make([]byte, stationtransfer.Batch+4096)
	rand.Read(data[:stationtransfer.Batch])
	path := "/tmp/demo '文 件'.txt"
	upload, e := stationtransfer.Start(ctx, link, "upload", path, int64(len(data)), false)
	if e != nil {
		t.Fatal(e)
	}
	if e = upload.Write(ctx, 0, data[:stationtransfer.Batch], true); e != nil {
		t.Fatal(e)
	}
	if e = upload.Write(ctx, stationtransfer.Batch, data[stationtransfer.Batch:], false); e != nil {
		t.Fatal(e)
	}
	if e = upload.Finish(ctx, fmt.Sprintf("%x", sha256.Sum256(data))); e != nil {
		t.Fatal(e)
	}
	if _, err := stationtransfer.Start(ctx, link, "upload", path, 0, false); err == nil {
		t.Fatal("missing conflict")
	}
	down, e := stationtransfer.Start(ctx, link, "download", path, 0, false)
	if e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	for down.Offset < down.Size {
		chunk, e := down.Read(ctx, down.Offset)
		if e != nil {
			t.Fatal(e)
		}
		out.Write(chunk)
	}
	if e = down.Finish(ctx, ""); e != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatal("download", e)
	}
	failed, e := stationtransfer.Start(ctx, link, "upload", path, 0, true)
	if e != nil {
		t.Fatal(e)
	}
	if failed.Finish(ctx, "wrong") == nil || failed.Abort(ctx) != nil || len(b.staged) != 0 || !bytes.Equal(b.files[path], data) {
		t.Fatal("abort must keep old file")
	}
}
