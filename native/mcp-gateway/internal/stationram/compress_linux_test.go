package stationram

import (
	"bytes"
	"context"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRootCompression(t *testing.T) {
	codec := findTool("/usr/bin:/bin", "gzip")
	if codec == "" {
		t.Skip("requires the Linux gzip tool")
	}
	// Use the system gzip for valid output even on hosts without pigz.
	const parallel = `[ "$#" = 4 ] && [ "$1" = -p ] && [ "$2" = 4 ] && [ "$3" = -1nc ] || exit 7
exec ./codec "$3" "$4"`
	const serial = `[ "$#" = 2 ] && [ "$1" = -1nc ] || exit 7
exec ./codec "$@"`
	const fail = "printf 'incomplete gzip stream'; exit 1"
	for _, tc := range []struct {
		name, pigz, gzip, calls, want string
	}{
		{"parallel", parallel, serial, "pigz", "pigz"},
		{"unavailable", "", serial, "gzip", "gzip"},
		{"partial", fail, serial, "pigz gzip", "gzip"},
		{"invalid_success", "printf short", serial, "pigz gzip", "gzip"},
		{"wrong_contents", "printf wrong | ./codec -1nc", serial, "pigz gzip", "gzip"},
		{"both_failed", fail, fail, "pigz gzip", ""},
		{"bad_fallback", "", "exit 0", "gzip", ""},
		{"limit", fail, serial, "pigz", ""},
		{"cancelled", parallel, serial, "", ""},
		{"deadline", "exec /bin/sleep 30", serial, "pigz", ""},
		{"existing", parallel, serial, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := builder{ctx: t.Context(), dir: t.TempDir()}
			b.toolPath = b.dir
			t.Setenv("PIGZ", "--invalid")
			t.Setenv("GZIP", "--invalid")
			if err := os.Symlink(codec, b.p("codec")); err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{"pigz": tc.pigz, "gzip": tc.gzip} {
				if body == "" {
					continue
				}
				script := "#!/bin/sh\necho " + name + " >> calls\n" + body + "\n"
				if err := os.WriteFile(b.p(name), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			raw := []byte("right")
			root, output := b.p("rootfs.ext4"), b.p("rootfs.gz")
			if err := os.WriteFile(root, raw, 0600); err != nil {
				t.Fatal(err)
			}
			limit := int64(1 << 20)
			switch tc.name {
			case "limit":
				limit = 4
			case "cancelled":
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				b.ctx = ctx
			case "deadline":
				ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
				defer cancel()
				b.ctx = ctx
			case "existing":
				if err := os.WriteFile(output, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := b.compressRoot(root, int64(len(raw)), crc32.ChecksumIEEE(raw), limit)
			calls, _ := os.ReadFile(b.p("calls"))
			if strings.Join(strings.Fields(string(calls)), " ") != tc.calls {
				t.Fatalf("ran %q, want %q (err %v)", calls, tc.calls, err)
			}
			data, readErr := os.ReadFile(output)
			if tc.want == "" {
				if err == nil || b.ctx.Err() != nil && !errors.Is(err, b.ctx.Err()) {
					t.Fatalf("unexpected error %v", err)
				}
				if tc.name == "existing" {
					if string(data) != "keep" {
						t.Fatal("changed preexisting output")
					}
				} else if !os.IsNotExist(readErr) {
					t.Fatal("kept partial output")
				}
				return
			}
			if err != nil || got != tc.want || readErr != nil {
				t.Fatal(got, err, readErr)
			}
			decoded, err := gunzip(data, limit)
			if err != nil || !bytes.Equal(decoded, raw) {
				t.Fatal("wrong root filesystem", err)
			}
		})
	}
}

func TestRootCompressionWriteError(t *testing.T) {
	b := builder{ctx: t.Context(), dir: t.TempDir()}
	b.toolPath = b.dir
	if err := os.WriteFile(filepath.Join(b.dir, "pigz"), []byte("#!/bin/sh\necho x; exit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r, w := io.Pipe()
	r.Close()
	defer w.Close()
	if err := b.run(w, 128, "pigz"); !errors.Is(err, io.ErrClosedPipe) || errors.Is(err, errToolFailed) {
		t.Fatalf("write failure hidden by child exit: %v", err)
	}
}
