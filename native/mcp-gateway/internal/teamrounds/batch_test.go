package teamrounds

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func exampleBatch(size int) Batch {
	b := make(Batch, size)
	for i := range b {
		b[i].Pin = Pin{ID: int64(i + 1), Code: "Example_" + strconv.Itoa(i), SHA: strings.Repeat("e", 64), Project: "Demo", Target: "board", Total: 1}
	}
	return b
}

func TestBatchFieldsChangeOnlyAtIssueAndTerminal(t *testing.T) {
	raw := exampleBatch(16)
	raw[0].Total = 85
	if !raw.Valid(100, false, false) || raw.Valid(100, true, false) || raw.Valid(99, false, false) ||
		exampleBatch(1).Valid(1, false, false) || exampleBatch(17).Valid(17, false, false) {
		t.Fatal("admission limits")
	}
	for _, bad := range []func(*Member){
		func(m *Member) { m.Project = "Other" }, func(m *Member) { m.Target = "pc" }, func(m *Member) { m.Code = "EXAMPLE_0" },
		func(m *Member) { m.ID = 1 }, func(m *Member) { m.SHA = "bad" }, func(m *Member) { m.Total++ },
		func(m *Member) { m.Completed = new(int) }, func(m *Member) { m.Job = "old" },
	} {
		b := append(Batch{}, raw...)
		bad(&b[3])
		if b.Valid(b.Total(), false, false) {
			t.Fatal("accepted invalid pin")
		}
	}
	issued := append(Batch{}, raw...)
	for i := range issued {
		issued[i].Remote = int64(101 + i)
	}
	if !issued.Valid(100, true, false) || issued.Complete() || !issued.Matches(raw, false) || issued.Matches(raw, true) {
		t.Fatal("issue")
	}
	completed := append(Batch{}, issued...)
	for i := range completed {
		m := &completed[i]
		m.State, m.Job, m.Completed = "completed", "314_1", new(int)
		*m.Completed = m.Total
		for j := range m.Total {
			m.Rounds = append(m.Rounds, Round{Number: j + 1, Status: "passed", Job: m.Job, Remote: m.Remote})
		}
	}
	buf, _ := json.Marshal(completed)
	if !completed.Complete() || completed.Passed() != 100 || !completed.Matches(issued, true) {
		t.Fatal("terminal receipt")
	}
	for i, corrupt := range []func(*Member){
		func(m *Member) { m.Job = "314_2" }, func(m *Member) { m.Remote = 102 }, func(m *Member) { m.State = "failed" },
		func(m *Member) { m.State = "interrupted" }, func(m *Member) { m.Rounds = m.Rounds[1:] }, func(m *Member) { m.Rounds[0].Remote++ },
		func(m *Member) { m.Rounds[1].Job = "unknown" }, func(m *Member) { m.Rounds[2].Number = 1 }, func(m *Member) { m.Rounds[0].Status = "uncertain" },
		func(m *Member) { *m.Completed = 1 }, func(m *Member) { m.Rounds[0].Source = "round_log" },
		func(m *Member) { m.Rounds[0].Ended = "2025-01-01 01:00:00" },
	} {
		b, err := DecodeBatch(buf)
		if err != nil {
			t.Fatal(err)
		}
		corrupt(&b[0])
		if b.Valid(100, true, true) {
			t.Fatal("accepted inconsistent member", i)
		}
	}
	for _, bad := range []string{string(buf) + " []", `[{"case_id":1,"case_id":2}]`, `[{"command":"not metadata"}]`} {
		if _, err := DecodeBatch([]byte(bad)); err == nil {
			t.Fatal("ambiguous receipt")
		}
	}
	r := &completed[0]
	r.State, r.Rounds[1].Status = "interrupted", "uncertain"
	*r.Completed--
	if !completed.Valid(100, true, true) || completed.Complete() || completed.Passed() != 99 {
		t.Fatal("missing round")
	}
	r.State, r.Rounds[1].Status = "failed", "failed"
	if !completed.Valid(100, true, true) || completed.Complete() || completed.Passed() != 99 {
		t.Fatal("failure")
	}
}
