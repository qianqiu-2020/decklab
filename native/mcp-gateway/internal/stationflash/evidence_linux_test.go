package stationflash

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

func TestExecutorEvidenceReceipts(t *testing.T) {
	for action, code := range map[string]string{"ok": "", "diagnostic": "loader-fsbl-timeout", "exit": "host-process-exit", "empty": "host-process-no-result"} {
		t.Run(action, func(t *testing.T) {
			base := t.TempDir()
			path := filepath.Join(base, "fixture")
			marker := path + ".count"
			script := "#!/bin/sh\n" + `echo 1 >> "$0.count"
echo '{"event":"phase","phase":"checking-layout","message":"PRIVATE"}'
echo '{"event":"command","command":"oem token=PRIVATE","status":"issuing","extra":"PRIVATE"}'
case "$1" in
    diagnostic) echo '{"event":"error","code":"loader-fsbl-timeout","message":"RAM FSBL did not reach its download stage PRIVATE"}';exit 1 ;;
    empty) exit 0 ;;
esac
echo '{"event":"result","result":{"ok":true}}'
if test "$1" = exit;then exit 3;fi
`
			if e := os.WriteFile(path, []byte(script), 0700); e != nil {
				t.Fatal(e)
			}
			ctx := WithEvidence(t.Context(), "test")
			req := Document{"artifact": Document{"sha256": strings.Repeat("a", 64)}, "loader": Document{"fsbl": Document{"sha256": strings.Repeat("b", 64)}, "uboot": Document{"sha256": "PRIVATE"}}, "device": Document{"port_path": []int{2, 3, 5}, "usb_address": 12, "vendor_id": 17, "product_id": 65536}, "skip_usb3": true}
			var events []Document
			_, err := Executor(path, base)(ctx, action, req, func(d Document) error { events = append(events, d); return nil })
			if (err == nil) != (code == "") || err != nil && strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("unexpected failure")
			}
			if b, e := os.ReadFile(marker); e != nil || string(b) != "1\n" {
				t.Fatal("executor must run exactly once")
			}
			if len(events) != 4 {
				t.Fatal("invalid event count", len(events))
			}
			start, end := events[0], events[3]
			if start["event"] != "executor-start" || start["decklab_version"] != "test" || start["executor_sha256"] != checksum([]byte(script)) || start["usb_port"] != "2-3.5" || start["vendor_id"] != int64(17) || start["usb_address"] != int64(12) || start["product_id"] != nil || start["image_sha256"] == nil || start["fsbl_sha256"] == nil || start["uboot_sha256"] != nil || start["usb_speed_policy"] == nil {
				t.Fatal("invalid identity")
			}
			if events[1]["received_ms"] != nil || events[2]["redacted"] != true || events[2]["phase"] != "checking-layout" {
				t.Fatal("invalid phase or sensitive command")
			}
			for _, d := range []Document{start, events[2], end} {
				if len(str(d, "invocation")) != 12 || d["invocation"] != start["invocation"] || d["operation"] != action || count64(d["received_ms"]) < 1 || count64(d["elapsed_ms"]) < 0 {
					t.Fatal("invalid invocation")
				}
			}
			if b, e := json.Marshal(events); e != nil || strings.Contains(string(b), "PRIVATE") || strings.Contains(string(b), base) {
				t.Fatal("raw data leaked")
			}
			if code == "" {
				if end["event"] != "executor-end" || end["status"] != "completed" {
					t.Fatal("missing completion")
				}
			} else if end["event"] != "executor-error" || end["code"] != code {
				t.Fatal("missing error", end["code"])
			}
			if action == "diagnostic" && (len(str(end, "diagnostic_id")) != 12 || end["boundary"] != "waiting-for-fsbl-usb" || !strings.Contains(err.Error(), str(end, "diagnostic_id"))) {
				t.Fatal("diagnostic correlation")
			}
			if action == "exit" && end["exit_status"] != 3 {
				t.Fatal("missing exit status")
			}
		})
	}
}

