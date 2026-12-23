//go:build decklab_registry_slice

package stationcore

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/teamrounds"
)

func roundSummary(row object) object {
	summary := maps.Clone(row)
	for _, key := range []string{"preflight", "submit", "last_readback", "commands"} {
		delete(summary, key)
	}
	steps, _ := row["commands"].([]any)
	if len(steps) > 0 {
		commands := make([]object, 0, len(steps))
		for _, raw := range steps {
			cmd, _ := raw.(object)
			item := object{}
			for _, key := range []string{"index", "status", "expected_matched"} {
				if v, ok := cmd[key]; ok {
					item[key] = v
				}
			}
			commands = append(commands, item)
		}
		summary["command_results"] = commands
	}
	return summary
}
func caseRoundNumber(row object) int {
	n, e := intField(row, "round", 0, 1, math.MaxInt32)
	if e != nil {
		return 0
	}
	return int(n)
}
func (s *Station) caseRound(r request) (object, error) {
	v, e := r.target(s)
	if e != nil || v.serial() == "" || r.q.Get("serial") != v.serial() {
		return nil, problem(404, "请选择原任务的板卡")
	}
	raw, id := r.q.Get("round"), r.q.Get("task_id")
	n, e := strconv.Atoi(raw)
	if e != nil || n < 1 || n > 999999999 || strconv.Itoa(n) != raw {
		return nil, problem(400, "轮次必须为正整数")
	}
	if !taskID.MatchString(id) {
		return nil, problem(404, "该板卡没有此任务")
	}
	serial := v.serial()
	team := r.path == "team-test-cases"
	reply, e := s.registry.Receipt(r.ctx, stationtask.ReceiptQuery{TeamArchive: team, Actor: r.actor, TaskID: &id, Serial: &serial, HideBatches: !r.owner})
	if e != nil {
		return nil, e
	}
	t := reply.Task
	if t == nil || len(t.BoardTargets) != 1 || t.BoardTargets[0] != serial || !r.owner && t.Actor != r.actor {
		return nil, problem(404, "该板卡没有此任务")
	}
	result := decodeCase(t.Result)
	if team != (result["source"] == "titanx") || t.Kind != "board-test" && !(team && t.Kind == "team-plan") {
		return nil, problem(404, "该板卡没有此用例任务")
	}
	if team {
		if _, batch := result["cases"]; batch || r.q.Has("task_case_id") {
			result, e = batchRoundReceipt(t, result, r.q)
			if e != nil {
				return nil, e
			}
		}
		row, page, err := teamRoundSelection(t, result, n, r.q)
		if err != nil || page != nil {
			return page, err
		}
		if row == nil && !(t.Kind == "team-plan" && t.State == "running" && result["personal"] == true && result["execution_mode"] == "ai_visual") {
			return nil, problem(404, "该任务尚无此轮回执")
		}
		return s.teamRound(r, v, t, result, row, n)
	}
	recent, _ := result["recent_rounds"].([]any)
	row := child(result, "first_issue")
	if caseRoundNumber(row) != n {
		row = nil
		for _, raw := range recent {
			item, _ := raw.(object)
			if caseRoundNumber(item) == n {
				row = item
				break
			}
		}
	}
	owner := stationartifact.Owner{Actor: r.actor, Serial: &serial}
	if row == nil && text(result, "report_artifact_id") != "" {
		row, e = s.archivedRound(r.ctx, owner, t.ID, text(result, "report_artifact_id"), n)
		if e != nil {
			return nil, e
		}
	}
	if row == nil {
		return nil, problem(404, "该任务尚无此轮回执")
	}
	out := object{"task_id": t.ID, "serial": serial, "round": row, "serial_artifact": nil}
	artifact := text(row, "serial_artifact_id")
	independent := artifact != ""
	if !independent && row["serial_size"] != nil {
		artifact = text(result, "serial_artifact_id")
	}
	if artifact != "" {
		out["serial_error"] = "原任务的串口归档暂不可用或与轮次不符。"
		record, e := s.artifacts.Get(r.ctx, artifact, owner)
		if e == nil && caseArtifact(record, t.ID, serial) {
			offset, size := int64(0), record.Size
			if !independent {
				offset, e = intField(row, "serial_offset", 0, 0, record.Size)
				if e != nil {
					return out, nil
				}
				size, e = intField(row, "serial_size", 0, 1, record.Size)
			}
			if e == nil && size > 0 && offset <= record.Size-size {
				delete(out, "serial_error")
				out["serial_artifact"] = object{"artifact_id": artifact, "offset": offset, "size": size, "sha256": record.SHA256}
			}
		}
	} else if msg := cmp.Or(text(row, "serial_artifact_error"), text(result, "serial_artifact_error")); msg != "" {
		out["serial_error"] = msg
	}
	return out, nil
}

