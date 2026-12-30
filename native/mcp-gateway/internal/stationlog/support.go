package stationlog

import (
	"bytes"
	"context"
	"strings"

	"decklab/mcp-gateway/internal/stationshell"
)

// SupportPage walks the original, pinned file sizes in chronological order.
// The cursor counts input bytes even for filtered lines. File.Open checks the
// original file identity, so a rotation never follows a replacement file.
// Bound the input scanned even if the task has no output in this page.
func (r Reader) SupportPage(ctx context.Context, after int64, lo, hi string, hidden [][2]float64) (Row, error) {
	const page = 256 << 10
	var size int64
	for _, f := range r.Files {
		if f.Kind != "serial" || f.Size < 0 {
			return nil, ErrMissing
		}
		size += f.Size
	}
	if after < 0 || after > size {
		return nil, ErrCursor
	}
	ranges := protectedTimes(hidden)
	var out strings.Builder
	var base int64
	next := after
	for _, f := range r.Files {
		start := next - base
		base += f.Size
		if start >= f.Size {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		src, err := f.Open(r.Root)
		if err != nil {
			return nil, err
		}
		end := min(f.Size, start+page)
		data, err := block(src, max(0, start-1), end)
		src.Close()
		if err != nil {
			return nil, err
		}
		if start > 0 {
			// Never start inside a filtered record, even on a hand-made cursor.
			if len(data) == 0 || data[0] != '\n' {
				return nil, ErrCursor
			}
			data = data[1:]
		}
		if end < f.Size {
			data = data[:bytes.LastIndexByte(data, '\n')+1]
			if len(data) == 0 {
				return nil, ErrCursor
			}
		}
		next += int64(len(data))
		for raw := range bytes.Lines(data) {
			line := bytes.TrimSuffix(raw, []byte{'\n'})
			if !stamp.Match(line) {
				// A legacy unframed line cannot be attributed to a task.
				if lo == "" {
					if len(ranges) > 0 || stationshell.SensitiveLogLine(string(line)) {
						out.WriteString(stationshell.HiddenSupportLine + "\n")
					} else {
						out.Write(raw)
					}
				}
				continue
			}
			if lo != "" && (string(line[:19]) < lo || string(line[:19]) > hi) {
				continue
			}
			if protectedTime(line, ranges) || stationshell.SensitiveLogLine(string(line[21:])) {
				out.Write(line[:21])
				out.WriteString(stationshell.HiddenSupportLine + "\n")
			} else {
				out.Write(raw)
			}
		}
		if end < f.Size || next-after >= page {
			break
		}
	}
	return Row{"data": out.String(), "next": next, "more": next < size}, nil
}