func TestExecutorPreparedLoaderDigests(t *testing.T) {
	stage := func(c string) Document {
		return Document{"kind": "stage", "sha256": strings.Repeat(c, 64), "path": "/private/path"}
	}
	next := Document{"kind": "continue"}
	steps := []any{stage("a"), next, stage("b"), next}
	request := Document{"profile": Document{"prepare": steps}}
	start := executorEvidence("", "test", "prepare", request)
	if start["fsbl_sha256"] != strings.Repeat("a", 64) || start["uboot_sha256"] != strings.Repeat("b", 64) {
		t.Fatal("missing loader digests")
	}
	if data, _ := json.Marshal(start); strings.Contains(string(data), "private") {
		t.Fatal("leaked loader path")
	}
	if executorEvidence("", "test", "stream-flash", request)["uboot_sha256"] != nil {
		t.Fatal("attributed a loader upload to a later task")
	}
	steps[1] = stage("c")
	if executorEvidence("", "test", "prepare", request)["uboot_sha256"] != nil {
		t.Fatal("attributed an arbitrary stage sequence to the installed loader")
	}
}

func TestStreamDownloadFailureEvidence(t *testing.T) {
	for _, test := range []struct{ last, reason, want string }{
		{"DATA", "download failed; not retried: USB write: libusb_bulk_transfer write failed: -1", "usb-bulk-write"},
		{"DATA", "unavailable", "fastboot-download-unconfirmed"},
		{"OKAY", "unavailable", ""},
		{"FAIL", "unavailable", ""},
		{"command-limit", "unavailable", ""},
	} {
		t.Run(test.last, func(t *testing.T) {
			ctx := WithEvidence(t.Context(), "test")
			var end Document
			failure := &Failure{Code: "protocol-failed"}
			failure.diagnostic("stream-flash", "PRIVATE "+test.reason)
			_, err := recorded(ctx, "", "stream-flash", nil, func(d Document) error {
				end = d
				return nil
			}, func(emit EventSink) (Document, error) {
				statuses := []string{"issuing", "DATA"}
				if test.last != "DATA" {
					statuses = append(statuses, test.last)
				}
				for _, status := range statuses {
					ev := Document{"event": "command", "command": "download:08000000", "status": status}
					if status == "command-limit" {
						ev = Document{"event": status}
					}
					if e := emit(ev); e != nil {
						t.Fatal(e)
					}
				}
				if e := emit(Document{"event": "progress", "phase": "streaming-image", "done": 44, "total": 300}); e != nil {
					t.Fatal(e)
				}
				return nil, failure
			})
			data, _ := json.Marshal(end)
			if err != failure || end["event"] != "executor-error" || end["code"] != failure.Code ||
				len(str(end, "diagnostic_id")) != 12 || str(end, "boundary") != test.want || strings.Contains(string(data), "PRIVATE") {
				t.Fatalf("wrong failure receipt %s", data)
			}
		})
	}
}

func TestExecutorEvidenceUSBNotice(t *testing.T) {
	packet := "ACTION=remove\x00SUBSYSTEM=usb\x00DEVTYPE=usb_device\x00DEVPATH=/devices/PRIVATE/1-3.2\x00PRODUCT=1234/456/01\x00DEVNUM=17"
	ports := []string{"1-3.2", "2-3.2"}
	d := usbNotice([]byte(packet), ports)
	if len(d) != 6 || d["status"] != "remove" || d["usb_port"] != "1-3.2" || d["vendor_id"] != int64(0x1234) || d["product_id"] != int64(0x456) || d["usb_address"] != int64(17) {
		t.Fatal("bad USB notice")
	}
	for _, field := range []string{"ACTION=remove", "DEVTYPE=usb_device", "SUBSYSTEM=usb", "1-3.2"} {
		if usbNotice([]byte(strings.ReplaceAll(packet, field, "other")), ports) != nil {
			t.Fatal("unexpected USB notice")
		}
	}
}