// The original task/actor and board have already been checked. A summary
// page reads only the stored receipt, never logs or live platform state.
func teamRoundSelection(t *stationtask.TaskReceipt, result object, n int, q url.Values) (object, object, error) {
	size := 0
	if q.Has("page_size") {
		raw := q.Get("page_size")
		size, _ = strconv.Atoi(raw)
		if size < 1 || size > teamrounds.StandardLimit || strconv.Itoa(size) != raw || q.Has("log_cursor") {
			return nil, nil, problem(400, "轮次分页每页可读 1 到 100 轮，不能同时指定日志游标")
		}
	}
	recent, _ := result["recent_rounds"].([]any)
	total := len(recent)
	get := func(i int) object {
		for _, raw := range recent {
			row, _ := raw.(object)
			if caseRoundNumber(row) == i {
				return row
			}
		}
		return nil
	}
	if result["total_rounds"] != nil {
		var d stationtask.TeamDetails
		count, e := intField(result, "total_rounds", 0, teamrounds.StandardLimit+1, teamrounds.ScriptLimit)
		if e != nil || json.Unmarshal(t.Flash, &d) != nil || d.NativeTeam.Rounds != int(count) ||
			!d.Archive.Valid(int(count)) || d.NativeTeam.Phase != "terminal" ||
			result["platform_plan"] != "DeckLab-"+t.ID || fmt.Sprint(result["platform_task_id"]) != fmt.Sprint(d.NativeTeam.PlatformID) {
			return nil, nil, problem(502, "原任务的轮次归档与计划不符")
		}
		total, get = int(count), d.Archive.Row
	}
	if size == 0 {
		return get(n), nil, nil
	}
	if n > total {
		return nil, nil, problem(404, "该任务尚无此轮回执")
	}
	last := min(n+size-1, total)
	rows := make([]object, 0, last-n+1)
	for i := n; i <= last; i++ {
		row := get(i)
		if row == nil {
			return nil, nil, problem(404, "该任务尚无此轮回执")
		}
		rows = append(rows, roundSummary(row))
	}
	page := object{"task_id": t.ID, "serial": t.BoardTargets[0], "total_rounds": total, "rounds": rows}
	if last < total {
		page["next_round"] = last + 1
	}
	return nil, page, nil
}

func caseArtifact(record *stationartifact.Record, id, serial string) bool {
	return record != nil && record.TaskID != nil && *record.TaskID == id && record.Direction == "download" && record.State == "available" && record.Serial == serial
}
func (s *Station) archivedRound(ctx context.Context, o stationartifact.Owner, id, report string, n int) (object, error) {
	rec, reader, e := s.artifacts.Read(ctx, report, o, "")
	if e != nil {
		return nil, problem(404, "原任务的归档文件已不可用")
	}
	defer reader.Close()
	if !caseArtifact(rec, id, *o.Serial) {
		return nil, problem(404, "原任务的归档文件已不可用")
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 65536), 1<<20)
	for scanner.Scan() {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		row := decodeCase(scanner.Bytes())
		switch index := caseRoundNumber(row); {
		case index == 0:
			return nil, problem(502, "轮次归档内容无效")
		case index == n:
			return roundSummary(row), nil
		case index > n:
			return nil, nil
		}
	}
	if scanner.Err() != nil {
		return nil, problem(502, "轮次归档内容无效")
	}
	return nil, nil
}

var uploadedScript = regexp.MustCompile("'(/tmp/shell-cases/[A-Za-z0-9_.-]+\\.sh)'")

func caseCommandPhase(cmd string) string {
	switch {
	case strings.TrimSpace(cmd) == "echo __CH_PROBE__":
		return "probe"
	case cmd == stationshell.HiddenWirelessCommand || strings.TrimSpace(cmd) == "systemctl start NetworkManager" || strings.HasPrefix(cmd, "ping -c "):
		return "network"
	case strings.HasPrefix(cmd, "file='/tmp/shell-cases/"):
		return "upload"
	case strings.HasPrefix(cmd, "mkdir -p '/tmp/shell-cases'"):
		return "prepare"
	case strings.HasPrefix(cmd, "sh -n '/tmp/shell-cases/"):
		return "syntax"
	case strings.HasPrefix(cmd, "CASE_CODE=") && strings.Contains(cmd, " CASE_RUN_ID="):
		return "execute"
	case strings.HasPrefix(cmd, "rm -f '/tmp/shell-cases/"):
		return "cleanup"
	}
	return "command"
}

