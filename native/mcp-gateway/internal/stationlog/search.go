package stationlog

import (
	"bufio"
	"bytes"
	"cmp"
	"container/heap"
	"context"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationshell"
	"golang.org/x/text/cases"
)

type location struct {
	at   string
	file int
	off  int64
}

func compare(a, b location) int {
	return cmp.Or(strings.Compare(a.at, b.at), cmp.Compare(a.file, b.file), cmp.Compare(a.off, b.off))
}

type hit struct {
	loc location
	row Row
}
type best []hit

func (b best) Len() int           { return len(b) }
func (b best) Less(i, j int) bool { return compare(b[i].loc, b[j].loc) < 0 }
func (b best) Swap(i, j int)      { b[i], b[j] = b[j], b[i] }
func (b *best) Push(x any)        { *b = append(*b, x.(hit)) }
func (b *best) Pop() any          { v := *b; n := len(v) - 1; *b = v[:n]; return v[n] }

func bounds(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if len(s) == 16 {
		s += ":00"
	}
	t, e := time.Parse("2006-01-02T15:04:05", s)
	if e != nil || len(s) != 19 || t.Year() == 0 {
		return "", ErrCursor
	}
	return t.Format(Clock), nil
}

func reverseLines(ctx context.Context, src io.ReaderAt, p Part, visit func(int64, int64, []byte) bool) error {
	at, index := p.End, p.Lines
	tail := []byte{}
	skipFinal := true
	for at > p.Start {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		left := max(p.Start, at-65536)
		data, e := block(src, left, at)
		if e != nil {
			return e
		}
		data = append(data, tail...)
		if skipFinal {
			data = bytes.TrimSuffix(data, []byte("\n"))
			skipFinal = false
		}
		for {
			i := bytes.LastIndexByte(data, '\n')
			if i < 0 {
				break
			}
			if !visit(left+int64(i+1), index, data[i+1:]) {
				return nil
			}
			index--
			data = data[:i]
		}
		tail, at = data, left
	}
	if p.End > p.Start {
		visit(at, index, tail)
	}
	return nil
}
func (r Reader) Search(ctx context.Context, boots []Boot, q url.Values, offset, limit int64) (Row, error) {
	query := strings.TrimSpace(q.Get("q"))
	since, e := bounds(q.Get("since"))
	if e != nil {
		return nil, e
	}
	until, e := bounds(q.Get("until"))
	if e != nil {
		return nil, e
	}
	count := q.Get("count")
	if len(query) == 0 || utf8.RuneCountInString(query) > 200 || until != "" && since > until || count != "" && count != "1" && count != "0" || limit < 1 || limit > 50 || offset < 0 || offset > 1<<31-1 {
		return nil, ErrCursor
	}
	result := Row{"query": query, "offset": offset, "more": false, "next_offset": nil}
	if q.Get("recent") == "1" && since == "" && until == "" {
		now := time.Now()
		since, until = now.AddDate(0, 0, -1).Format(Clock), now.Format(Clock)
		result["bounds"] = Row{"since": strings.Replace(since, " ", "T", 1), "until": strings.Replace(until, " ", "T", 1)}
	}
	order := map[string]int{}
	for i, f := range r.Files {
		order[f.Name] = len(r.Files) - i
	}
	unordered := len(boots) > 0 && boots[0].disordered
	anchored := q.Has("anchor_off") || q.Has("anchor_file")
	var top location
	if anchored {
		name := q.Get("anchor_file")
		off, e := cursorOffset(q, "anchor_off")
		f, ferr := Lookup(r.Files, name)
		if e != nil || ferr != nil || off >= f.Size {
			return nil, ErrCursor
		}
		result["anchor"] = Row{"file": name, "file_off": off}
		top = location{"", order[name], off}
		if unordered {
			for _, b := range boots {
				for _, p := range b.Parts {
					if name == p.File && p.Start <= off && off < p.End {
						raw, e := r.Read(Part{name, off, min(p.End, off+21), 0})
						if e != nil {
							return nil, e
						}
						top.at = b.Started
						if stamp.Match(raw) {
							top.at = string(raw[:19])
						}
					}
				}
			}
		}
	}
	fold := cases.Fold()
	needle := fold.String(query)
	var matched int64
	exact := true
	prefix := best{}
	stop := false
	for _, b := range boots {
		for _, p := range slices.Backward(b.Parts) {
			if anchored && !unordered && (order[p.File] != top.file || p.Start > top.off || top.off >= p.End) {
				continue
			}
			f, e := Lookup(r.Files, p.File)
			if e != nil {
				return nil, e
			}
			src, e := f.Open(r.Root)
			if e != nil {
				return nil, e
			}
			e = reverseLines(ctx, src, p, func(off, line int64, raw []byte) bool {
				if anchored && !unordered {
					if off > top.off {
						return true
					}
					anchored = false
				}
				at := ""
				if stamp.Match(raw) {
					at = string(raw[:19])
				}
				if (since != "" || until != "") && (at == "" || at < since || until != "" && at > until) {
					return true
				}
				loc := location{cmp.Or(at, b.Started), order[f.Name], off}
				if anchored && unordered && compare(loc, top) > 0 {
					return true
				}
				text := previewText(raw)
				normal := fold.String(text)
				pos := strings.Index(normal, needle)
				if pos < 0 {
					return true
				}
				matched++
				if !unordered {
					if matched <= offset {
						return true
					}
					if matched > offset+limit {
						if count != "1" {
							stop = true
							exact = false
							return false
						}
						return true
					}
				} else if int64(len(prefix)) >= offset+limit+1 && compare(loc, prefix[0].loc) <= 0 {
					return true
				}
				left := max(0, utf8.RuneCountInString(normal[:pos])-80)
				letters := []rune(text)
				excerpt := string(letters[min(left, len(letters)):min(len(letters), left+320)])
				if left > 0 {
					excerpt = "…" + excerpt
				}
				if left+320 < len(letters) {
					excerpt += "…"
				}
				item := hit{loc, Row{"id": b.ID, "number": b.Number, "at": at, "started": b.Started, "date": f.Date, "file": p.File, "line": line, "file_off": off, "excerpt": excerpt}}
				if unordered {
					if int64(len(prefix)) >= offset+limit+1 {
						prefix[0] = item
						heap.Fix(&prefix, 0)
					} else {
						heap.Push(&prefix, item)
					}
				} else {
					prefix = append(prefix, item)
				}
				return true
			})
			src.Close()
			if e != nil {
				return nil, e
			}
			if stop {
				break
			}
		}
		if stop {
			break
		}
	}
	if unordered {
		slices.SortFunc(prefix, func(a, b hit) int { return compare(b.loc, a.loc) })
		prefix = prefix[min(int64(len(prefix)), offset):min(int64(len(prefix)), offset+limit)]
	}
	out := make([]Row, 0, len(prefix))
	for _, m := range prefix {
		out = append(out, m.row)
	}
	result["results"] = out
	if matched > offset+limit {
		result["more"], result["next_offset"] = true, offset+limit
	}
	if exact {
		result["total"] = matched
	}
	if offset == 0 && result["anchor"] == nil && len(out) > 0 {
		result["anchor"] = Row{"file": out[0]["file"], "file_off": out[0]["file_off"]}
	}
	return result, nil
}