func TestExecutorEvidenceJournalFailure(t *testing.T) {
	ctx := WithEvidence(context.Background(), "test")
	denied := errors.New("unavailable")
	calls := 0
	run := func(EventSink) (Document, error) {
		calls++
		return Document{"ok": true, "write_result": "completed"}, nil
	}
	_, err := recorded(ctx, "", "execute", nil, func(Document) error { return denied }, run)
	if !errors.Is(err, denied) || calls != 0 {
		t.Fatal("started despite journal failure")
	}
	_, err = recorded(ctx, "", "execute", nil, func(d Document) error {
		if d["event"] == "executor-end" {
			return denied
		}
		return nil
	}, run)
	var failure *Failure
	if !errors.As(err, &failure) || calls != 1 || failure.Outcome["write_result"] != "completed" {
		t.Fatal("lost write receipt")
	}
}

func TestExecutorEvidenceSilentLoader(t *testing.T) {
	notice := make(chan struct{})
	count := 0
	m := usbMonitor{drain: func(record EventSink) error {
		if count == 0 {
			return record(Document{"event": "host-usb"})
		}
		return nil
	}}
	emit, finish := m.watch(func(d Document) error {
		count++
		if d["event"] == "host-usb" {
			close(notice)
		}
		return nil
	})
	select {
	case <-notice:
	case <-time.After(3 * time.Second):
		finish()
		t.Fatal("USB notices need live delivery while loader is quiet")
	}
	if emit(Document{"event": "phase"}) != nil || finish() != nil || count != 2 {
		t.Fatal("lost or duplicate events")
	}
}

func TestExecutorEvidenceVerification(t *testing.T) {
	ctx := t.Context()
	q := Document{"plan": Document{"verify": "required"}}
	r := Document{"ok": true, "write_result": "completed", "verify_result": "skipped"}
	if executorConfirmed(ctx, "execute", q, r) {
		t.Fatal("unrequested skip marked successful")
	}
	var v Verification
	if err := v.Request(); err != nil || !executorConfirmed(v.Context(ctx), "execute", q, r) {
		t.Fatal("confirmed skip missing")
	}
	r["verify_result"] = "unavailable"
	if executorConfirmed(ctx, "execute", q, r) {
		t.Fatal("missing readback marked successful")
	}
	r["verify_result"] = "verified"
	if !executorConfirmed(ctx, "execute", q, r) {
		t.Fatal("verified result missing")
	}
}

func TestExecutorEvidenceProtocolSanitization(t *testing.T) {
	for _, cmd := range []string{"oem private_key=PRIVATE", "oem token_value=PRIVATE", "oem https://example.test/PRIVATE", "oem bearer PRIVATE"} {
		d, e := publicProtocol(Document{"event": "command", "status": "issuing", "command": cmd})
		if e != nil || d["redacted"] != true || d["command"] != nil {
			t.Fatal("sensitive wire command became public")
		}
	}
	wire := Document{"event": "command", "status": "OKAY", "command": "getvar:product", "message": "PRIVATE", "invocation": "spoofed", "source_path": "/PRIVATE"}
	d, e := publicProtocol(wire)
	if e != nil || d["command"] != wire["command"] || len(d) != 3 {
		t.Fatal("unexpected audit fields")
	}
	if _, e = publicProtocol(Document{"event": "phase", "phase": "/PRIVATE"}); e == nil {
		t.Fatal("accepted a path instead of an identifier")
	}
	if _, e = publicProtocol(Document{"event": "usb-link", "usb_link_speed": 7}); e == nil {
		t.Fatal("invalid USB link speed")
	}
	if _, e = publicProtocol(Document{"event": "progress", "done": 2, "total": 1}); e == nil {
		t.Fatal("invalid counter")
	}
}
