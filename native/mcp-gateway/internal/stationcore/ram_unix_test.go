//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationram"
)

func TestRAMHandoff(t *testing.T) {
	const ram int64 = 16653082624
	valid := object{"serial": "BOARD-1", "model": stationram.K1Model, "handoff": "acknowledged", "ram_bytes": json.Number("16653082624")}
	if err := verifyRAMHandoff(valid, "BOARD-1", stationram.K1Model, ram); err != nil {
		t.Fatal(err)
	}
	for key, val := range (object{"serial": "other", "model": stationram.K3Model, "handoff": "pending", "ram_bytes": json.Number("16653082623")}) {
		changed := maps.Clone(valid)
		changed[key] = val
		if err := verifyRAMHandoff(changed, "BOARD-1", stationram.K1Model, ram); err == nil {
			t.Errorf("accepted stale %s", key)
		}
	}
	if err := verifyRAMHandoff(object{}, "BOARD-1", stationram.K3Model, ram); err == nil {
		t.Error("accepted missing handoff")
	}
}

// The real prepare/transfer cases consume an optional K3 fixture with a test
// boot partition. The USB executor is always simulated, even with a fixture.
func TestRAMBootFailureEvidence(t *testing.T) {
	original := &stationflash.Failure{Status: 502, Message: "untrusted detail", Code: "protocol-failed", CleanupUnknown: true, DiagnosticID: "abcdef123456"}
	err := ramBootFailure(original, "无法确认")
	var detail *stationflash.Failure
	if !errors.As(err, &detail) || confirmedCleanup(err) || detail.Code != original.Code || flashFailure(err) != "无法确认（诊断 abcdef123456）" || original.Message != "untrusted detail" {
		t.Fatalf("lost failure evidence: %v", err)
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, &stationflash.Failure{Code: "host-process-no-result"}} {
		if ramBootFailure(cause, "传输失败") != cause {
			t.Errorf("unexpected replacement: %v", cause)
		}
	}
}