func protectedTimes(hidden [][2]float64) [][2]string {
	ranges := make([][2]string, len(hidden))
	for i, span := range hidden {
		ranges[i] = [2]string{time.Unix(int64(span[0]), 0).Format(Clock), time.Unix(int64(span[1]), 0).Format(Clock)}
	}
	return ranges
}

// Filter a complete, timestamped record before any paging or preview clipping.
// Wireless commands can echo across several otherwise innocuous lines.
func protectedTime(raw []byte, ranges [][2]string) bool {
	at := string(raw[:19])
	return slices.ContainsFunc(ranges, func(span [2]string) bool { return span[0] <= at && at <= span[1] })
}

func (r Reader) Interval(ctx context.Context, start, end float64, hidden ...[2]float64) (Row, error) {
	lo, hi := time.Unix(int64(start), 0).Format(Clock), time.Unix(int64(end), 0).Format(Clock)
	ranges := protectedTimes(hidden)
	limited := false
	var collected []byte
	for _, f := range slices.Backward(r.Files) {
		if f.Kind != "serial" || f.Date < lo[:10] || f.Date > hi[:10] {
			continue
		}
		src, e := f.Open(r.Root)
		if e != nil {
			return nil, e
		}
		pos := max(0, f.Size-16<<20)
		in := bufio.NewReaderSize(io.NewSectionReader(src, pos, f.Size-pos), 16384)
		if pos > 0 {
			limited = true
			_, _ = in.ReadSlice('\n')
		}
		for {
			if ctx.Err() != nil {
				src.Close()
				return nil, ctx.Err()
			}
			raw, e := in.ReadBytes('\n')
			if len(raw) >= 21 && raw[19] == ' ' && raw[20] == ' ' && lo <= string(raw[:19]) && string(raw[:19]) <= hi {
				if protectedTime(raw, ranges) || stationshell.WirelessCredentials(string(raw[21:])) {
					collected = append(collected, raw[:21]...)
					collected = append(collected, stationshell.HiddenWirelessCommand+"\n"...)
				} else {
					collected = append(collected, raw...)
				}
				if len(collected) > 512<<10 {
					limited = true
					collected = collected[len(collected)-(512<<10):]
				}
			}
			if e != nil {
				src.Close()
				if e != io.EOF {
					return nil, e
				}
				break
			}
		}
	}
	if limited && len(collected) > 0 {
		head := collected[:min(4, len(collected))]
		if bytes.IndexFunc(head, func(c rune) bool { return c < '0' || c > '9' }) >= 0 {
			collected = collected[bytes.IndexByte(collected, '\n')+1:]
		}
	}
	return Row{"data": string(collected), "from": start, "to": end, "limited": limited}, nil
}
