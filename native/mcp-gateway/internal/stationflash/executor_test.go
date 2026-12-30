package stationflash

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Both child processes inherit stdout. The reader cannot see EOF while
// either is alive, even if the root worker has already been reaped.
func TestExecutorCancelProcessTree(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	worker := func(mode string) *exec.Cmd {
		return exec.Command(exe, "-test.run=^TestExecutorCancelProcessTree$", "--", mode)
	}
	if i := slices.Index(os.Args, "--"); i >= 0 && len(os.Args) == i+2 {
		switch os.Args[i+1] {
		case "worker":
			child := worker("descendant")
			child.Stdout = os.Stdout
			if child.Run() != nil {
				os.Exit(1)
			}
			os.Exit(0)
		case "descendant":
			fmt.Println("ready")
			time.Sleep(10 * time.Second)
			os.Exit(1)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var stopped time.Time
	var drained bool
	_, err = runProgram(ctx, worker("worker"), func(r io.Reader) (Document, error) {
		lines := bufio.NewScanner(r)
		if !lines.Scan() || lines.Text() != "ready" {
			return nil, errors.New("descendant not started")
		}
		stopped = time.Now()
		cancel()
		drained = !lines.Scan() && lines.Err() == nil
		return nil, lines.Err()
	})
	if stopped.IsZero() || !drained || time.Since(stopped) > 3*time.Second {
		t.Fatalf("cancellation did not drain the whole process tree: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		// A Linux container without a reaper can leave the orphan as
		// a zombie. In that case the resource must stay reserved.
		var failure *Failure
		if runtime.GOOS != "linux" || !errors.As(err, &failure) || !failure.CleanupUnknown {
			t.Fatalf("unconfirmed stop: %v", err)
		}
	}
}

func TestFlashExecutorRejectsBadStreams(t *testing.T) {
	result := `{"event":"result","result":{}}` + "\n"
	for name, raw := range map[string]string{
		"none": "", "malformed": "{", "unknown": "{\"event\":\"ok\"}\n" + result,
		"duplicate_key":    `{"event":"result","result":{},"result":{}}`,
		"missing_object":   `{"event":"result","result":true}`,
		"large":            strings.Repeat(" ", 256<<10) + result,
		"duplicate_result": result + result,
		"after":            result + `{"event":"phase"}`,
		"secret":           `{"event":"result","result":{"more":[{"client-Secret":"example"}]}}`,
		"invalid_sequence": `{"event":"sequence-step"}` + "\n" + result,
		"bad_encoding":     "\xff" + result,
		"host_text":        `{"event":"error","code":"bad","diagnostic":"PRIVATE"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, e := readEvents(strings.NewReader(raw), "discover", nil); got != nil || e == nil || strings.Contains(e.Error(), "PRIVATE") {
				t.Fatalf("%v %v", got, e)
			}
		})
	}
}

func TestLoaderIdentityDiagnostic(t *testing.T) {
	const relocated = `relocated RAM loader reports another board: "PRIVATE-SERIAL"`
	for _, tc := range []struct {
		op, code, message string
		classified        bool
	}{
		{"prepare", "flash-operation-failed", relocated, true},
		{"prepare", "flash-operation-failed", `relocated RAM loader reports another board: ""`, true},
		{"prepare", "target-changed", "target identity check failed for eeprom-serial", true},
		{"prepare", "layout-unavailable", "target identity unavailable for eeprom-serial", true},
		{"execute", "flash-operation-failed", relocated, false},
		{"prepare", "protocol-failed", relocated, false},
		{"prepare", "flash-operation-failed", "USB error: " + relocated, false},
		{"prepare", "flash-operation-failed", relocated + " trailing-data", false},
		{"prepare", "target-changed", "target identity check failed for version-IC", false},
		{"prepare", "layout-unavailable", "target layout unavailable", false},
	} {
		raw := fmt.Sprintf(`{"event":"error","code":"%s","message":%q}`, tc.code, tc.message)
		_, err := readEvents(strings.NewReader(raw), tc.op, nil)
		var f *Failure
		want := "flashing executor reported failure"
		if tc.classified {
			want = "临时加载器未能确认原板号。请核对板卡和刷机线，重新进入下载模式后再检测。"
		}
		if !errors.As(err, &f) || f.Code != tc.code || len(f.DiagnosticID) != 12 ||
			f.Message != want+"（诊断 "+f.DiagnosticID+"）" || f.Outcome != nil {
			t.Errorf("%s/%s classified=%v: %v", tc.op, tc.code, tc.classified, err)
		}
	}
}

func TestLoaderUSBFailureDiagnostic(t *testing.T) {
	const first = "RAM FSBL did not reach its download stage: "
	const last = "RAM U-Boot did not start after the FSBL loaded it: "
	const timeout = "automatic loader discovery timed out at the original physical endpoint"
	const unchanged = "automatic loader did not change USB connection generation"
	const fallback = "flashing executor reported failure"
	for _, tc := range []struct{ op, code, cause, stage, want string }{
		{"prepare", "loader-fsbl-timeout", first + timeout, "waiting-for-fsbl-usb", "等待首段引导（SPL）通过 USB 就绪超时。"},
		{"prepare", "loader-fsbl-timeout", last + timeout, "waiting-for-uboot-usb", "等待临时 U-Boot 通过 USB 就绪超时。"},
		{"prepare", "loader-fsbl-timeout", first + unchanged, "waiting-for-fsbl-usb", "未观察到首段引导（SPL）切换后的新 USB 连接。"},
		{"prepare", "loader-fsbl-timeout", last + unchanged, "waiting-for-uboot-usb", "未观察到临时 U-Boot 切换后的新 USB 连接。"},
		{"prepare", "loader-fsbl-timeout", first + timeout + ": libusb_open failed: -3 (PRIVATE)", "waiting-for-fsbl-usb", "发现引导设备，但打开 USB 失败。请检查驱动和其他刷机工具的占用。"},
		{"prepare", "flash-operation-failed", "libusb_open returned success but handle is nil", "", "发现引导设备，但打开 USB 失败。请检查驱动和其他刷机工具的占用。"},
		{"prepare", "flash-operation-failed", "libusb_open failed: -12", "", "当前 USB 驱动不支持此操作。请检查下载设备的驱动。"},
		{"prepare", "flash-operation-failed", "automatic loader USB open after step 1: " + timeout + ": libusb_claim_interface(0) failed: -6", "waiting-for-fsbl-usb", "刷机 USB 接口正被占用。请检查其他刷机程序。"},
		{"prepare", "flash-operation-failed", "automatic loader USB open after step 3: " + timeout + ": libusb_get_config_descriptor failed: -4", "waiting-for-uboot-usb", "打开引导设备时 USB 已断开。请检查刷机线和供电。"},
		{"prepare", "flash-operation-failed", "automatic loader USB open after step 1: libusb_open failed: -12", "waiting-for-fsbl-usb", "当前 USB 驱动不支持此操作。请检查下载设备的驱动。"},
		{"prepare", "flash-operation-failed", "automatic loader USB open after step 2: libusb_open failed: -4", "", fallback},
		{"prepare", "flash-operation-failed", "libusb_claim_interface(PRIVATE) failed: -6", "", fallback},
		{"prepare", "flash-operation-failed", "libusb_open failed: -4 PRIVATE", "", fallback},
		{"execute", "flash-operation-failed", "automatic loader USB open after step 1: libusb_open failed: -4", "", fallback},
		{"eeprom-identity", "flash-operation-failed", "managed EEPROM loader required", "", "当前引导程序不支持读取板载身份。请让板卡重新进入 BootROM 下载模式。"},
		{"prepare", "loader-fsbl-timeout", "PRIVATE", "", fallback},
		{"prepare", "loader-fsbl-timeout", first + "PRIVATE", "waiting-for-fsbl-usb", fallback},
		{"prepare", "flash-operation-failed", "PRIVATE libusb_open failed: -12", "", fallback},
		{"prepare", "protocol-failed", first + timeout, "", fallback},
		{"execute", "loader-fsbl-timeout", first + timeout, "waiting-for-fsbl-usb", fallback},
		{"execute", "flash-operation-failed", "managed EEPROM loader required", "", fallback},
	} {
		raw := fmt.Sprintf(`{"event":"error","code":"%s","message":%q}`, tc.code, tc.cause)
		_, err := readEvents(strings.NewReader(raw), tc.op, nil)
		var f *Failure
		if !errors.As(err, &f) || f.Code != tc.code || f.boundary != tc.stage || len(f.DiagnosticID) != 12 ||
			f.Message != tc.want+"（诊断 "+f.DiagnosticID+"）" || f.Outcome != nil {
			t.Errorf("%s %s %q: %+v", tc.op, tc.code, tc.cause, err)
			continue
		}
		event := executionError(err)
		if event["code"] != tc.code || event["diagnostic_id"] != f.DiagnosticID || strings.Contains(fmt.Sprint(event), "PRIVATE") {
			t.Errorf("invalid event: %v", event)
		}
	}
}

func TestReadbackFailureDiagnostic(t *testing.T) {
	for _, tc := range []struct{ op, code, message string }{
		{"execute", "verify-failed", "回读校验未通过。请先核对原任务和目标介质，避免直接启动或重复刷写。"},
		{"media-execute", "verify-failed", "制卡回读校验未通过。请勿使用此介质启动或量产。"},
		{"execute", "protocol-failed", "flashing executor reported failure"},
		{"prepare-image", "verify-failed", "flashing executor reported failure"},
	} {
		raw := fmt.Sprintf(`{"event":"error","code":"%s","message":"readback digest mismatch /private-detail","result":{"write_result":"unknown","verify_result":"unavailable"}}`, tc.code)
		_, err := readEvents(strings.NewReader(raw), tc.op, nil)
		var f *Failure
		if !errors.As(err, &f) || f.Code != tc.code || len(f.DiagnosticID) != 12 ||
			f.Message != tc.message+"（诊断 "+f.DiagnosticID+"）" ||
			f.Outcome["verify_result"] != "unavailable" || f.Outcome["write_result"] != "unknown" {
			t.Errorf("%s %s: unexpected diagnostic or altered outcome: %v", tc.op, tc.code, err)
		}
	}
}

func TestStreamBufferDiagnostic(t *testing.T) {
	for _, op := range []string{"stream-flash", "prepare-image", "execute"} {
		var f Failure
		f.Code = "flash-operation-failed"
		f.diagnostic(op, "reading Fastboot download buffer: /private-detail")
		if (f.Code == "stream-buffer-unverified") != (op == "stream-flash") || strings.Contains(f.Message, "private-detail") || len(f.DiagnosticID) != 12 {
			t.Fatalf("unexpected %s diagnostic: %+v", op, f)
		}
	}
}

func TestFirmwarePreviewDiagnostic(t *testing.T) {
	const legacy = "legacy NOR recovery requires the complete layout and payload scope"
	for _, tc := range []struct{ operation, code, message, want string }{
		{"check-plan", "image-invalid", legacy, "nor-storage-unavailable"},
		{"check-plan", "layout-unavailable", "live target inspection failed: one physical NOR required", "nor-storage-unavailable"},
		{"check-plan", "layout-unavailable", "live target inspection failed: native MTD namespace differs from selected scope", "nor-storage-unavailable"},
		{"check-plan", "layout-unavailable", "live target inspection failed: unsupported physical NOR geometry", "nor-storage-unavailable"},
		{"check-plan", "flash-operation-failed", "cannot identify target for EC update: EC board model unavailable", "ec-target-unavailable"},
		{"check-plan", "image-invalid", legacy + " /private-detail", "image-invalid"},
		{"check-plan", "target-changed", legacy, "target-changed"},
		{"check-plan", "image-invalid", "invalid image file", "image-invalid"},
		{"image-plan", "image-invalid", legacy, "image-invalid"},
		{"execute", "image-invalid", legacy, "image-invalid"},
		{"stream-flash", "image-invalid", legacy, "image-invalid"},
	} {
		f := Failure{Code: tc.code, Message: "flashing executor reported failure"}
		f.diagnostic(tc.operation, tc.message)
		event := executionError(&f)
		if f.Code != tc.want || event["code"] != tc.want || len(f.DiagnosticID) != 12 ||
			event["diagnostic_id"] != f.DiagnosticID || !strings.Contains(f.Message, f.DiagnosticID) ||
			strings.Contains(f.Message, tc.message) || strings.Contains(fmt.Sprint(event), "private-detail") {
			t.Fatalf("unexpected firmware diagnostic for %+v: %+v", tc, f)
		}
	}
}

func TestMissingStreamLayoutDiagnostic(t *testing.T) {
	const missing = "package has no partition_universal.json"
	for _, tc := range []struct {
		op, code, message, want string
	}{
		{"stream-flash", "image-invalid", missing, "stream-layout-missing"},
		{"stream-flash", "image-invalid", "fast flashing stopped; the system disk may be partially written: " + missing, "stream-layout-missing"},
		{"stream-flash", "image-invalid", "fast flashing stopped; a selected medium may be partially written: " + missing, "stream-layout-missing"},
		{"stream-flash", "image-invalid", "unrecognized: " + missing, "image-invalid"},
		{"stream-flash", "image-invalid", "fast flashing stopped; the system disk may be partially written: package stores /private-detail before partition_universal.json; fast mode needs the partition table first, use the normal flashing path", "stream-layout-order"},
		{"prepare-image", "image-invalid", missing, "image-invalid"},
		{"stream-flash", "protocol-failed", missing, "protocol-failed"},
		{"stream-flash", "image-invalid", missing + " /private-detail", "image-invalid"},
		{"stream-flash", "image-invalid", "package has no other file", "image-invalid"},
	} {
		f := Failure{Code: tc.code}
		f.diagnostic(tc.op, tc.message)
		if f.Code != tc.want || strings.Contains(f.Message, "private-detail") || len(f.DiagnosticID) != 12 || len(f.Outcome) != 0 {
			t.Fatalf("unexpected diagnostic for %v: %+v", tc, f)
		}
	}
}

func TestImageCacheFailureRequiresKnownHostDiagnostic(t *testing.T) {
	const quota = "image expansion/cache budget exceeded"
	for _, tc := range []struct {
		op, code, message string
		match             bool
	}{
		{"prepare-image", "capacity-mismatch", quota, true},
		{"prepare-directory", "capacity-mismatch", "prepared image exceeds cache quota", true},
		{"stream-flash", "capacity-mismatch", quota, false},
		{"flash", "capacity-mismatch", quota, false},
		{"prepare-image", "image-invalid", quota, false},
		{"prepare-image", "capacity-mismatch", quota + " /PRIVATE", false},
		{"prepare-image", "capacity-mismatch", "target disk is too small", false},
	} {
		raw := `{"event":"error","code":"` + tc.code + `","message":"` + tc.message + `"}`
		_, err := readEvents(strings.NewReader(raw), tc.op, nil)
		var failure *Failure
		if !errors.As(err, &failure) || len(failure.DiagnosticID) != 12 || strings.Contains(err.Error(), tc.message) ||
			(failure.Code == "image-cache-quota") != tc.match || strings.Contains(err.Error(), "控制机") != tc.match {
			t.Fatalf("unexpected diagnostic for %+v: %+v", tc, failure)
		}
	}
}

func TestFlashExecutorRunsProtectedRequest(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("shell fixture")
	}
	for _, action := range []string{"ok", "bad_exit", "timeout", "silent_stall", "after", "report_error", "inherited_fd"} {
		t.Run(action, func(t *testing.T) {
			base := t.TempDir()
			script := filepath.Join(base, "executor")
			body := `#!/bin/sh
set -eu
test "$2" = --request
test "$(stat -c %a "$3")" = 600
test "$(cat "$3")" = '{"version":1}'
test -z "${TEST_FLASH_SECRET:-}"
echo '{"event":"phase","phase":"reading"}'
case "$1" in
    timeout|report_error) exec sleep 30 ;;
    silent_stall) exec 1>&- ; exec sleep 30 ;;
    inherited_fd) sleep 30 & ;;
esac
echo '{"event":"result","result":{"devices":[]}}'
case "$1" in
    bad_exit) exit 1 ;;
    after) echo '{"event":"phase"}' ;;
