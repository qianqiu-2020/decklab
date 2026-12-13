// Package stationlog reads append-only station logs through an already scoped
// directory. Positions always refer to the original bytes, never rendered text.
package stationlog

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type Row = map[string]any
type File struct {
	Name  string  `json:"name"`
	Date  string  `json:"date"`
	Kind  string  `json:"kind"`
	Size  int64   `json:"size"`
	Mtime float64 `json:"mtime"`
	Alias string  `json:"alias"`
	info  os.FileInfo
}

type Part struct {
	File              string
	Start, End, Lines int64
}
type LegacyStart struct {
	ID, File string
	Off      int64
}
type Boot struct {
	ID         string        `json:"id"`
	Number     int           `json:"number"`
	Started    string        `json:"started"`
	Ended      string        `json:"ended"`
	Marker     string        `json:"marker"`
	Files      int           `json:"files"`
	Dates      []string      `json:"dates"`
	CrossDay   bool          `json:"cross_day"`
	Size       int64         `json:"size"`
	StartFile  string        `json:"start_file"`
	StartOff   int64         `json:"start_off"`
	Alias      string        `json:"alias"`
	Parts      []Part        `json:"-"`
	Legacy     []LegacyStart `json:"-"`
	disordered bool
}

func (b *Boot) Matches(id string) bool {
	return b.ID == id || slices.ContainsFunc(b.Legacy, func(p LegacyStart) bool { return p.ID == id })
}

// Old links and MCP cursors count bytes from the requested banner. The list
// and search index use the full boot, while a saved cursor keeps its origin.
func (b *Boot) PartsFrom(id string) []Part {
	if id == b.ID {
		return b.Parts
	}
	for _, p := range b.Legacy {
		if p.ID != id {
			continue
		}
		for i, part := range b.Parts {
			if part.File == p.File && part.Start <= p.Off && p.Off < part.End {
				parts := slices.Clone(b.Parts[i:])
				parts[0].Start = p.Off
				return parts
			}
		}
	}
	return nil
}

func bootID(name string, off int64) string {
	id := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", name, off)))
	return fmt.Sprintf("boot-%x", id[:8])
}

const Clock = "2006-01-02 15:04:05"

const (
	firmwareHandoff = "firmware handoff"
	kernelHandoff   = "kernel handoff"
)

