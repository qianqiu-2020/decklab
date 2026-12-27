//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

type streamProgress struct {
	a                         *diskAttempt
	j                         *job
	writing                   bool
	state                     object
	phase, storage, partition string
	start                     time.Time
	done, total               int64
}

func (p *streamProgress) event(d object) error {
	phase := text(d, "phase")
	write := phase == "writing" || phase == "writing-nor" || phase == "writing-gpt"
	p.writing = p.writing || write
	if e := p.a.events(p.j)(d); e != nil {
		return e
	}
	if d["event"] != "phase" && d["event"] != "progress" {
		return nil
	}
	if phase == "" {
		phase = "flash"
	}
	count := func(k string) (int64, bool) {
		if _, ok := d[k]; !ok {
			return 0, true
		}
		data, _ := json.Marshal(d[k])
		var n int64
		valid := json.Unmarshal(data, &n) == nil && n >= 0 && d[k] != nil
		return n, valid
	}
	done, ok := count("done")
	if !ok {
		return nil
	}
	total, ok := count("total")
	if !ok {
		return nil
	}
	total = max(total, done)
	progress := object{"phase": phase, "done": done, "total": total, "stream": p.state}
	partition, storage := text(d, "partition"), text(d, "storage")
	if (phase == "writing" || phase == "writing-nor") && partition != "" {
		progress["partition"] = partition
	}
	if phase == "streaming-image" || write {
		k := "read"
		sample := object{"phase": phase, "done": done, "total": total}
		if write {
			k = "write"
			if progress["partition"] != nil {
				sample["partition"] = partition
			}
			if total > 0 {
				now := time.Now()
				if p.phase != phase || p.storage != storage || p.partition != partition || p.total != total || done < p.done {
					p.phase, p.storage, p.partition, p.total, p.done, p.start = phase, storage, partition, total, done, now
				}
				if phase == "writing-nor" {
					sample["step_started_ms"] = p.start.UnixMilli()
				} else if elapsed := now.Sub(p.start); elapsed >= 250*time.Millisecond && done > p.done {
					sample["bytes_per_second"] = max(1, int64(float64(done-p.done)/elapsed.Seconds()+0.5))
				}
			}
		}
		p.state[k] = sample
	}
	q := p.a.record("progress")
	b, e := flashDocument(progress, 4096)
	if e != nil {
		return e
	}
	q.Progress = b
	return p.a.persist(p.j, q)
}

func tuningReceipt(config object) object {
	if config == nil {
		return nil
	}
	return object{"port": config["port"], "scope": config["scope"], "board_serial": config["board_serial"], "measured_at": config["measured_at"], "tuning": config["tuning"]}
}

func (a *diskAttempt) streamStorage(j *job, requested string) (string, error) {
	if err := a.check(j); err != nil {
		return "", err
	}
	inventory, err := a.inventoryAtLoader(j)
	if err != nil {
		return "", err
	}
	raw, err := flashDocument(inventory, 65536)
	if err != nil {
		return "", err
	}
	return stationtask.StreamStorage(raw, requested)
}

// A successful disk write does not establish that NOR was written too.
func confirmedStreamMedia(result, payload object, requested []string) bool {
	written := child(result, "media_written")
	disk := text(result, "system_disk")
	target := text(child(written, "system"), "target")
	if target != "" && disk != "" && target != disk {
		return false
	}
	if !slices.Contains(requested, "nor") {
		// Legacy system-only executors may omit per-medium details.
		return written["nor"] == nil
	}
	if len(written) != len(requested) {
		return false
	}
	if slices.Contains(requested, "system") {
		// A live loader can select a disk itself when storage is auto.
		if !stationflash.IsPhysicalDisk(disk) && !(payload["chip_family"] == "k1" && disk == "active") {
			return false
		}
	} else if disk != "" {
		return false
	}
	for _, medium := range requested {
		receipt := child(written, medium)
		writes, _ := receipt["writes"].([]any)
		device := strings.TrimSpace(text(receipt, "target"))
		if len(writes) == 0 || strings.TrimSpace(text(receipt, "partition_table")) == "" || device == "" ||
			medium == "nor" && (stationflash.IsPhysicalDisk(device) || device == "active" || device == "auto") {
			return false
		}
		for _, write := range writes {
			row, _ := write.(object)
			if strings.TrimSpace(text(row, "partition")) == "" {
				return false
			}
		}
	}
	return true
}

