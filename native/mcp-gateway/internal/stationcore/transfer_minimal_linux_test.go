//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// This models a Linux shell with only byte-at-a-time reads. Apple's Bash
// 3.2 sign-extends high bytes when formatting them as hexadecimal.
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
