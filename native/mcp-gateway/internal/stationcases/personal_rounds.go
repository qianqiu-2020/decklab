package stationcases

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The plan, job and case have separate statuses. Only consider a job that
// reached execution and a terminal case that could have run script rounds.
func finishedPersonalScript(job, item int64) bool {
	switch job {
	case 2, -1, -2, -3, -5:
		switch item {
		case 3, -1, -4, -5, -6:
			return true
		}
	}
	return false
}

// Script runs include the timeout in the start banner. Visual runs omit it.
var roundStart = regexp.MustCompile(`^开始执行第 ([1-9][0-9]{0,2}) 轮(，超时 [1-9][0-9]*s)?$`)
var roundEnd = regexp.MustCompile(`^第 ([1-9][0-9]{0,2}) 轮完成，result=(.*)$`)

type roundMarkers struct {
	start, end, outcome string
	ambiguous           bool
}

func (m *roundMarkers) observe(line, stamp string, n int) {
	begin := roundStart.FindStringSubmatch(line)
	end := roundEnd.FindStringSubmatch(line)
	if begin == nil && end == nil {
		return
	}
	when, err := time.Parse(time.DateTime, stamp)
	if err != nil || when.Format(time.DateTime) != stamp || m.end != "" {
		m.ambiguous = true
		return
	}
	if begin != nil {
		if begin[1] != fmt.Sprint(n) || m.start != "" {
			m.ambiguous = true
		}
		m.start = stamp
		return
	}
	if end[1] != fmt.Sprint(n) || m.start == "" || stamp < m.start {
		m.ambiguous = true
	}
	switch end[2] {
	case "PASS", "FAIL", "NA", "NT", "ERROR":
	default:
		m.ambiguous = true
	}
	m.end, m.outcome = stamp, end[2]
}

func (m roundMarkers) complete() bool {
	return !m.ambiguous && m.start != "" && m.end != ""
}

// The caller has matched the plan, device, job and task case. One bounded
// keyword query covers the whole case, even for a hundred-round plan. A
// partial or unscoped page cannot rule out duplicate or conflicting markers.
func (p *Platform) confirmScriptRounds(ctx context.Context, plan Plan, job string, remote int64, rounds []object, total int) {
	const limit = 1000
	page, err := p.tool(ctx, "getTestJobLog", object{
		"jobId": job, "caseOnlyId": remote, "logScope": "CASE", "keyword": "轮",
		"loose": true, "size": limit, "order": 0,
	})
	if err != nil || page["hasMore"] != false {
		return
	}
	lines, err := objects(page["lines"])
	if err != nil || len(lines) > limit {
		return
	}
	markers := make([]roundMarkers, len(rounds))
	for _, line := range lines {
		n := number(line["round"])
		body, ok := line["text"].(string)
		if !ok || line["caseCode"] != plan.CaseCode ||
			line["jobId"] != nil && line["jobId"] != job ||
			line["caseOnlyId"] != nil && number(line["caseOnlyId"]) != remote {
			return
		}
		// A case-level banner can mention the round count but has no round.
		if line["round"] == nil {
			continue
		}
		if n < 1 || n > int64(len(rounds)) {
			return
		}
		markers[n-1].observe(strings.TrimPrefix(body, "["+plan.CaseCode+"] "), str(line["time"]), int(n))
	}
	for i, m := range markers[:total] {
		if !m.complete() {
			continue
		}
		row := rounds[i]
		if row["status"] == "uncertain" && m.outcome == "PASS" {
			row["status"], row["status_source"] = "passed", "round_log"
		}
		row["started_at"], row["ended_at"] = m.start, m.end
	}
}
