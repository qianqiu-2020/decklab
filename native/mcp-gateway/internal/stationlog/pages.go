package stationlog

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type Reader struct {
	Root  *os.Root
	Files []File
}

func listingSlice[T any](rows []T, offset, limit int) []T {
	start := min(offset, len(rows))
	return rows[start : start+min(limit, len(rows)-start)]
}

// ListingPage applies one offset independently to the three newest-first
// indexes, after authorization. An exhausted index stays empty on later pages.
// The MCP adapter also uses this for older collectors returning the full list.
func ListingPage[B, F, C any](r Row, boots []B, files []F, connections []C, offset, limit int) {
	r["view"], r["offset"], r["limit"] = "page", offset, limit
	r["boots"] = listingSlice(boots, offset, limit)
	r["files"] = listingSlice(files, offset, limit)
	r["connections"] = listingSlice(connections, offset, limit)
	r["totals"] = Row{"boots": len(boots), "files": len(files), "connections": len(connections)}
	more := max(len(boots), len(files), len(connections))-offset > limit
	r["more"] = more
	if more {
		r["next_offset"] = offset + limit
	}
}

func (r Reader) open(name string) (*os.File, error) {
	f, e := Lookup(r.Files, name)
	if e != nil {
		return nil, e
	}
	return f.Open(r.Root)
}

func block(src io.ReaderAt, start, end int64) ([]byte, error) {
	if start < 0 || end < start {
		return nil, ErrCursor
	}
	data, err := io.ReadAll(io.NewSectionReader(src, start, end-start))
	if err == nil && int64(len(data)) != end-start {
		return nil, io.ErrUnexpectedEOF
	}
	return data, err
}
func (r Reader) Read(p Part) ([]byte, error) {
	f, e := r.open(p.File)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	return block(f, p.Start, p.End)
}
func (r Reader) Body(parts []Part) ([]byte, error) {
	var data []byte
	for _, p := range parts {
		b, e := r.Read(p)
		if e != nil {
			return nil, e
		}
		data = append(data, b...)
	}
	return data, nil
}

// BootRange is relative to the requested banner, even for an old boot ID.
// Keep a cursor beyond EOF unchanged rather than silently replaying bytes.
func BootRange(size, offset, limit int64, tail bool) (int64, int64) {
	if tail {
		offset = max(offset, size-limit)
	}
	return offset, offset + min(limit, max(0, size-offset))
}

// BootWindow reads only the portions of the daily log files touched by this
// page. A boot may span midnight or begin partway through the first file.
func (r Reader) BootWindow(parts []Part, offset, limit int64, tail bool) (Row, error) {
	var size int64
	for _, p := range parts {
		size += p.End - p.Start
	}
	start, end := BootRange(size, offset, limit, tail)
	data := make([]byte, 0, end-start)
	var base int64
	for _, p := range parts {
		if base >= end {
			break
		}
		next := base + (p.End - p.Start)
		if start < next {
			from := p.Start + (max(start, base) - base)
			to := p.Start + (min(end, next) - base)
			p.Start, p.End = from, to
			b, err := r.Read(p)
			if err != nil {
				return nil, err
			}
			data = append(data, b...)
		}
		base = next
	}
	result := Body(data, start, size)
	result["truncated_bytes"] = start - offset
	return result, nil
}

func Body(data []byte, start, size int64) Row {
	end := start + int64(len(data))
	return Row{"data": string(data), "data_b64": base64.StdEncoding.EncodeToString(data), "start_off": start, "off": end, "size": size, "more": end < size}
}

// A progress indicator can overwrite the same character hundreds of times.
// Backspace moves the cursor without erasing, and can't reach the collector's timestamp.
func previewText(raw []byte) string {
	text := lineText(raw)
	if !strings.ContainsRune(text, '\b') {
		return text
	}
	prefix := stamp.FindString(text)
	var cells []rune
	pos := 0
	for _, ch := range text[len(prefix):] {
		if ch == '\b' {
			pos = max(0, pos-1)
			continue
		}
		if pos == len(cells) {
			cells = append(cells, ch)
		} else {
			cells[pos] = ch
		}
		pos++
	}
	return prefix + string(cells)
}