func TestRAMBootAPI(t *testing.T) {
	path := os.Getenv("DECKLAB_TEST_K3_RAM_ARCHIVE")
	assets := os.Getenv("DECKLAB_TEST_RAM_ASSETS")
	if assets == "" {
		var err error
		assets, err = filepath.Abs("../../../..")
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, scenario := range []string{"old", "wrong-board", "cancel", "invalid", "upload", "archive", "lost-handoff", "identify-failed", "transfer-failed", "handoff-failed"} {
		t.Run(scenario, func(t *testing.T) {
			transfer := scenario == "upload" || scenario == "archive" || scenario == "lost-handoff" || scenario == "transfer-failed" || scenario == "handoff-failed"
			if transfer && path == "" {
				t.Skip("no K3 RAM image fixture")
			}
			if reason := stationram.Available(assets); scenario != "old" && reason != "" {
				t.Skip(reason)
			}
			f := apiStation(t, false)
			f.s.config.BundleRoot = assets
			f.s.config.FlashFlags = func(context.Context) map[string]bool { return map[string]bool{"ram_boot": scenario != "old"} }
			var identifies, transfers atomic.Int32
			started := make(chan struct{})
			reportedFailure := &stationflash.Failure{Status: 502, Code: "protocol-failed", DiagnosticID: "0123abcd5678",
				Message: "flashing executor reported failure（诊断 0123abcd5678）"}
			params := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
				boot := child(q, "ram_boot")
				if op != "ram-boot" || boot["serial"] != "BOARD-1" || q["board_serial"] != "BOARD-1" || writesStorage(op, q) {
					return nil, errors.New("unexpected USB operation")
				}
				files := child(boot, "files")
				if files == nil {
					if identifies.Add(1) != 1 {
						return nil, errors.New("duplicate board check")
					}
					if scenario == "identify-failed" {
						return nil, reportedFailure
					}
					if scenario == "cancel" {
						close(started)
						<-ctx.Done()
						return nil, ctx.Err()
					}
					board := object{"model": stationram.K3Model, "serial": "BOARD-1", "ram_bytes": json.Number("8589934592")}
					if scenario == "wrong-board" {
						board["serial"] = "BOARD-2"
					}
					return board, nil
				}
				if transfers.Add(1) != 1 || !transfer || len(files) != 3 || event == nil {
					return nil, errors.New("unexpected transfer")
				}
				for _, name := range []string{"Image", "board.dtb", "initrd.img"} {
					item := child(files, name)
					file := text(item, "path")
					if file != filepath.Join(text(q, "workspace"), name) {
						return nil, errors.New("unexpected payload location")
					}
					data, err := os.ReadFile(file)
					if err != nil || fingerprint(string(data)) != item["sha256"] || int64(len(data)) != item["size"] {
						return nil, errors.New("wrong payload digest or size")
					}
				}
				if scenario == "transfer-failed" {
					return nil, reportedFailure
				}
				if err := event(object{"event": "phase", "phase": "ramboot-handoff"}); err != nil {
					return nil, err
				}
				if scenario == "handoff-failed" {
					return nil, reportedFailure
				}
				if scenario == "lost-handoff" {
					return object{}, nil
				}
				return object{"handoff": "acknowledged"}, nil
			})
			caps := f.call(t, "flash-capabilities?serial=BOARD-1&target_id="+text(params, "target_id")+"&target_generation="+text(params, "target_generation"), nil, 200)
			if caps["ram_boot_supported"] != (scenario != "old") {
				t.Fatal("unexpected RAM boot availability", caps["ram_boot_reason"])
			}
			var artifact object
			switch {
			case scenario == "archive":
				job := workspaceJob(t, f, object{"action": "import-archive", "path": path, "request_id": randomID()})
				artifact = child(job, "artifact")
			case transfer:
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				artifact = f.stageNamed(t, "image.zip", data)
			default:
				artifact = f.stageNamed(t, "invalid.zip", []byte("fixture"))
			}
			delete(params, "inventory_only")
			delete(params, "read_system")
			params["kind"], params["artifact_id"] = "ram-boot", artifact["id"]
			if scenario == "old" {
				f.call(t, "task-start", params, 409)
				if identifies.Load() != 0 || transfers.Load() != 0 {
					t.Fatal("old executor was called")
				}
				return
			}
			stale := maps.Clone(params)
			stale["target_generation"] = randomID()
			f.call(t, "task-start", stale, 409)
			start := func() string { return text(child(f.call(t, "task-start", params, 202), "task"), "id") }
			id := start()
			if scenario == "cancel" {
				select {
				case <-started:
					f.call(t, "task-cancel", object{"id": id}, 200)
				case <-time.After(4 * time.Second):
					t.Fatal("missing RAM identification")
				}
			}
			job := f.waitJob(t, id)
			if start() != id || identifies.Load() != 1 || (transfers.Load() == 1) != transfer || transfers.Load() > 1 {
				t.Fatalf("unexpected replay or transfer count: %v %d %d", job, identifies.Load(), transfers.Load())
			}
			result := child(job, "result")
			if result["write_result"] != "not-started" {
				t.Error("RAM boot marked a disk write", job)
			}
			switch scenario {
			case "identify-failed", "transfer-failed", "handoff-failed":
				want := map[string][2]string{
					"identify-failed": {"ramboot-identify", "内存启动前未能核实板型和内存。请检查 USB 连接和临时加载器。"},
					"transfer-failed": {"ramboot-transfer", "内存启动文件传输或校验未完成。请检查 USB 连接和原任务的协议日志。"},
					"handoff-failed":  {"ramboot-handoff", "启动命令未获确认。请先通过串口或板上屏幕核对启动状态。"},
				}[scenario]
				if job["state"] != "failed" || result["handoff"] != nil || child(job, "progress")["phase"] != want[0] ||
					job["error"] != want[1]+"（诊断 0123abcd5678）" || child(job, "flash")["cleanup_confirmed"] != true {
					t.Fatalf("unexpected %s: state=%v phase=%v error=%v cleanup=%v", scenario, job["state"], child(job, "progress")["phase"], job["error"], child(job, "flash")["cleanup_confirmed"])
				}
			case "cancel":
				if job["state"] != "cancelled" {
					t.Fatal(job)
				}
			case "archive", "upload":
				receipt := child(result, "ram_boot")
				if job["state"] != "completed" || result["handoff"] != "acknowledged" || receipt["image_sha256"] != artifact["sha256"] || receipt["chip"] != "k3" {
					t.Fatal(job)
				}
			default:
				if job["state"] != "failed" || result["handoff"] != nil {
					t.Fatal(job)
				}
			}
		})
	}
}
