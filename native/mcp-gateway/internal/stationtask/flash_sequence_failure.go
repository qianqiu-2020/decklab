package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

type sequenceReceipt struct {
	Step      int    `json:"step"`
	Operation string `json:"operation"`
	State     string `json:"state"`
	Command   string `json:"command,omitempty"`
	Error     string `json:"error,omitempty"`
	Elapsed   *int   `json:"elapsed_ms,omitempty"`
}

type sequenceFailure struct {
	sequenceReceipt
	Code         string `json:"code,omitempty"`
	WriteStarted *bool  `json:"write_started,omitempty"`
}

var privateStepText = regexp.MustCompile(`(?i)://|password\b|token\b|authorization\b|cookie\b|secret\b|[[:cntrl:]]|[a-z]:\\|(^|\s)/`)

func stepText(s string, limit int) string {
	if privateStepText.MatchString(s) {
		return ""
	}
	return clipStepText(s, limit)
}

func clipStepText(s string, limit int) string {
	if len(s) > limit {
		for !utf8.RuneStart(s[limit]) {
			limit--
		}
		s = s[:limit]
	}
	return s
}

// Mirror native_flash_sequence.sequence_storage_writes for the persisted
// normalized script without changing the collector's strict request schema.
func commandWrites(wire string) string {
	verb, _, _ := strings.Cut(strings.ToLower(wire), ":")
	verb, _, _ = strings.Cut(verb, " ")
	switch verb {
	case "flash", "erase", "format", "wipe", "resize", "create-logical-partition", "delete-logical-partition", "set_active", "set-active", "oem":
		return "possible"
	case "stage", "continue", "getvar", "wait-usb", "download", "reboot", "reboot-bootloader":
		return "none"
	}
	return "unknown"
}

func sequenceStorageWrites(script string) string {
	verdict := "none"
	for _, line := range strings.Split(script, "\n") {
		switch commandWrites(strings.TrimPrefix(line, "fastboot ")) {
		case "possible":
			return "possible"
		case "unknown":
			verdict = "unknown"
		}
	}
	return verdict
}

// Match the normalized wire command, not just the verb. Unknown commands,
// redactions and discrepancies must never establish a read-only prefix.
func (r sequenceReceipt) readOnly(line string) bool {
	wire := strings.TrimPrefix(line, "fastboot ")
	switch r.Operation {
	case "wait-usb":
		return strings.HasPrefix(wire, "wait-usb ") && r.Command == ""
	case "download":
		return (strings.HasPrefix(wire, "stage ") || strings.HasPrefix(wire, "download ")) && r.Command == ""
	}
	if arg, ok := strings.CutPrefix(wire, "getvar "); ok && arg != "" && !strings.ContainsAny(arg, " :") {
		wire = "getvar:" + arg
	}
	return r.Command == wire && readOnlyCommand(wire)
}

func readOnlyCommand(wire string) bool {
	switch strings.ToLower(wire) {
	case "continue", "reboot", "reboot-bootloader":
		return true
	}
	return strings.HasPrefix(strings.ToLower(wire), "getvar:") && len(wire) > 7 && !strings.Contains(wire, " ")
}

// Python's FlashStore encodes non-ASCII text as JSON escapes. Account for
// both encoders, including surrogate pairs, when bounding the extra history.
func flashJSONSize(value any) int {
	raw, _ := json.Marshal(value)
	size := len(raw)
	for _, r := range string(raw) {
		if r >= 127 {
			size += 6 - utf8.RuneLen(r)
			if r > 0xffff {
				size += 6
			}
		}
	}
	return size
}

