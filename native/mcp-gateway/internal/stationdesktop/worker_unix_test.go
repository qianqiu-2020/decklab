//go:build unix

package stationdesktop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDesktopOpenDeadline(t *testing.T) {
	// A worker may still be waiting for the first frame when the station's
	// own connection deadline expires. It cannot send a final diagnosis then.
	for _, tc := range []struct {
		name, action, code string
	}{
		{"waiting", "read -r another", "desktop-connection-timeout"},
		{"cancelled", "read -r another", "desktop-connection-failed"},
		{"early exit", "exit 1", "desktop-connection-failed"},
		{"native reply", `echo '{"type":"reply","id":1,"ok":false,"error_details":{"stage":"authentication","code":"desktop-authentication-failed"}}'`, "desktop-authentication-failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := filepath.Join(t.TempDir(), "worker")
			script := "#!/bin/sh\nread -r config || exit 1\n" + tc.action + "\n"
			if err := os.WriteFile(worker, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			timeout := 5 * time.Second
			if tc.name == "waiting" {
				timeout = 150 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			if tc.name == "cancelled" {
				cancel()
			}
			w, detail, err := Open(ctx, worker, Object{"provider": "rdp", "secret_url": "rdp+ntlm-password://demo:demo@example.test:3390"})
			if w != nil || !errors.Is(err, ErrWorker) || detail["code"] != tc.code || detail["endpoint"] != "example.test:3390" {
				t.Fatalf("worker=%t error=%v code=%v", w != nil, err, detail["code"])
			}
			b, _ := json.Marshal(detail)
			if strings.Contains(string(b), "demo") {
				t.Fatal("desktop credentials in failure details")
			}
		})
	}
}
