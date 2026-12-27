//go:build decklab_registry_slice

package stationtransfer

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The byte-read cases need Linux Bash or ash printf behavior.
func TestSerialToolCombinations(t *testing.T) {
	for _, tc := range []struct {
		name, tools, reader string
		octal, local        bool
	}{
		{"octal-board-hash", "wc od tr sha256sum", "od", true, false},
		{"base64-local-hash", "wc base64 tr dd", "base64", false, true},
		{"octal-od", "wc od tr", "od", true, true},
		{"octal-hexdump", "wc hexdump", "hex", true, true},
		{"octal-byte-read", "wc", "ash", true, true},
		{"octal-dd", "wc dd gzip", "ash-dd", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.reader == "hex" {
				if _, err := exec.LookPath("hexdump"); err != nil {
					t.Skip("hexdump not installed")
				}
			}
			shell := "/bin/sh"
			if strings.HasPrefix(tc.reader, "ash") {
				shell = "/bin/bash"
			}
			link := limitedShell(t, shell, stageTools+tc.tools)
			path := filepath.Join(t.TempDir(), "path ' $() 测试")
			ctx := t.Context()
			body := make([]byte, Chunk+17)
			for i := range body {
				body[i] = byte(i)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(body))
			up, err := Start(ctx, link, "upload", path, int64(len(body)), false)
			if err != nil || up.serial.octal != tc.octal || up.serial.hostHash != tc.local {
				t.Fatalf("upload negotiation failed: %v", err)
			}
			for off := 0; off < len(body); off += up.BatchSize {
				if err = up.Write(ctx, int64(off), body[off:min(off+up.BatchSize, len(body))], true); err != nil {
					t.Fatal(err)
				}
			}
			if err = up.Finish(ctx, digest); err != nil {
				t.Fatal(err)
			}
			down, err := Start(ctx, link, "download", path, 0, false)
			if err != nil || down.serial.reader != tc.reader || down.SHA256 != digest {
				t.Fatalf("download negotiation failed: %v", err)
			}
			var result []byte
			for down.Offset < down.Size {
				data, err := down.Read(ctx, down.Offset)
				if err != nil {
					t.Fatal(err)
				}
				result = append(result, data...)
			}
			if err = down.Finish(ctx, digest); err != nil || !bytes.Equal(body, result) {
				t.Fatalf("binary round trip: %v", err)
			}
		})
	}
}
