//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
)

// Exercise the collector HTTP boundary, USB identity, native dialogue and
// lease checks together. Only the board and pixel worker are simulated.
type setupChannel struct {
	*desktopRecoveryChannel
	value  string
	writes atomic.Int32
}

func (c *setupChannel) Run(ctx context.Context, cmd string, in io.Reader, out, stderr io.Writer) (int, error) {
	if cmd == "sh -s" {
		return c.desktopRecoveryChannel.Run(ctx, cmd, in, out, stderr)
	}
	invalid := fmt.Errorf("unexpected setup dialogue")
	if strings.Contains(cmd, c.value) || strings.Contains(cmd, "sample_user") || !strings.Contains(cmd, "python3 -I -c") || stderr != io.Discard {
		return 1, invalid
	}
	var first []string
	dec, enc := json.NewDecoder(in), json.NewEncoder(out)
	if dec.Decode(&first) != nil || len(first) != 5 || first[1] != "sample_user" || first[4] != sampleBoot {
		return 1, invalid
	}
	binding := strings.Repeat("c", 64)
	if first[0] != "prepare" && first[2] != binding {
		return 1, invalid
	}
	result := object{"status": "ready"}
	event := func(name string, expected any) bool {
		var v any
		return enc.Encode(object{"event": name, "binding": binding}) == nil && dec.Decode(&v) == nil && v == expected
	}
	switch first[0] {
	case "prepare":
		var screen struct{ Width, Height int }
		if enc.Encode(object{"event": "visible"}) != nil || dec.Decode(&screen) != nil || screen.Width != 1280 || screen.Height != 800 {
			return 1, invalid
		}
	case "submit", "finish":
		result = object{"status": "created", "uid": "1001", "account_confirmed": true, "administrator_confirmed": true}
		if first[0] == "submit" {
			if !event("password", c.value) || !event("commit", true) {
				return 1, invalid
			}
			c.writes.Add(1)
		} else {
			if first[3] != "1001" || !event("start", true) || !event("logout", true) {
				return 1, invalid
			}
			result["status"], result["wizard_closed"], result["session_state"] = "finished", true, "empty"
		}
	default:
		return 1, invalid
	}
	return 0, enc.Encode(object{"event": "done", "binding": binding, "result": result})
}

func TestInitialUserReservedRoute(t *testing.T) {
	for _, variant := range []string{"complete", "reboot", "usb-changed", "transport", "adb-unavailable"} {
		t.Run(variant, func(t *testing.T) {
			f, probe, base := desktopUSBFixture(t, "initial")
			ch := &setupChannel{desktopRecoveryChannel: probe, value: "fixture-" + strings.Repeat("s", 20)}
			f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return ch, nil }
			frame := image.NewGray(image.Rect(0, 0, 1280, 800))
			draw.Draw(frame, image.Rect(128, 16, 1152, 784), image.White, image.Point{}, draw.Src)
			draw.Draw(frame, image.Rect(592, 54, 680, 65), image.Black, image.Point{}, draw.Src)
			var raw bytes.Buffer
			if err := png.Encode(&raw, frame); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\n" + `IFS= read -r hello || exit 1
case "$hello" in *'"usb_rdp_endpoint":"8"'*) ;; *) exit 1 ;; esac
printf '%s\n' '{"type":"reply","id":1,"ok":true,"capabilities":{}}'
IFS= read -r first || exit 1
case "$first" in *'"action":"screenshot"'*) ;; *) exit 1 ;; esac
printf '%s\n' '{"type":"reply","id":2,"ok":true,"png_base64":"` + base64.StdEncoding.EncodeToString(raw.Bytes()) + `"}'
while IFS= read -r line;do :;done
`
			worker := filepath.Join(t.TempDir(), "worker")
			if err := os.WriteFile(worker, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			f.s.config.DesktopWorkerResolver = func() string { return worker }
			const actor = "shared-agent/1234567890abcdef"
			run := strings.Repeat("b", 32)
			owner := reservedRunCaller(t, f, actor, true, run)
			linked := reservedRunCaller(t, f, actor, false, run)
			plain := visualDesktopCaller(t, f, actor, true)
			delete(base, "client_id")
			base["actor"], base["sid"] = actor, "desktop-reserved-"+strings.Repeat("a", 32)
			lease := object{"actor": actor, "scope": "board", "serial": f.a.serial(), "connection_id": f.a.id}
			lease["execution_lease"] = f.call(t, "input-claim", lease, 200)["execution_lease"]
			base["execution_lease"] = lease["execution_lease"]
			open := maps.Clone(base)
			open["initial_setup"], open["auto_usb"], open["initial_run_id"] = true, true, run
			plain("open", open, 403)
			linked("open", open, 403)
			owner("open", open, 200)
			plain("frame", base, 403)
			plain("input", base, 403)
			d := maps.Clone(base)
			d["run_id"], d["boot_id"], d["phase"], d["username"] = run, sampleBoot, "prepare", "sample_user"
			plain("initial-user", d, 409)
			d["secret"] = ch.value
			linked("initial-user", d, 409)
			delete(d, "secret")
			if out := linked("initial-user", d, 200); out["status"] != "ready" || out["operation_idle"] != true {
				t.Fatal("missing ready receipt")
			}
			delete(d, "username")
			d["phase"], d["secret"] = "submit", ch.value
			if variant == "complete" {
				if out := linked("initial-user", d, 200); out["status"] != "created" || out["account_confirmed"] != true || ch.writes.Load() != 1 {
					t.Fatal("missing submission")
				}
				delete(d, "secret")
				d["phase"] = "finish"
				if out := linked("initial-user", d, 200); out["status"] != "finished" || out["session_state"] != "empty" {
					t.Fatal("not finished")
				}
				linked("initial-user", d, 502)
			} else {
				switch variant {
				case "reboot":
					probe.mode = "reboot"
				case "usb-changed":
					probe.mode = "changed"
				case "transport":
					f.s.config.ADB.Listing = func(context.Context) (string, error) { return "a device usb:2-3 transport_id:9\n", nil }
				case "adb-unavailable":
					f.s.config.ADB = nil
				}
				linked("initial-user", d, 409)
				if ch.writes.Load() != 0 {
					t.Fatal("submitted after identity changed")
				}
			}
			plain("close", base, 200)
			f.call(t, "input-release", lease, 200)
			if f.a.input.owner() != nil || f.s.desktops.get(f.a.serial()) != nil {
				t.Fatal("private desktop not released")
			}
		})
	}
}