func (s *Station) teamRound(r request, v view, t *stationtask.TaskReceipt, result, row object, n int) (object, error) {
	warnings := []string{}
	p, e := s.config.workbench.Configured()
	if e != nil {
		if row == nil || r.q.Has("log_cursor") {
			return nil, e
		}
		// A saved round belongs to the original task. Its local evidence
		// remains available even while the platform profile is unreadable.
		warnings = append(warnings, "无法读取当前工位接入配置，仅显示本机记录。")
	}
	code, script := text(result, "case_code"), text(result, "script_url")
	visual := result["personal"] == true && result["execution_mode"] == "ai_visual"
	pending := row == nil
	if pending {
		// Only a live, issued plan can supply the job before the final receipt.
		// Do not take a platform ID, slot or job ID from the caller.
		var details stationtask.TeamDetails
		if !visual || p == nil || p.VisualPlanURL(result) == "" || !stationtask.ValidDigest(text(result, "visual_sha256")) ||
			json.Unmarshal(t.Flash, &details) != nil {
			return nil, problem(409, "查看运行中轮次需要原 TitanX 图形计划")
		}
		a := details.NativeTeam
		if a.Phase != "issued" || !a.Delegated || !v.live() || v.serial() != a.Serial || v.connection() != a.ConnectionID ||
			a.PlatformDevice != result["platform_device"] || a.PlatformOrigin != result["platform_origin"] ||
			fmt.Sprint(a.PlatformID) != fmt.Sprint(result["platform_task_id"]) || fmt.Sprint(a.CaseID) != fmt.Sprint(result["case_id"]) || n > a.Rounds {
			return nil, problem(404, "该任务尚无此轮回执")
		}
		m, err := p.Mapping(r.ctx, s.config.workbench, v.serial())
		if err != nil {
			return nil, err
		}
		row, e = p.LiveVisualRound(r.ctx, result, t.ID, m, a.Rounds, n)
		if e != nil {
			return nil, e
		}
	}
	out := object{"round": row, "script_url": script, "script": object{}}
	// The platform assigns a separate task_case_id for each plan. Only the
	// recorded catalogue ID can be used to look up or rerun the same case.
	if id, _ := intField(result, "case_id", 0, 1, math.MaxInt64); id > 0 {
		out["case_id"] = id
	}
	if code != "" {
		out["case_code"] = code
	}
	if p != nil {
		if link := p.ReceiptPlanURL(result); link != "" {
			out["plan_url"] = link
		}
	}
	if visual {
		out["execution_mode"] = "ai_visual"
		out["visual_sha256"] = result["visual_sha256"]
	} else if result["personal"] == true && stationtask.ValidDigest(text(result, "script_sha256")) {
		out["script_sha256"] = result["script_sha256"]
		if target := text(result, "target"); target == "board" || target == "pc" {
			out["target"] = target
		}
	}
	hasJob := row["job_id"] != nil && fmt.Sprint(row["job_id"]) != ""
	if r.q.Has("log_cursor") {
		cursor := r.q.Get("log_cursor")
		if cursor == "" || !hasJob || visual || p == nil || p.ReceiptPlanURL(result) == "" {
			return nil, problem(400, "请使用原个人脚本计划的日志游标")
		}
		lines, _, next, err := p.PersonalLogPage(r.ctx, row["job_id"], row["task_case_id"], n, code, nil, cursor)
		if err != nil {
			return nil, err
		}
		out["logs"] = lines
		if next != "" {
			out["next_log_cursor"] = next
		}
		return out, nil
	}
	// Legacy receipts without a job ID have no scoped query for command
	// evidence. Keep the original round, never join on a guessed ID.
	commands := []object{}
	known := map[string]bool{}
	reservations := map[stationtask.TeamReservation]bool{}
	paths := map[string]string{}
	read := func(scope *stationtask.TeamReservation) error {
		for _, kind := range caseChannels {
			q := stationtask.TeamEvidence{Action: "receipts", Serial: v.serial(), JobID: fmt.Sprint(row["job_id"]), CaseCode: code, Round: n, Kind: kind, Reservation: scope}
			if result["batch_member"] == true && scope == nil {
				q.BatchWindow = &[2]float64{t.Created, t.Updated}
			}
			reply, e := s.registry.Evidence(r.ctx, q)
			if e != nil {
				return e
			}
			if len(*reply.Receipts) == 20 {
				warnings = append(warnings, "每个通道最多显示最近 20 条命令。")
			}
			for _, entry := range *reply.Receipts {
				if result["batch_member"] == true && ((scope == nil && (entry.CaseCode == nil || *entry.CaseCode != code || entry.Round == nil || *entry.Round != n)) ||
					entry.Created < t.Created || entry.Created > t.Updated) {
					continue
				}
				if known[entry.ID] {
					continue
				}
				// Only follow the command IDs returned by the scoped job evidence
				// query. They belong to Edge, not necessarily the plan's actor.
				res, e := s.registry.Receipt(r.ctx, stationtask.ReceiptQuery{Actor: "web", TaskID: &entry.ID, Serial: &q.Serial})
				if e != nil {
					return e
				}
				task := res.Task
				if task == nil || task.Kind != kind {
					return problem(502, "团队命令回执不可用")
				}
				receipt := child(decodeCase(task.Result), strings.TrimSuffix(kind, "-command")+"_receipt")
				cmd := text(receipt, "command")
				displayed := cmd
				if receipt["stdin_role"] == "command" {
					displayed = cmp.Or(text(receipt, "script_preview"), cmd)
				}
				item := object{"id": entry.ID, "state": entry.State, "created": entry.Created, "exit_code": entry.ExitCode,
					"command_id": entry.CommandID, "case_code": entry.CaseCode, "round": entry.Round, "kind": kind, "command": displayed, "phase": caseCommandPhase(displayed),
					"scope": "job", "outcome": task.Outcome, "error": task.Error, "identity_channel": receipt["identity_channel"]}
				for _, key := range []string{"login_source", "command_redacted", "output_redacted", "stdout", "stderr", "stdout_truncated_bytes", "stderr_truncated_bytes", "serial_window", "end_off", "wait_rx_bytes", "stdin_transfer"} {
					if value, ok := receipt[key]; ok {
						item[key] = value
					}
				}
				if displayed == stationshell.HiddenWirelessCommand {
					item["command_redacted"], item["phase"] = true, caseCommandPhase(displayed)
				}
				if scope != nil {
					if result["batch_member"] == true && item["phase"] != "probe" && item["phase"] != "network" {
						continue
					}
					item["scope"] = "reservation"
				} else {
					if lease := text(receipt, "reservation_id"); lease != "" {
						reservations[stationtask.TeamReservation{Lease: lease, Actor: task.Actor, Start: t.Created, End: t.Updated}] = true
					}
					if entry.Round != nil && *entry.Round == n {
						item["scope"] = "round"
						if match := uploadedScript.FindStringSubmatch(cmd); match != nil {
							paths[match[1]] = task.Actor
						}
					}
				}
				known[entry.ID] = true
				commands = append(commands, item)
			}
		}
		return nil
	}
	if !visual && hasJob {
		if e = read(nil); e != nil {
			return nil, e
		}
	}
	for reservation := range reservations {
		if e = read(&reservation); e != nil {
			return nil, e
		}
	}
	var latest float64
	for path, actor := range paths {
		reply, e := s.registry.Evidence(r.ctx, stationtask.TeamEvidence{Action: "script", Serial: v.serial(), ScriptPath: path, Reservation: &stationtask.TeamReservation{Actor: actor, Start: t.Created, End: t.Updated}})
		if e != nil {
			return nil, e
		}
		upload := child(reply.Script, "upload")
		if result["batch_member"] == true && upload != nil && reply.Script["stdin_sha256"] != result["script_sha256"] {
			warnings = append(warnings, "上传摘要与所选用例不一致，未归入本轮")
			continue
		}
		if upload == nil {
			continue
		}
		id := text(upload, "id")
		if !known[id] {
			extra := maps.Clone(upload)
			extra["round"], extra["phase"] = n, "upload"
			commands = append(commands, extra)
			known[id] = true
		}
		if at, _ := upload["created"].(float64); at > latest {
			latest = at
			out["script"] = reply.Script
		}
	}
	slices.SortFunc(commands, func(a, b object) int {
		x, _ := a["created"].(float64)
		y, _ := b["created"].(float64)
		return cmp.Or(cmp.Compare(x, y), strings.Compare(text(a, "id"), text(b, "id")))
	})
	out["commands"] = commands
	if !hasJob {
		warnings = append(warnings, "原回执没有作业编号，仅显示本机记录。")
	} else if p != nil && (result["personal"] != true || text(result, "platform_origin") != p.Fingerprint()) {
		warnings = append(warnings, "当前平台与原计划不一致，仅显示本机记录。")
	} else if p != nil {
		var logs []string
		var limited bool
		if visual {
			logs, limited, e = p.VisualLogs(r.ctx, row, n, code)
		} else {
			var next string
			logs, limited, next, e = p.PersonalLogPage(r.ctx, row["job_id"], row["task_case_id"], n, code, nil, "")
			if next != "" {
				out["next_log_cursor"] = next
			}
		}
		if e != nil {
			if pending {
				return nil, e
			}
			warnings = append(warnings, e.Error())
		} else {
			out["logs"] = logs
			if limited && out["next_log_cursor"] == nil {
				warnings = append(warnings, "平台日志预览最多显示前 100 条，每条最多 8192 字符。")
			}
		}
		if pending {
			if len(logs) == 0 {
				return nil, problem(404, "该任务尚无此轮日志")
			}
			out["pending"], out["warnings"] = true, warnings
			return out, nil
		}
	}
	if begin, end, clipped := teamSerialInterval(t, row, visual); !begin.IsZero() {
		if l, e := s.logsFor(v, r); e == nil {
			defer l.close()
			if clipped {
				warnings = append(warnings, "串口预览显示本轮最后 5 分钟。")
			}
			if data, e := s.taskLogWindow(r, v, l, float64(begin.Unix()), float64(end.Unix())); e == nil {
				out["serial"] = data
				if visual && data["data"] == "" {
					warnings = append(warnings, "本轮时间范围内未找到串口输出。")
				}
			}
		}
	}
	if out["serial"] == nil {
		warnings = append(warnings, "无法读取原轮次时段的本板串口归档。")
	}
	out["warnings"] = warnings
	return out, nil
}