var (
	day       = regexp.MustCompile(`(\d{4})(\d\d)(\d\d)\.log$`)
	kind      = regexp.MustCompile(`^(?:(?:serial-[0-9a-f]{24}|[0-9a-f]{12}(?:[0-9a-f]{12})?)-)*(ssh|adb)-`)
	stamp     = regexp.MustCompile(`^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d)  `)
	paint     = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07]*(?:\x07|\x1b\\))`)
	csi       = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	bootKinds = []struct {
		test  *regexp.Regexp
		label string
	}{
		{regexp.MustCompile(`(?i)(?:^|\x00)sys:\s*0x[0-9a-f]+`), "Boot ROM"},
		{regexp.MustCompile(`(?i)^U-Boot SPL \d{4}\.\d{2}`), "U-Boot SPL"},
		{regexp.MustCompile(`(?i)^U-Boot \d{4}\.\d{2}`), "U-Boot"},
		{regexp.MustCompile(`(?i)^(?:<\d+>)?(?:\[\s*\d+(?:\.\d+)?\]\s*)?Linux version \d`), "Linux"},
		{regexp.MustCompile(`(?i)^(?:ROM: usb download handler|fastboot_handle_command: continue)\b`), firmwareHandoff},
		{regexp.MustCompile(`(?i)^(?:Starting kernel \.\.\.|EFI stub: Booting Linux\b|(?:<\d+>)?\[\s*0(?:\.0+)?\]\s*Booting Linux on\b)`), kernelHandoff},
	}
	ErrMissing = errors.New("log unavailable")
	ErrCursor  = errors.New("invalid archive cursor")
)

// Directory uses OpenRoot for each component. Never follow a link from a
// pending attachment or board to a neighbouring archive.
func Directory(base *os.Root, path string) (*os.Root, error) {
	if path == "" || path == "." || !filepath.IsLocal(path) || filepath.Clean(path) != path {
		return nil, ErrMissing
	}
	current := base
	for _, name := range strings.Split(path, string(filepath.Separator)) {
		fi, e := current.Lstat(name)
		if e != nil || !fi.IsDir() {
			if current != base {
				current.Close()
			}
			if errors.Is(e, os.ErrNotExist) {
				return nil, e
			}
			return nil, ErrMissing
		}
		child, e := current.OpenRoot(name)
		if current != base {
			current.Close()
		}
		if e != nil {
			return nil, e
		}
		info, e := child.Stat(".")
		if e != nil || !os.SameFile(info, fi) {
			child.Close()
			return nil, ErrMissing
		}
		current = child
	}
	return current, nil
}
func Kind(name string) string {
	if match := kind.FindStringSubmatch(name); match != nil {
		return match[1]
	}
	return "serial"
}
func Files(root *os.Root) ([]File, error) {
	if root == nil {
		return []File{}, nil
	}
	dir, e := root.Open(".")
	if e != nil {
		return nil, e
	}
	defer dir.Close()
	names, e := dir.Readdirnames(-1)
	if e != nil {
		return nil, e
	}
	files := make([]File, 0, len(names))
	for _, name := range names {
		if !strings.HasSuffix(name, ".log") {
			continue
		}
		info, e := root.Lstat(name)
		if e != nil || !info.Mode().IsRegular() {
			continue
		}
		f := File{Name: name, Kind: Kind(name), Size: info.Size(), Mtime: float64(info.ModTime().Unix()) + float64(info.ModTime().Nanosecond())/1e9, info: info}
		if m := day.FindStringSubmatch(name); m != nil {
			f.Date = strings.Join(m[1:], "-")
		}
		files = append(files, f)
	}
	slices.SortFunc(files, func(a, b File) int {
		return cmp.Or(strings.Compare(b.Date, a.Date), cmp.Compare(b.Mtime, a.Mtime), strings.Compare(b.Name, a.Name))
	})
	return files, nil
}
func Lookup(files []File, name string) (File, error) {
	for _, f := range files {
		if f.Name == name {
			return f, nil
		}
	}
	return File{}, ErrMissing
}
func (f File) Open(root *os.Root) (*os.File, error) {
	if f.info == nil || root == nil {
		return nil, ErrMissing
	}
	fi, e := root.Lstat(f.Name)
	if e != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, f.info) {
		return nil, ErrMissing
	}
	src, e := root.Open(f.Name)
	if e != nil {
		return nil, e
	}
	current, e := src.Stat()
	if e != nil || !os.SameFile(current, fi) || current.Size() < f.Size {
		src.Close()
		return nil, ErrMissing
	}
	return src, nil
}

type point struct {
	at, marker string
	off, line  int64
	index      int
}
type snapshot struct {
	file          File
	resume, lines int64
	markers       []point
	last          string
	low, high     string
	disordered    bool
	entries       []Entry
}
type Index struct {
	mu    sync.Mutex
	files map[string]snapshot
}

// A growing file is re-read only from its last complete newline. A replaced
// or truncated file invalidates both command and boot indexes.
func (i *Index) read(ctx context.Context, root *os.Root, f File, allow func(string) bool) (snapshot, error) {
	prev := i.files[f.Name]
	s := snapshot{file: f}
	if prev.file.info != nil && os.SameFile(prev.file.info, f.info) {
		if f.Size == prev.file.Size && f.info.ModTime().Equal(prev.file.info.ModTime()) {
			return prev, nil
		}
		if f.Size > prev.file.Size {
			s = prev
			s.file = f
		}
	}
	fd, e := f.Open(root)
	if e != nil {
		return s, e
	}
	defer fd.Close()
	reader := bufio.NewReaderSize(io.NewSectionReader(fd, s.resume, f.Size-s.resume), 65536)
	for s.resume < f.Size {
		if ctx.Err() != nil {
			return s, ctx.Err()
		}
		b, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			b = bytes.Clone(b)
			for errors.Is(err, bufio.ErrBufferFull) {
				if ctx.Err() != nil {
					return s, ctx.Err()
				}
				var part []byte
				part, err = reader.ReadSlice('\n')
				b = append(b, part...)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return s, err
		}
		if f.Kind == "serial" {
			payload, at := b, ""
			if stamp.Match(b) {
				at = string(b[:19])
				if s.last > at {
					s.disordered = true
				}
				if s.low == "" || at < s.low {
					s.low = at
				}
				s.high = max(s.high, at)
				s.last = at
				payload = b[21:]
			}
			if kind := marker(payload); kind != "" {
				s.markers = append(s.markers, point{at, kind, s.resume, s.lines, 0})
			}
		}
		if entry, ok := parseCommand(b, f, s.resume, allow); ok {
			s.entries = append(s.entries, entry)
		}
		s.resume += int64(len(b))
		s.lines++
	}
	i.files[f.Name] = s
	return s, nil
}

func marker(payload []byte) string {
	if bytes.IndexByte(payload, 27) >= 0 {
		payload = csi.ReplaceAll(payload, nil)
	}
	payload = bytes.TrimLeft(payload, " \t\r\x00")
	if len(payload) == 0 {
		return ""
	}
	switch payload[0] {
	case 's', 'S', 'U', 'u', '<', '[', 'L', 'l', 'R', 'r', 'F', 'f', 'E', 'e':
	default:
		if bytes.IndexByte(payload, 0) < 0 {
			return ""
		}
	}
	for _, m := range bootKinds {
		if m.test.Match(payload) {
			return m.label
		}
	}
	return ""
}

// A user can pause in the ROM downloader or the loader menu. Extend the
// ordinary banner window only with a handoff between two forward stages.
// The second return value identifies a formerly independent segment.
func chain(previous, current point, handoff string) (same, extended bool) {
	if current.marker == "Boot ROM" || previous.marker == "" || previous.marker == "Linux" {
		return false, false
	}
	interval := 10 * time.Second
	switch current.marker {
	case "Linux":
		interval = 120 * time.Second
	case "U-Boot":
		if previous.marker != "Boot ROM" && previous.marker != "U-Boot SPL" {
			return false, false
		}
	case "U-Boot SPL":
		if previous.marker != "Boot ROM" {
			return false, false
		}
	}
	t, e := time.ParseInLocation(Clock, current.at, time.Local)
	u, f := time.ParseInLocation(Clock, previous.at, time.Local)
	if e != nil || f != nil || t.Before(u) || t.Sub(u) > time.Hour {
		return false, false
	}
	if t.Sub(u) <= interval {
		return true, false
	}
	h, err := time.ParseInLocation(Clock, handoff, time.Local)
	if err != nil || h.Before(u) || h.After(t) || current.marker == "Linux" && t.Sub(h) > 10*time.Second {
		return false, false
	}
	return true, true
}

func (i *Index) Snapshot(ctx context.Context, root *os.Root, files []File, allow func(string) bool, commands bool) ([]Boot, []Entry, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.files == nil {
		i.files = map[string]snapshot{}
	}
	for key := range i.files {
		if _, e := Lookup(files, key); e != nil {
			delete(i.files, key)
		}
	}
	var series []snapshot
	var points []point
	legacy := make(map[int][]LegacyStart)
	entries := []Entry{}
	var prior point
	var firmware, kernel string
	last, high := "", ""
	unordered := false
	for _, f := range slices.Backward(files) {
		if !commands && f.Kind != "serial" {
			continue
		}
		s, e := i.read(ctx, root, f, allow)
		if e != nil {
			return nil, nil, e
		}
		if commands {
			entries = append(entries, s.entries...)
		}
		if f.Kind != "serial" {
			continue
		}
		if s.last != "" {
			last = s.last
		}
		if s.disordered || s.low != "" && high > s.low {
			unordered = true
		}
		high = max(high, s.high)
		for _, p := range s.markers {
			p.index = len(series)
			handoff := firmware
			switch p.marker {
			case firmwareHandoff, kernelHandoff:
				if _, err := time.ParseInLocation(Clock, p.at, time.Local); err == nil {
					if p.marker == firmwareHandoff {
						firmware = p.at
					} else {
						kernel = p.at
					}
				}
				continue
			case "Linux":
				handoff = kernel
			}
			if same, extended := chain(prior, p, handoff); !same {
				points = append(points, p)
			} else if extended {
				n := len(points) - 1
				legacy[n] = append(legacy[n], LegacyStart{bootID(f.Name, p.off), f.Name, p.off})
			}
			prior = p
			firmware, kernel = "", ""
		}
		series = append(series, s)
	}
	if commands {
		sortEntries(entries)
	}
	boots := make([]Boot, 0, len(points))
	for n, p := range points {
		name := series[p.index].file.Name
		b := Boot{disordered: unordered, ID: bootID(name, p.off), Legacy: legacy[n], Number: n + 1, Started: p.at, Ended: last, Marker: p.marker, StartFile: name, StartOff: p.off, Dates: []string{}}
		var line int64
		for j := p.index; j < len(series); j++ {
			s := series[j]
			start, end, first, lines := int64(0), s.file.Size, int64(0), s.lines
			if s.resume < s.file.Size {
				lines++
			}
			if j == p.index {
				start, first = p.off, p.line
			}
			final := n+1 < len(points) && j == points[n+1].index
			if final {
				q := points[n+1]
				end, lines, b.Ended = q.off, q.line, q.at
			}
			if end > start {
				line += lines - first
				b.Parts = append(b.Parts, Part{s.file.Name, start, end, line})
				b.Size += end - start
				if d := s.file.Date; d != "" && !slices.Contains(b.Dates, d) {
					b.Dates = append(b.Dates, d)
				}
			}
			if final {
				break
			}
		}
		b.CrossDay, b.Files = len(b.Dates) > 1, len(b.Parts)
		boots = append(boots, b)
	}
	slices.Reverse(boots)
	return boots, entries, nil
}
