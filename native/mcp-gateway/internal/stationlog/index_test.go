package stationlog

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTaskWindowProtectsWirelessLineAndKeepsMarkers(t *testing.T) {
	const stamp = "2026-01-05 09:30:00"
	const prefix = stamp + "  "
	r, _ := fixture(t, prefix+"before\n"+prefix+"nmcli device wifi connect sample password test-value\n"+prefix+"after\n")
	when, err := time.ParseInLocation(Clock, stamp, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	window, e := r.Interval(t.Context(), float64(when.Unix()), float64(when.Unix()))
	body, _ := window["data"].(string)
	if e != nil || strings.Contains(body, "test-value") || !strings.Contains(body, "before") || !strings.Contains(body, "after") {
		t.Fatal("incorrect wireless command preview", e)
	}
}

func TestTaskWindowHidesSplitWirelessEchoOnlyDuringCommand(t *testing.T) {
	const stamp = "2026-01-05 09:30:00"
	r, _ := fixture(t, stamp+"  before\n2026-01-05 09:30:01  first fragment\n"+
		"2026-01-05 09:30:02  second fragment\n2026-01-05 09:30:03  after\n")
	when, err := time.ParseInLocation(Clock, stamp, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	start := float64(when.Unix())
	window, err := r.Interval(t.Context(), start, start+3, [2]float64{start + 1.9, start + 2.1})
	body, _ := window["data"].(string)
	if err != nil || strings.Contains(body, "fragment") || !strings.Contains(body, "before") || !strings.Contains(body, "after") {
		t.Fatal("sensitive serial span or adjacent markers exposed incorrectly", err)
	}
}

func fixture(t *testing.T, content string) (Reader, []Boot) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "serial-20260105.log")
	if e := os.WriteFile(p, []byte(content), 0600); e != nil {
		t.Fatal(e)
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { root.Close() })
	files, e := Files(root)
	if e != nil {
		t.Fatal(e)
	}
	b, _, e := new(Index).Snapshot(t.Context(), root, files, func(string) bool { return true }, false)
	if e != nil {
		t.Fatal(e)
	}
	return Reader{root, files}, b
}

func TestBootWindowOnlyReadsIntersectingParts(t *testing.T) {
	r, _ := fixture(t, "_abcd_efgh_")
	f := r.Files[0].Name
	// The first file is deliberately unreadable. Even a very large prefix
	// must have no read or allocation cost when only the last page is needed.
	const prefix int64 = 1 << 32
	parts := []Part{{File: "missing", End: prefix}, {File: f, Start: 1, End: 5}, {File: f, Start: 6, End: 10}}
	for _, tc := range []struct {
		off, limit int64
		tail       bool
		want       string
		skipped    int64
	}{
		{prefix + 2, 4, false, "cdef", 0},
		{prefix, 4, false, "abcd", 0},
		{prefix + 4, 4, false, "efgh", 0},
		{0, 6, true, "cdefgh", prefix + 2},
		{prefix + 7, 6, true, "h", 0},
		{prefix + 8, 6, false, "", 0},
		{1<<63 - 1, 6, true, "", 0},
	} {
		page, err := r.BootWindow(parts, tc.off, tc.limit, tc.tail)
		start := tc.off + tc.skipped
		end := start + int64(len(tc.want))
		if err != nil || page["data"] != tc.want || page["size"] != prefix+8 || page["start_off"] != start ||
			page["off"] != end || page["more"] != (end < prefix+8) || page["truncated_bytes"] != tc.skipped {
			t.Fatal(tc, page, err)
		}
	}
	if _, err := r.BootWindow(parts, 0, 1, false); err == nil {
		t.Fatal("missing file within the requested window was ignored")
	}
	if page, err := r.BootWindow(nil, 0, 1024, true); err != nil || page["data"] != "" || page["off"] != int64(0) {
		t.Fatal(page, err)
	}
}

func TestArchivePreviewBackspace(t *testing.T) {
	const prefix = "2026-01-05 01:02:03  "
	for _, tt := range []struct{ raw, want string }{
		{"unchanged\r\n", "unchanged"},
		{"abc\b\bZ", "aZc"},
		{"abc\b", "abc"},
		{"\b\bA", "A"},
		{prefix + "\b\b\b \bok", prefix + "ok"},
		{"café\bE", "cafE"},
		{"\x1b[32m|\x1b[0m\bok\r", "ok"},
	} {
		if got := previewText([]byte(tt.raw)); got != tt.want {
			t.Errorf("previewText(%q) = %q, want %q", tt.raw, got, tt.want)
		}
	}
}