func rows(raw []byte, left int64, format func([]byte) string) []Row {
	out := []Row{}
	if len(raw) == 0 {
		return out
	}
	for line := range bytes.SplitSeq(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n")) {
		out = append(out, Row{"off": left, "text": format(line)})
		left += int64(len(line) + 1)
	}
	return out
}
func (r Reader) Lines(f File, anchor int64) (Row, error) {
	if anchor < 0 || anchor > max(0, f.Size-1) {
		return nil, ErrCursor
	}
	left := max(0, anchor-8192)
	b, e := r.Read(Part{f.Name, max(0, left-1), min(f.Size, left+32768), 0})
	if e != nil {
		return nil, e
	}
	starts := left == 0 || b[0] == '\n'
	if left > 0 {
		b = b[1:]
	}
	out := rows(b, left, lineText)
	res := Row{"file": f.Name, "lines": out, "focus": nil, "previous_off": nil, "next_off": nil}
	if len(out) == 0 {
		return res, nil
	}
	focus := 0
	for i, r := range out {
		if r["off"].(int64) <= anchor {
			focus = i
		}
	}
	first, last := max(0, focus-14), min(len(out), focus+43)
	pos, next := out[first]["off"].(int64), left+int64(len(b))
	if pos > 0 {
		res["previous_off"] = pos - 1
	}
	if last < len(out) {
		next = out[last]["off"].(int64)
	}
	if next < f.Size {
		res["next_off"] = next
	}
	if !starts {
		out[0]["off"] = nil
	}
	res["focus"], res["lines"] = out[focus]["off"], out[first:last]
	return res, nil
}
func (r Reader) complete(parts []Part) ([]Row, bool, error) {
	var total int64
	var count int
	var rowsOut = []Row{}
	for _, p := range parts {
		if p.End-p.Start+total > 512<<10 {
			return nil, false, nil
		}
		b, e := r.Read(p)
		if e != nil {
			return nil, false, e
		}
		count += bytes.Count(b, []byte("\n"))
		if len(b) > 0 && b[len(b)-1] != '\n' {
			count++
		}
		if count > 4096 {
			return nil, false, nil
		}
		for _, row := range rows(b, p.Start, previewText) {
			row["file"], row["archive_off"] = p.File, total+row["off"].(int64)-p.Start
			rowsOut = append(rowsOut, row)
		}
		total += p.End - p.Start
	}
	return rowsOut, true, nil
}
func continuation(b byte) bool { return b&0xc0 == 0x80 }
func (r Reader) page(p Part, off int64, before, seek bool) ([]Row, int64, int64, error) {
	start, end := p.Start, p.End
	if off < 0 {
		off = start
		if before {
			off = end
		}
	}
	src, e := r.open(p.File)
	if e != nil {
		return nil, 0, 0, e
	}
	defer src.Close()
	if seek {
		off = min(off, end)
		before = off == end
		if start < off && off < end {
			left := max(start, off-32768)
			data, e := block(src, left, off)
			if e != nil {
				return nil, 0, 0, e
			}
			if i := bytes.LastIndexByte(data, '\n'); i >= 0 || left == start {
				off = left + int64(i) + 1
			} else {
				prefix, e := block(src, off, min(off+3, end))
				if e != nil {
					return nil, 0, 0, e
				}
				for _, c := range prefix {
					if !continuation(c) {
						break
					}
					off++
				}
			}
		}
	}
	if off < start || off > end {
		return nil, 0, 0, ErrCursor
	}
	left, right := off, min(end, off+32768)
	if before {
		left, right = max(start, off-32768), off
	}
	raw, e := block(src, left, right)
	if e != nil {
		return nil, 0, 0, e
	}
	if before && left > start {
		for n := 0; n < 3 && len(raw) > 0 && continuation(raw[0]); n++ {
			left++
			raw = raw[1:]
		}
		if i := bytes.IndexByte(raw, '\n'); i >= 0 && i+1 < len(raw) {
			left += int64(i + 1)
			raw = raw[i+1:]
		}
	} else if !before && right < end && len(raw) > 0 {
		if i := bytes.LastIndexByte(raw, '\n'); i >= 0 {
			raw = raw[:i+1]
		} else {
			one := make([]byte, 1)
			if _, e = src.ReadAt(one, right); e != nil {
				return nil, 0, 0, e
			}
			if continuation(one[0]) {
				cut := len(raw) - 1
				for cut > max(0, len(raw)-3) && continuation(raw[cut]) {
					cut--
				}
				raw = raw[:cut]
			}
		}
	}
	out := rows(raw, left, previewText)
	right = left + int64(len(raw))
	if len(out) > 128 {
		if before {
			out = out[len(out)-128:]
			left = out[0]["off"].(int64)
		} else {
			right = out[128]["off"].(int64)
			out = out[:128]
		}
	}
	return out, left, right, nil
}
func (r Reader) Live(f File) (Row, error) {
	out, left, _, e := r.page(Part{File: f.Name, End: f.Size}, -1, true, false)
	if e != nil {
		return nil, e
	}
	if len(out) > 0 && left > 0 {
		prev, e := r.Read(Part{f.Name, left - 1, left, 0})
		if e != nil {
			return nil, e
		}
		if prev[0] != '\n' {
			out = out[1:]
		}
	}
	return Row{"file": f.Name, "lines": out, "end": f.Size}, nil
}
func cursorOffset(q url.Values, key string) (int64, error) {
	n, e := strconv.ParseInt(q.Get(key), 10, 64)
	if e != nil || n < 0 {
		return -1, ErrCursor
	}
	return n, nil
}
func (r Reader) Preview(parts []Part, q url.Values, current bool) (Row, error) {
	result := Row{"previous": nil, "next": nil, "lines": []Row{}, "file": "", "range": Row{"size": 0, "start": 0, "end": 0}}
	if q.Has("tail") || q.Has("after") {
		result["current"] = current
	}
	if len(parts) == 0 {
		return result, nil
	}
	bases := make([]int64, len(parts)+1)
	for n, p := range parts {
		bases[n+1] = bases[n] + p.End - p.Start
	}
	total := bases[len(parts)]
	seek, advance, tail, before := q.Has("seek"), q.Has("after"), q.Get("tail") == "1", q.Get("before") == "1"
	index, off := 0, int64(-1)
	if seek || advance {
		key := "after"
		if seek {
			key = "seek"
		}
		pos, e := cursorOffset(q, key)
		if e != nil {
			return nil, e
		}
		if pos > total {
			if !seek {
				return nil, ErrCursor
			}
			pos = total
		}
		for index+1 < len(parts) && pos >= bases[index+1] {
			index++
		}
		off = parts[index].Start + pos - bases[index]
	} else if tail {
		index = len(parts) - 1
	} else {
		if name := q.Get("file"); name != "" {
			for index < len(parts) && parts[index].File != name {
				index++
			}
			if index == len(parts) {
				return nil, ErrCursor
			}
		}
		if q.Has("off") {
			n, e := cursorOffset(q, "off")
			if e != nil {
				return nil, e
			}
			off = n
		}
	}
	p := parts[index]
	result["file"] = p.File
	if q.Get("complete") == "auto" && !seek && !advance && !before {
		if off >= 0 && (off < p.Start || off > p.End) {
			return nil, ErrCursor
		}
		if all, ok, e := r.complete(parts); e != nil {
			return nil, e
		} else if ok {
			result["complete"], result["lines"], result["range"] = true, all, Row{"start": 0, "end": total, "size": total}
			return result, nil
		}
	}
	lines, start, end, e := r.page(p, off, tail || before, seek)
	if e != nil {
		return nil, e
	}
	base := bases[index] - p.Start
	result["lines"], result["range"] = lines, Row{"start": base + start, "end": base + end, "size": total}
	if start > p.Start {
		result["previous"] = Row{"file": p.File, "off": start, "before": "1"}
	} else if index > 0 {
		prev := parts[index-1]
		result["previous"] = Row{"file": prev.File, "off": prev.End, "before": "1"}
	}
	if end < p.End {
		result["next"] = Row{"file": p.File, "off": end}
	} else if index+1 < len(parts) {
		next := parts[index+1]
		result["next"] = Row{"file": next.File, "off": next.Start}
	}
	return result, nil
}
