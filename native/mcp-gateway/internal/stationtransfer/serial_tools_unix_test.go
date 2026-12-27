//go:build decklab_registry_slice && (linux || darwin)

package stationtransfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/transferfixture"
)

const stageTools = "mkdir rm rmdir ln mv "

// Invoked via absolute path with only the listed helpers in PATH. Ordinary
// /bin/sh exercises POSIX printf/od. Bash and BusyBox also support byte read.
func limitedShell(t *testing.T, shell, helpers string) Link {
	t.Helper()
	transferfixture.LinuxTools(t)
	bin := t.TempDir()
	for _, name := range strings.Fields(helpers) {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	return Link{Eval: func(ctx context.Context, script string, timeout time.Duration) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, shell, "-c", script)
		cmd.Dir, cmd.Env = bin, []string{"LC_ALL=C", "PATH=" + bin}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}}
}

func TestSerialToolPreflight(t *testing.T) {
	for _, tc := range []struct {
		missing, want string
		overwrite     bool
	}{
		{"wc", "wc -c", false},
		{"mkdir", "mkdir", false},
		{"ln", "ln", false},
		{"mv", "mv", true},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			dir := t.TempDir()
			helpers := strings.Replace(stageTools+"wc od tr", tc.missing+" ", "", 1)
			link := limitedShell(t, "/bin/sh", helpers)
			file, err := Start(t.Context(), link, "upload", filepath.Join(dir, "test"), 5, tc.overwrite)
			if file != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatal("expected an actionable preflight failure without a cleanup handle", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatal("preflight left staging files", entries, err)
			}
		})
	}
}

func TestSerialFallbackIntegrity(t *testing.T) {
	for _, mode := range []string{"replaced-marker", "same-size-change", "lost-write", "lost-publish", "cancel-readback", "empty"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			link := limitedShell(t, "/bin/sh", stageTools+"wc od tr")
			parent := t.TempDir()
			path := filepath.Join(parent, "test")
			body := []byte("\x00\r\n\xff'$HOME")
			if mode == "empty" {
				body = nil
			}
			writes, publishes := 0, 0
			run := link.Eval
			link.Eval = func(ctx context.Context, script string, wait time.Duration) (string, error) {
				out, err := run(ctx, script, wait)
				switch {
				case strings.Contains(script, "SD_RC="):
					writes++
					if mode == "lost-write" {
						return "", fail(502, "reply lost")
					}
				case strings.Contains(script, "SD_ERROR=promote"):
					publishes++
					if mode == "lost-publish" {
						return "", fail(502, "reply lost")
					}
				case strings.Contains(script, "SD_DATA=") && mode == "cancel-readback":
					stop()
				}
				return out, err
			}
			up, err := Start(ctx, link, "upload", path, int64(len(body)), false)
			if err != nil {
				t.Fatal(err)
			}
			if len(body) > 0 {
				if err = up.Write(ctx, 0, body, false); err != nil || writes != 1 {
					t.Fatal(err, writes)
				}
			}
			switch mode {
			case "replaced-marker":
				if err = os.WriteFile(up.proof, []byte(up.cookie+"\nextra"), 0600); err != nil {
					t.Fatal(err)
				}
			case "same-size-change":
				if err = os.WriteFile(up.file, bytes.Repeat([]byte{'X'}, len(body)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = up.Finish(ctx, fmt.Sprintf("%x", sha256.Sum256(body)))
			data, readErr := os.ReadFile(path)
			if mode == "lost-write" || mode == "lost-publish" || mode == "empty" {
				if err != nil || readErr != nil || publishes != 1 || !bytes.Equal(data, body) {
					t.Fatal("missing or replayed promotion", err, readErr, publishes)
				}
				return
			}
			if err == nil || !os.IsNotExist(readErr) || publishes != 0 {
				t.Fatal("unexpected promotion")
			}
			err = up.Abort(t.Context())
			if mode == "replaced-marker" {
				if _, e := os.Stat(up.file); err == nil || e != nil {
					t.Fatal("removed an unowned stage")
				}
			} else if entries, e := os.ReadDir(parent); err != nil || e != nil || len(entries) != 0 {
				t.Fatal("staging residue", err, e)
			}
		})
	}
}