func TestArchiveSpinnerKeepsFileOffsets(t *testing.T) {
	const prefix = "2026-01-05 01:02:03  "
	header := prefix + "Linux version 6\n"
	label := prefix + "  8-bit Writes        : "
	line := label + " " + strings.Repeat("\b\\\b|\b/\b-", 210) + "\b \bok"
	raw := header + line + "\n" + prefix + "Done.\n"
	r, boots := fixture(t, raw)
	f := r.Files[0]
	parts := []Part{{File: f.Name, End: f.Size}}
	off := int64(len(header))
	next := off + int64(len(line)+1)
	check := func(name string, v Row, err error, i int) {
		t.Helper()
		if err != nil {
			t.Fatal(name, err)
		}
		lines := v["lines"].([]Row)
		if len(lines) <= i+1 || lines[i]["text"] != label+"ok" || lines[i]["off"] != off || lines[i+1]["off"] != next {
			t.Errorf("%s: expected final spinner status at %d and next line at %d", name, off, next)
		}
	}
	q := url.Values{"off": {fmt.Sprint(off)}, "complete": {"auto"}}
	full, err := r.Preview(parts, q, true)
	check("complete", full, err, 1)
	if full["lines"].([]Row)[2]["archive_off"] != next || full["range"].(Row)["size"] != int64(len(raw)) {
		t.Error("preview must use archive bytes for positions and size")
	}
	q.Del("complete")
	page, err := r.Preview(parts, q, true)
	check("page", page, err, 0)
	live, err := r.Live(f)
	check("tail", live, err, 1)
	found, err := r.Search(t.Context(), boots, url.Values{"q": {": ok"}}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if hits := found["results"].([]Row); len(hits) != 1 || hits[0]["file_off"] != off || hits[0]["excerpt"] != label+"ok" {
		t.Error("archive search must match the visible result and retain its original offset")
	}
	if body, err := r.Body(parts); err != nil || string(body) != raw {
		t.Fatal("archive bytes changed", err)
	}
	if window, err := r.Lines(f, off); err != nil || window["lines"].([]Row)[1]["text"] != line {
		t.Fatal("line window lost original progress updates", err)
	}
}

func TestSearchOverlappingClocks(t *testing.T) {
	s := "2026-01-05 00:00:00  Linux version 5\n2026-01-05 12:15:16  校验一Straße\n2026-01-05 10:10:20  校验二straße\n"
	r, b := fixture(t, s)
	q := url.Values{"q": {"STRASSE"}}
	m, e := r.Search(t.Context(), b, q, 0, 1)
	if e != nil || m["more"] != true || m["results"].([]Row)[0]["line"] != int64(2) {
		t.Fatal(m, e)
	}
	a := m["anchor"].(Row)
	q.Set("anchor_file", a["file"].(string))
	q.Set("anchor_off", fmt.Sprint(a["file_off"]))
	next, e := r.Search(t.Context(), b, q, 1, 1)
	if e != nil || next["more"] != false || next["results"].([]Row)[0]["line"] != int64(3) {
		t.Fatal(next, e)
	}
}

func TestBootHandoffs(t *testing.T) {
	rom := "2026-01-05 12:00:00  tail\x00sys: 0x200\n2026-01-05 12:00:00  ROM: usb download handler\n"
	loader := "2026-01-05 12:00:38  U-Boot SPL 2025.10\n2026-01-05 12:00:39  U-Boot 2025.10\n"
	handoff := "2026-01-05 12:13:48  Starting kernel ...\n"
	kernel := "2026-01-05 12:13:48  [    0.000000] Linux version 6.6\n"
	raw := rom + loader + handoff + kernel
	r, boots := fixture(t, raw+kernel)
	if len(boots) != 2 || boots[0].Marker != "Linux" || boots[1].Marker != "Boot ROM" {
		t.Fatalf("expected one complete boot and a Linux-only restart: %+v", boots)
	}
	b := boots[1]
	body, err := r.Body(b.Parts)
	if err != nil || string(body) != raw {
		t.Fatal("merged boot changed raw bytes", err)
	}
	meta, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	for i, off := range []int{0, len(rom), len(rom + loader + handoff)} {
		sum := sha256.Sum256([]byte(fmt.Sprintf("serial-20260105.log:%d", off)))
		id := fmt.Sprintf("boot-%x", sum[:8])
		if !b.Matches(id) || boots[0].Matches(id) || bytes.Contains(meta, []byte(id)) != (i == 0) {
			t.Fatal("incorrect identity", i, string(meta))
		}
		if data, err := r.Body(b.PartsFrom(id)); err != nil || string(data) != raw[off:] {
			t.Fatal("legacy cursor changed origin", i, err)
		}
	}
}

func TestBootHandoffBoundaries(t *testing.T) {
	for _, tc := range []struct {
		line, stamp, next string
		count             int
	}{
		{"Starting kernel ...", "12:59:50", "13:00:00", 1},
		{"<4>[   0.000000] Booting Linux on hartid 0", "12:59:59", "13:00:00", 1},
		{"\x1b[0mEFI stub: Booting Linux", "12:59:59", "13:00:00", 1},
		{"Starting kernel ...", "12:59:49", "13:00:00", 2},
		{"Starting kernel ...", "13:00:00", "13:00:01", 2},
		{"Starting kernel ...", "13:00:01", "13:00:00", 2},
		{"Starting kernel ...", "12:59:59", "11:59:59", 2},
		{"echo Starting kernel ...", "12:59:59", "13:00:00", 2},
		{"ROM: usb download handler", "12:59:59", "13:00:00", 2},
		{"console idle", "12:59:59", "13:00:00", 2},
	} {
		_, boots := fixture(t, fmt.Sprintf("2026-01-05 12:00:00  U-Boot 2025.10\n2026-01-05 %s  %s\n2026-01-05 %s  Linux version 6.6\n", tc.stamp, tc.line, tc.next))
		if len(boots) != tc.count {
			t.Fatalf("%+v: got %d", tc, len(boots))
		}
	}
}
func TestArchivePreviewContinuationAndLongLines(t *testing.T) {
	text := "2026-01-05 01:02:03  Linux version 6\n" + strings.Repeat("甲", 47000) + "\n" + strings.Repeat("单行\n", 360) + "last"
	r, b := fixture(t, text)
	data, e := r.Body(b[0].Parts)
	if e != nil || !bytes.Equal(data, []byte(text)) {
		t.Fatal("bytes changed", e)
	}
	q := url.Values{}
	var last int64
	var assembled strings.Builder
	for i := 0; i < 20; i++ {
		out, e := r.Preview(b[0].Parts, q, true)
		if e != nil {
			t.Fatal(e)
		}
		span := out["range"].(Row)
		if span["start"] != last || span["end"].(int64) <= last {
			t.Fatal(span)
		}
		last = span["end"].(int64)
		for _, row := range out["lines"].([]Row) {
			assembled.WriteString(row["text"].(string))
		}
		if out["next"] == nil {
			break
		}
		q.Set("after", fmt.Sprint(last))
	}
	if assembled.String() != strings.ReplaceAll(text, "\n", "") || last != int64(len(text)) {
		t.Fatal("split UTF-8 or page gap")
	}
	q.Set("q", "单行")
	result, e := r.Search(t.Context(), b, q, 356, 12)
	if e != nil || result["total"] != int64(360) {
		t.Fatal("search at block boundary", e)
	}
}
func TestArchiveReadPinAndProvenance(t *testing.T) {
	r, _ := fixture(t, "test")
	f := r.Files[0]
	if e := r.Root.Rename(f.Name, "retired.log"); e != nil {
		t.Fatal(e)
	}
	if e := r.Root.WriteFile(f.Name, []byte("replacement"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := f.Open(r.Root); e == nil {
		t.Fatal("accepted replaced file")
	}
	if _, e := Directory(r.Root, "."); e == nil {
		t.Fatal("root is not a board")
	}
	for _, name := range []string{"ssh-login.log", "serial-1234567890abcdef12345678-ssh-session.log", "abcdef123456-abcdef123456-ssh-x.log"} {
		if Kind(name) != "ssh" {
			t.Fatal(name)
		}
	}
}
func TestBootCompareSpansAndLineLimit(t *testing.T) {
	result, e := Compare([]byte("[0.1] boot\nvalue 甲\n"), []byte("[0.2] boot\nvalue 乙\nfailed\n"))
	if e != nil || len(result["clues"].([]Row)) != 1 || len(result["rows"].([]Row)) != 3 {
		t.Fatal(e)
	}
	changed := result["rows"].([]Row)[1]
	if changed["left_spans"].([]Row)[1]["text"] != "甲" || changed["right_spans"].([]Row)[1]["text"] != "乙" {
		t.Fatal(changed)
	}
	if _, e = Compare(bytes.Repeat([]byte("a\n"), 12001), nil); e == nil {
		t.Fatal("unbounded compare")
	}
}
