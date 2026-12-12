package stationlog

import (
	"bytes"
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
)

type Entry struct {
	Command string `json:"command"`
	Prompt  string `json:"prompt"`
	At      string `json:"at"`
	File    string `json:"file"`
	Off     int64  `json:"off"`
	Kind    string `json:"kind"`
	Repeats int    `json:"repeat_count,omitempty"`
}

var prompt = regexp.MustCompile(`^(?:(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d)  )?((?:[\pL\pN_.-]+@[^\s]+[#$%]|[\pL\pN_.-]+:[^\s]*[ \t]?[#$]|[~/.][\pL\pN_./~-]*[ \t]?[#$]|\$|#|=>))[ \t]([^\s].*)$`)

func lineText(raw []byte) string {
	text := strings.ToValidUTF8(string(raw), "�")
	if bytes.IndexByte(raw, 27) >= 0 {
		text = paint.ReplaceAllString(text, "")
	}
	return strings.TrimRight(text, "\r\n")
}
func parseCommand(b []byte, f File, off int64, allow func(string) bool) (Entry, bool) {
	if len(b) > 8192 || bytes.IndexAny(b, "#$%>") < 0 {
		return Entry{}, false
	}
	m := prompt.FindStringSubmatch(lineText(b))
	if len(m) == 0 {
		return Entry{}, false
	}
	command := strings.TrimRight(m[3], " \t")
	if prompt.MatchString(command) || !allow(command) {
		return Entry{}, false
	}
	if m[1] == "" {
		m[1] = f.Date
	}
	return Entry{command, m[2], m[1], f.Name, off, f.Kind, 0}, true
}
func sortEntries(entries []Entry) {
	slices.SortFunc(entries, func(a, b Entry) int {
		return cmp.Or(strings.Compare(b.At, a.At), strings.Compare(b.File, a.File), cmp.Compare(b.Off, a.Off))
	})
}
func Groups(entries []Entry) []Entry {
	groups := []Entry{}
	for _, r := range entries {
		n := len(groups)
		if n > 0 && groups[n-1].Command == r.Command && groups[n-1].File == r.File {
			groups[n-1].Repeats++
		} else {
			r.Repeats = 1
			groups = append(groups, r)
		}
	}
	return groups
}

type Usage struct {
	Command string  `json:"command"`
	First   float64 `json:"first_used"`
	Last    float64 `json:"last_used"`
	Uses    int64   `json:"use_count"`
}

func (u Usage) dayBounds() (string, string) {
	return time.Unix(int64(u.First), 0).Format(time.DateOnly), time.Unix(int64(u.Last), 0).Format(time.DateOnly)
}
func Frequent(entries []Entry, recorded []Usage, limit int) []Usage {
	type count struct {
		u                 Usage
		start, end        string
		overlap, distinct int64
	}
	byName := map[string]*count{}
	for _, r := range recorded {
		lo, hi := r.dayBounds()
		byName[r.Command] = &count{u: r, start: lo, end: hi}
	}
	for _, e := range entries {
		c := byName[e.Command]
		if c == nil {
			var unix float64
			layout := Clock
			if len(e.At) == 10 {
				layout = time.DateOnly
			}
			if t, err := time.ParseInLocation(layout, e.At, time.Local); err == nil {
				unix = float64(t.Unix())
			}
			c = &count{u: Usage{e.Command, unix, unix, 0}}
			byName[e.Command] = c
		}
		if c.start != "" && len(e.At) >= 10 && (e.At[:10] < c.start || e.At[:10] > c.end) {
			c.distinct++
		} else {
			c.overlap++
		}
	}
	result := make([]Usage, 0, len(byName))
	for _, v := range byName {
		v.u.Uses = v.distinct + max(v.u.Uses, v.overlap)
		result = append(result, v.u)
	}
	slices.SortFunc(result, func(a, b Usage) int {
		return cmp.Or(cmp.Compare(b.Uses, a.Uses), cmp.Compare(b.Last, a.Last), strings.Compare(b.Command, a.Command))
	})
	return result[:min(limit, 20, len(result))]
}