esac
`
			if runtime.GOOS == "darwin" {
				body = strings.Replace(body, "stat -c %a", "stat -f %Lp", 1)
			}
			if e := os.WriteFile(script, []byte(body), 0700); e != nil {
				t.Fatal(e)
			}
			t.Setenv("TEST_FLASH_SECRET", "redacted")
			run := Executor(script, base)
			timeout := 5 * time.Second
			if action == "timeout" || action == "silent_stall" {
				// The deadline includes launching sh, stat and cat. On a cold Mac
				// these can take longer than 150 ms before the first phase.
				timeout = time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			events := 0
			denied := errors.New("event save refused")
			started := time.Now()
			result, e := run(ctx, action, Document{"version": 1}, func(d Document) error {
				if d["phase"] != "reading" {
					t.Errorf("bad phase")
				}
				events++
				if action == "report_error" {
					return denied
				}
				return nil
			})
			if events != 1 || time.Since(started) > 3*time.Second {
				t.Fatalf("%d %v", events, e)
			}
			switch action {
			case "ok":
				if e != nil || result["devices"] == nil {
					t.Fatal(e)
				}
			case "inherited_fd":
				var f *Failure
				if e != nil && (!errors.As(e, &f) || !f.CleanupUnknown) {
					t.Fatal(e)
				}
			case "report_error":
				if !errors.Is(e, denied) {
					t.Fatal(e)
				}
			case "timeout":
				if !errors.Is(e, context.DeadlineExceeded) {
					t.Fatal(e)
				}
			default:
				if e == nil || result != nil {
					t.Fatal("accepted failed executor")
				}
			}
			entries, e := os.ReadDir(filepath.Join(base, "requests"))
			if len(entries) > 0 || e != nil {
				t.Fatal("request left behind", e)
			}
		})
	}
}
