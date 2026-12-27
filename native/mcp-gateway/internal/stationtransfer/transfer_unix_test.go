//go:build decklab_registry_slice && (linux || darwin)

package stationtransfer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/transferfixture"
)

func shell(ctx context.Context, script string, in io.Reader, out io.Writer) error {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.Stdin, cmd.Stdout = in, out
	return cmd.Run()
}
func eval(ctx context.Context, script string, timeout time.Duration) (string, error) {
	ctx, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	var b bytes.Buffer
	if e := shell(ctx, script, nil, &b); e != nil {
		return "", fail(502, "missing receipt")
	}
	return b.String(), nil
}
func TestTransferRealFiles(t *testing.T) {
	transferfixture.LinuxTools(t)
	for _, mode := range []string{"serial", "binary", "drop-append", "drop-rename", "empty", "overwrite", "compress"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			parent := t.TempDir()
			path := filepath.Join(parent, "测试 ' name; $file")
			data := make([]byte, 2*Batch+31)
			rand.Read(data)
			link := Link{Eval: eval}
			switch mode {
			case "empty":
				data = nil
			case "compress":
				data = bytes.Repeat([]byte("abcd"), 32768)
			case "binary":
				link.Pipe = shell
				data = bytes.Repeat(data, 39)
			case "overwrite":
				if e := os.WriteFile(path, []byte("old"), 0600); e != nil {
					t.Fatal(e)
				}
				if _, e := Start(ctx, link, "upload", path, 0, false); e == nil {
					t.Fatal("existing file not protected")
				}
			}
			writes, moves := 0, 0
			link.Eval = func(ctx context.Context, script string, d time.Duration) (string, error) {
				reply, e := eval(ctx, script, d)
				if strings.Contains(script, "SD_RC=") {
					writes++
					if mode == "drop-append" {
						return "", fail(502, "dropped reply")
					}
				}
				if strings.Contains(script, "SD_ERROR=promote") {
					moves++
					if mode == "drop-rename" {
						return "", fail(502, "dropped reply")
					}
				}
				return reply, e
			}
			upload, e := Start(ctx, link, "upload", path, int64(len(data)), mode == "overwrite")
			if e != nil {
				t.Fatal(e)
			}
			if len(data) > 0 && upload.Write(ctx, 1, []byte{2}, true) == nil {
				t.Fatal("wrong offset accepted")
			}
			for off := 0; off < len(data); off += upload.BatchSize {
				chunk := data[off:min(len(data), off+upload.BatchSize)]
				if e = upload.Write(ctx, int64(off), chunk, true); e != nil {
					t.Fatal(e)
				}
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(data))
			if e = upload.Finish(ctx, digest); e != nil {
				t.Fatal(e)
			}
			if moves != 1 || mode == "drop-append" && writes != 3 || upload.SHA256 != digest {
				t.Fatal("bad receipt or duplicate write", moves, writes)
			}
			saved, e := os.ReadFile(path)
			if e != nil || !bytes.Equal(saved, data) {
				t.Fatal("wrong output")
			}
			entries, e := os.ReadDir(parent)
			if e != nil || len(entries) != 1 {
				t.Fatal("staging residue")
			}
			fetch, e := Start(ctx, link, "download", path, -1, false)
			if e != nil {
				t.Fatal(e)
			}
			var got []byte
			for fetch.Offset < fetch.Size {
				block, e := fetch.Read(ctx, fetch.Offset)
				if e != nil {
					t.Fatal(e)
				}
				got = append(got, block...)
			}
			if e = fetch.Finish(ctx, ""); e != nil || !bytes.Equal(data, got) {
				t.Fatal("bad download", e)
			}
		})
	}
}
func TestTransferOwnership(t *testing.T) {
	transferfixture.LinuxTools(t)
	ctx := t.Context()
	for _, invalid := range []string{"relative", "/tmp/\n", "/", "/test/..", "/test/."} {
		if _, e := Start(ctx, Link{Eval: eval}, "upload", invalid, 0, false); e == nil {
			t.Fatal("accepted", invalid)
		}
	}
	path := filepath.Join(t.TempDir(), ".owner")
	a, e := Start(ctx, Link{Eval: eval}, "upload", path, 9, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(a.proof, []byte("replaced"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = a.Write(ctx, 0, []byte("payload"), false); e == nil {
		t.Fatal("cookie ignored")
	}
	if e = a.Abort(ctx); e == nil {
		t.Fatal("deleted a foreign stage")
	}
	if data, e := os.ReadFile(a.file); e != nil || len(data) != 0 {
		t.Fatal("foreign file changed")
	}
	b, e := Start(ctx, Link{Eval: eval}, "upload", path, 9, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.Abort(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(b.dir); !os.IsNotExist(e) {
		t.Fatal("orphan stage")
	}
}
func TestTransferChurnAndCorruptCompression(t *testing.T) {
	transferfixture.LinuxTools(t)
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "src")
	data := bytes.Repeat([]byte("a"), 2*Chunk)
	if e := os.WriteFile(path, data, 0600); e != nil {
		t.Fatal(e)
	}
	d, e := Start(ctx, Link{Eval: eval}, "download", path, -1, false)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = d.Read(ctx, 0); e != nil {
		t.Fatal(e)
	}
	d.link.Eval = func(context.Context, string, time.Duration) (string, error) {
		return "SD_DATA=" + base64.StdEncoding.EncodeToString(append(compressed(data[Chunk:]), 'x')), nil
	}
	if _, e = d.Read(ctx, Chunk); e == nil {
		t.Fatal("ignored extra gzip bytes")
	}
	d, e = Start(ctx, Link{Eval: eval}, "download", path, -1, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, bytes.Repeat([]byte("b"), 2*Chunk), 0600); e != nil {
		t.Fatal(e)
	}
	for d.Offset < d.Size {
		if _, e = d.Read(ctx, d.Offset); e != nil {
			t.Fatal(e)
		}
	}
	if e = d.Finish(ctx, ""); e == nil {
		t.Fatal("published changed file")
	}
}
func TestTransferInterruptedStream(t *testing.T) {
	transferfixture.LinuxTools(t)
	ctx, stop := context.WithCancel(t.Context())
	path := filepath.Join(t.TempDir(), "src")
	var closed atomic.Bool
	link := Link{Eval: eval, Pipe: func(ctx context.Context, _ string, in io.Reader, out io.Writer) error {
		defer closed.Store(true)
		_, e := io.Copy(out, in)
		return e
	}}
	a, e := Start(ctx, link, "upload", path, 1000, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Write(ctx, 0, []byte("one"), true); e != nil {
		t.Fatal(e)
	}
	stop()
	if e = a.Abort(t.Context()); e != nil || !closed.Load() {
		t.Fatal(e)
	}
}
