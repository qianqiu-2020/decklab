package stationlog

import (
	"bytes"
	"errors"
	"regexp"
	"slices"
	"strings"
)

const MaxCompare = 4 << 20

var (
	kernelTime = regexp.MustCompile(`^\[\s*\d+(?:\.\d+)?\]\s*`)
	clue       = regexp.MustCompile(`(?i)\b(?:error|failed?|panic|oops|timeout|timed out|segfault|I/O error|watchdog|resetting)\b`)
)

type span struct{ i, j, n int }
type change struct {
	tag                         string
	left, right, widthL, widthR int
}

// Align by longest contiguous match. Break ties by the earliest position on
// the left, then the right. Repeated boilerplate is allowed to extend a match
// but must not dominate the search for anchors in a long boot transcript.
func alignment[T comparable](a, b []T, frequent bool) []change {
	positions := map[T][]int{}
	for j, value := range b {
		positions[value] = append(positions[value], j)
	}
	if frequent && len(b) >= 200 {
		for v, p := range positions {
			if len(p) > len(b)/100+1 {
				delete(positions, v)
			}
		}
	}
	type area struct{ l, h, r, end int }
	stack := []area{{0, len(a), 0, len(b)}}
	matches := []span{}
	runs := make([]int, len(b)+1)
	ends := make([]int, len(b)+1)
	for len(stack) > 0 {
		z := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		clear(ends)
		best := span{z.l, z.r, 0}
		for x := z.l; x < z.h; x++ {
			for _, y := range slices.Backward(positions[a[x]]) {
				if y >= z.end {
					continue
				}
				if y < z.r {
					break
				}
				length := 1
				if y > z.r && x > z.l && ends[y] == x {
					length += runs[y]
				}
				runs[y+1], ends[y+1] = length, x+1
				if length > best.n || length == best.n && y+1-length < best.j && x+1-length == best.i {
					best = span{x + 1 - length, y + 1 - length, length}
				}
			}
		}
		for best.i > z.l && best.j > z.r && a[best.i-1] == b[best.j-1] {
			best.i--
			best.j--
			best.n++
		}
		for best.i+best.n < z.h && best.j+best.n < z.end && a[best.i+best.n] == b[best.j+best.n] {
			best.n++
		}
		if best.n == 0 {
			continue
		}
		matches = append(matches, best)
		if best.i > z.l && best.j > z.r {
			stack = append(stack, area{z.l, best.i, z.r, best.j})
		}
		if best.i+best.n < z.h && best.j+best.n < z.end {
			stack = append(stack, area{best.i + best.n, z.h, best.j + best.n, z.end})
		}
	}
	slices.SortFunc(matches, func(a, b span) int { return a.i - b.i })
	x, y := 0, 0
	ops := []change{}
	for _, m := range append(matches, span{len(a), len(b), 0}) {
		if x < m.i || y < m.j {
			tag := "replace"
			if x == m.i {
				tag = "insert"
			} else if y == m.j {
				tag = "delete"
			}
			ops = append(ops, change{tag, x, y, m.i - x, m.j - y})
		}
		if m.n > 0 {
			if n := len(ops); n > 0 && ops[n-1].tag == "equal" {
				ops[n-1].widthL += m.n
				ops[n-1].widthR += m.n
			} else {
				ops = append(ops, change{"equal", m.i, m.j, m.n, m.n})
			}
		}
		x, y = m.i+m.n, m.j+m.n
	}
	return ops
}

func inline(left, right string) ([]Row, []Row) {
	spans := [2][]Row{{}, {}}
	var data [2][]rune
	for i, s := range []string{left, right} {
		k := kernelTime.FindString(s)
		if k != "" {
			spans[i] = append(spans[i], Row{"text": k, "changed": false})
		}
		data[i] = []rune(s[len(k):])
	}
	a, b := data[0], data[1]
	var parts []change
	if int64(len(a))*int64(len(b)) > 1000000 {
		l, r, n := 0, 0, min(len(a), len(b))
		for l < n && a[l] == b[l] {
			l++
		}
		for r < n-l && a[len(a)-r-1] == b[len(b)-r-1] {
			r++
		}
		parts = []change{{"equal", 0, 0, l, l}, {"replace", l, l, len(a) - l - r, len(b) - l - r}, {"equal", len(a) - r, len(b) - r, r, r}}
	} else {
		parts = alignment(a, b, false)
	}
	for _, p := range parts {
		for i, t := range [][]rune{a[p.left : p.left+p.widthL], b[p.right : p.right+p.widthR]} {
			if len(t) > 0 {
				spans[i] = append(spans[i], Row{"text": string(t), "changed": p.tag != "equal"})
			}
		}
	}
	return spans[0], spans[1]
}

func comparisonLines(raw []byte) ([]string, []string, error) {
	if len(raw) > MaxCompare {
		return nil, nil, errors.New("boot log exceeds 4 MiB comparison limit")
	}
	var lines, norm []string
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	raw = bytes.ReplaceAll(raw, []byte("\r"), []byte("\n"))
	if len(raw) > 0 {
		for line := range bytes.SplitSeq(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n")) {
			if len(lines) >= 12000 {
				return nil, nil, errors.New("boot log has too many lines to compare")
			}
			s := strings.ToValidUTF8(string(stamp.ReplaceAll(line, nil)), "�")
			lines = append(lines, s)
			norm = append(norm, strings.TrimSpace(kernelTime.ReplaceAllString(s, "")))
		}
	}
	return lines, norm, nil
}
func Compare(before, after []byte) (Row, error) {
	left, a, e := comparisonLines(before)
	if e != nil {
		return nil, e
	}
	right, b, e := comparisonLines(after)
	if e != nil {
		return nil, e
	}
	rows, clues := []Row{}, []Row{}
	counts := map[string]int{"added": 0, "removed": 0, "changed": 0}
	truncated := false
	ops := alignment(a, b, true)
	for index, p := range ops {
		width := max(p.widthL, p.widthR)
		if p.tag != "equal" {
			key := "changed"
			if p.tag == "insert" {
				key = "added"
			} else if p.tag == "delete" {
				key = "removed"
			}
			counts[key] += width
			old := map[string]bool{}
			for _, s := range a[p.left : p.left+p.widthL] {
				old[s] = true
			}
			for j := p.right; j < p.right+p.widthR && len(clues) < 30; j++ {
				if !old[b[j]] && clue.MatchString(b[j]) {
					clues = append(clues, Row{"line": j + 1, "text": right[j]})
				}
			}
		}
		for k := 0; k < width; k++ {
			if p.tag == "equal" && !((index > 0 && k < 2) || (index+1 < len(ops) && k >= width-2)) {
				continue
			}
			if len(rows) >= 1500 {
				truncated = true
				break
			}
			row := Row{"type": p.tag, "left_no": nil, "right_no": nil, "left": "", "right": ""}
			x, y := p.left+k, p.right+k
			if k < p.widthL {
				row["left_no"], row["left"] = x+1, left[x]
			}
			if k < p.widthR {
				row["right_no"], row["right"] = y+1, right[y]
			}
			if p.tag == "replace" && k < p.widthL && k < p.widthR {
				row["left_spans"], row["right_spans"] = inline(left[x], right[y])
			}
			rows = append(rows, row)
		}
	}
	return Row{"counts": counts, "clues": clues, "rows": rows, "truncated": truncated, "left_lines": len(a), "right_lines": len(b)}, nil
}