// Scan the entire audit stream once, in the terminal transaction. Display
// truncation must never reset the decision about an earlier command.
func (d *flashProbeDetails) sequenceFailure(ctx context.Context, tx *sql.Tx) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT cursor,document,(SELECT next_event FROM flash_details WHERE task_id=?)
		FROM flash_events WHERE task_id=? ORDER BY cursor`, d.Attempt, d.Attempt)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	lines := strings.Split(d.Sequence.Script, "\n")
	complete := len(lines) == d.Sequence.Steps
	safe := true
	var cursor, last, total, completed int
	var receipts []sequenceReceipt
	var running, started bool
	var code string
	for rows.Next() {
		var raw string
		if err := rows.Scan(&cursor, &raw, &total); err != nil {
			return false, err
		}
		if cursor != last+1 {
			complete, d.Truncated = false, true
		}
		last = cursor
		var event struct {
			Kind      string `json:"event"`
			Step      int    `json:"step"`
			Operation string `json:"step_kind"`
			State     string `json:"status"`
			Command   string `json:"command"`
			Error     string `json:"error"`
			Elapsed   *int   `json:"step_elapsed_ms"`
			Code      string `json:"code"`
			Redacted  bool   `json:"redacted"`
		}
		if json.Unmarshal([]byte(raw), &event) != nil || event.Kind == "" {
			complete = false
			continue
		}
		switch event.Kind {
		case "executor-error":
			if d.Failure != nil {
				code = stepText(event.Code, 80)
			} else {
				complete = false
			}
			continue
		case "command-limit":
			safe = false
			continue
		case "command", "sequence-step":
			if event.Redacted || len(event.Command) > 240 {
				safe = false
			}
			if event.Redacted {
				event.Command, event.Error = "", ""
			}
			if commandWrites(event.Command) == "possible" {
				started = true
			}
			if event.Kind == "command" {
				if !readOnlyCommand(event.Command) && !strings.HasPrefix(event.Command, "download:") {
					safe = false
				}
				continue
			}
		default:
			continue
		}
		if event.Step < 1 || event.Step > len(lines) || event.Step > 100 ||
			event.Operation != "command" && event.Operation != "download" && event.Operation != "wait-usb" ||
			event.State != "completed" && event.State != "failed" && event.State != "running" {
			complete = false
			continue
		}
		r := sequenceReceipt{Step: event.Step, Operation: event.Operation, State: event.State,
			Command: stepText(event.Command, 240), Error: stepText(event.Error, 512), Elapsed: event.Elapsed}
		if r.Elapsed != nil && (*r.Elapsed < 0 || *r.Elapsed > 1800000) {
			r.Elapsed = nil
		}
		if d.Failure != nil || r.Step != completed+1 || running && r.State == "running" {
			complete = false
		}
		if !r.readOnly(lines[r.Step-1]) {
			safe = false
		}
		running = r.State == "running"
		if r.State == "completed" {
			completed++
		}
		if r.State == "failed" {
			d.Failure = &sequenceFailure{sequenceReceipt: r}
		}
		if n := len(receipts); n != 0 && receipts[n-1].Step == r.Step && receipts[n-1].State == "running" {
			receipts[n-1] = r
		} else {
			receipts = append(receipts, r)
		}
		if len(receipts) > 64 {
			receipts = receipts[1:]
			d.Truncated = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if last != total {
		d.Truncated = true
	}
	complete = complete && last == total && d.Failure != nil
	safe = safe && complete && !started
	if d.Failure != nil {
		d.Failure.Code = code
		if started || safe {
			d.Failure.WriteStarted = &started
		}
	}
	if n := len(receipts); n != 0 {
		d.Last = &receipts[n-1]
		if complete {
			d.Completed = &completed
		}
		d.boundReceipts(receipts)
	}
	return safe, nil
}

func (d *flashProbeDetails) boundReceipts(receipts []sequenceReceipt) {
	// Python escapes non-ASCII characters in the recovery reason too.
	reserve := 512
	if !d.Cleanup {
		reserve += 7 << 10
	}
	budget := min(16<<10, (64<<10)-flashJSONSize(d)-reserve)
	for i := len(receipts) - 1; i >= 0; i-- {
		budget -= flashJSONSize(receipts[i]) + 1
		if budget < 2 {
			d.Truncated = true
			break
		}
		d.Receipts = receipts[i:]
	}
}

func (f sequenceFailure) summary(message string) string {
	return clipStepText(strings.TrimSpace(fmt.Sprintf("%s · 步骤 %d %s %s", message, f.Step, f.Command, f.Error)), 2048)
}