func teamSerialInterval(t *stationtask.TaskReceipt, row object, visual bool) (time.Time, time.Time, bool) {
	begin, eb := time.ParseInLocation(time.DateTime, text(row, "started_at"), time.Local)
	end, ee := time.ParseInLocation(time.DateTime, text(row, "ended_at"), time.Local)
	if eb != nil || ee != nil || end.Before(begin) || float64(begin.Unix()) < t.Created-5 || float64(end.Unix()) > t.Updated+5 {
		return time.Time{}, time.Time{}, false
	}
	// An initial setup reboot can be followed by several minutes of silent
	// desktop negotiation. Include that boot; Interval still caps the bytes.
	if !visual && end.Sub(begin) > 5*time.Minute {
		return end.Add(-5 * time.Minute), end, true
	}
	return begin, end, false
}

// Select only a committed case on the original child. The caller cannot
// override the job, code, position, platform, or script used to read logs.
func batchRoundReceipt(t *stationtask.TaskReceipt, result object, q url.Values) (object, error) {
	ref := q.Get("task_case_id")
	id, e := strconv.ParseInt(ref, 10, 64)
	if e != nil || id <= 0 || strconv.FormatInt(id, 10) != ref || len(q["task_case_id"]) != 1 || result["cases"] == nil {
		return nil, problem(400, "批次轮次需指定原任务对应的 task_case_id，单项请省略")
	}
	invalid := problem(409, "无法核对原批次、平台作业和用例，请查看原任务")
	var details stationtask.TeamDetails
	if t.Kind != "team-plan" || json.Unmarshal(t.Flash, &details) != nil || len(t.Targets) != 1 || len(t.BoardTargets) != 1 {
		return nil, invalid
	}
	p := details.NativeTeam
	raw, _ := json.Marshal(result["cases"])
	b, err := teamrounds.DecodeBatch(raw)
	if err != nil || !b.Valid(p.Rounds, true, true) || !b.Matches(p.Batch, true) || p.Phase != "terminal" || !p.Delegated ||
		p.PlatformID <= 0 || fmt.Sprint(p.PlatformID) != fmt.Sprint(result["platform_task_id"]) || result["personal"] != true ||
		p.PlatformOrigin != result["platform_origin"] || p.PlatformDevice != result["platform_device"] || b[0].Project != result["project"] ||
		result["platform_plan"] != "DeckLab-"+t.ID || p.Serial != t.BoardTargets[0] || p.Serial != t.Targets[0].Serial || p.ConnectionID != t.Targets[0].ConnectionID ||
		result["cleanup_confirmed"] != true || fmt.Sprint(b.Passed()) != fmt.Sprint(result["completed_rounds"]) {
		return nil, invalid
	}
	for _, member := range b {
		if member.Remote != id {
			continue
		}
		data, _ := json.Marshal(member)
		m := decodeCase(data)
		selected := maps.Clone(result)
		delete(selected, "cases")
		delete(selected, "total_rounds")
		for _, k := range []string{"case_id", "case_code", "target", "script_sha256", "recent_rounds", "completed_rounds"} {
			selected[k] = m[k]
		}
		selected["batch_member"] = true
		return selected, nil
	}
	return nil, problem(404, "原任务没有该平台用例")
}