func (a *diskAttempt) stream(j *job, payload object, inspectSystem bool) error {
	p := streamProgress{a: a, j: j, state: object{}}
	q := a.record("finish")
	config := a.tuning(j.s)
	if config != nil {
		payload["tuning"] = config["tuning"]
	}
	var result object
	var e error
	selected, checkFailed := "", false
	if inspectSystem && a.k1Disks {
		// No write may be issued until the collector compares the fresh
		// inventory with the one the operator reviewed on this generation.
		selected = "active"
		var inventory json.RawMessage
		if e = a.check(j); e == nil {
			inventory, e = a.k1WriteInventory(j)
		}
		if e == nil && a.k1Write {
			selected, e = stationflash.K1SystemDisk(inventory, text(payload, "system_storage"))
			if e == nil && stationflash.IsK1Disk(selected) {
				payload["system_storage"], payload["board_serial"] = selected, a.q.Serial
			}
		}
		if e == nil {
			e = a.issueWithInventory(j, inventory)
		}
		checkFailed = e != nil
	} else if e = a.issue(j); e == nil && inspectSystem {
		selected, e = a.streamStorage(j, text(payload, "system_storage"))
		checkFailed = e != nil
		if e == nil {
			payload["system_storage"] = selected
		}
	}
	if e == nil {
		result, e = j.flashCall("stream-flash", payload, 4*time.Hour, func() error { return a.check(j) }, p.event)
	}
	if e == nil {
		media, specified := payload["media"].([]string)
		// A live loader may skip inventory. Verify any explicit disk before SSH restore.
		if storage := text(payload, "system_storage"); selected == "" && stationflash.IsPhysicalDisk(storage) {
			selected = storage
		}
		if result["ok"] != true || result["write_result"] != "completed" {
			e = problem(502, "URL flash executor did not confirm all writes")
		} else if selected != "" && result["system_disk"] != selected {
			e = problem(502, "URL flash executor did not confirm the selected system disk")
		} else if !confirmedStreamMedia(result, payload, media) {
			e = problem(502, "URL flash executor did not confirm the requested media")
		} else {
			out := stationtask.StreamResult(result)
			out["flash_configuration"] = tuningReceipt(config)
			if !specified || slices.Contains(media, "system") {
				if status := a.restoreSSH(j, result, payload["reset_after"] == true); status != nil {
					out["ssh_key_restore"] = status
				}
			}
			q.Result, e = flashDocument(stationflash.Public(out), 48<<10)
			if e != nil {
				delete(out, "device_timing")
				delete(out, "digest_checked")
				q.Result, e = flashDocument(stationflash.Public(out), 48<<10)
			}
		}
	}
	if e != nil {
		q.Error = flashFailure(e)
		q.Cancelled = errors.Is(e, context.Canceled) || q.Error == "task cancelled"
		var failed *stationflash.Failure
		if checkFailed && confirmedCleanup(e) && !q.Cancelled {
			// No stream executor was dispatched. This evidence cannot be used
			// once the streaming call has begun, even on a missing receipt.
			q.FailureCode = "storage-inspection-failed"
			var disk *stationtask.StorageUnavailable
			if errors.As(e, &disk) {
				q.FailureCode = disk.Code
			}
			q.Error += ": " + q.FailureCode
			q.Result = json.RawMessage(`{"write_result":"not-started"}`)
		} else if errors.As(e, &failed) && failed.Code != "" && len(failed.Code) <= 80 {
			q.FailureCode = failed.Code
			q.Error = "URL flash executor failed"
			switch failed.Code {
			case "archive-checksum-unavailable":
				q.Error = "未能获取与此镜像匹配的整包摘要。请核对镜像链接和镜像源提供的校验文件。"
			case "archive-checksum-mismatch":
				q.Error = "整包摘要不匹配。请先核对镜像版本和原任务的写入结果，勿直接启动目标介质。"
			case "stream-layout-missing":
				q.Error = "极速刷机未找到系统分区表。请核对包的顶层是否有 partition_universal.json。"
			case "stream-layout-order":
				q.Error = "分区表之前的文件过大。极速刷机需要先读取 partition_universal.json。"
			case "stream-buffer-unverified":
				q.Error = "无法核实加载器的 Fastboot 内存缓冲区。请核对任务写入结果，重新进入 BootROM 后使用普通刷机。"
			}
			if failed.DiagnosticID != "" {
				q.Error += "（诊断 " + failed.DiagnosticID + "）"
			}
			q.Error += ": " + failed.Code
			out := stationtask.StreamResult(failed.Outcome)
			delete(out, "ok")
			delete(out, "write_result")
			if !p.writing && confirmedCleanup(e) {
				disk := text(failed.Outcome, "system_disk")
				if failed.Code == "stream-layout-builtin-available" && payload["use_builtin_layout"] != true &&
					disk != "" && (selected == "" || selected == disk) {
					out["builtin_layout"] = object{"system_disk": failed.Outcome["system_disk"], "choices": failed.Outcome["builtin_layouts"], "recommended_sha256": failed.Outcome["recommended_layout"]}
				} else if failed.Outcome["write_result"] == "not-started" {
					out["write_result"] = "not-started"
				}
			}
			if len(out) > 0 {
				q.Result, _ = flashDocument(stationflash.Public(out), 48<<10)
			}
		}
	}
	if j.s.registry.Lost() {
		return stationtask.ErrRegistryLost
	}
	q.Cleanup = confirmedCleanup(e)
	ctx := context.WithoutCancel(j.ctx)
	_, err := j.s.registry.Prepare(ctx, q)
	var rejected *stationtask.QueueFailure
	if errors.As(err, &rejected) && (rejected.Status == 400 || rejected.Status == 409 || rejected.Status == 413) && len(q.Result) > 0 {
		// Only an explicitly rejected journal entry may be replaced. Never
		// resubmit the stream or infer a preflight from an unusable result.
		if e == nil {
			e = err
		}
		q.Error = strings.TrimSpace(q.Error)
		if q.Error == "" {
			q.Error = "URL flash returned an invalid receipt"
		}
		q.FailureCode, q.Result = "", nil
		_, err = j.s.registry.Prepare(ctx, q)
	}
	if err != nil {
		j.s.registry.Fence()
		return stationtask.ErrRegistryLost
	}
	return e
}
