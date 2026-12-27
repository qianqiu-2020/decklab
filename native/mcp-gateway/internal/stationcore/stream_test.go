//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationuart"
)

func TestRollingWindow(t *testing.T) {
	ctx := context.Background()
	w := newWindow(19)
	var all []byte
	for i := 0; i < 220; i++ {
		data := bytes.Repeat([]byte{byte(i)}, i%27)
		all = append(all, data...)
		w.append(data)
		for _, off := range []int64{0, 1, w.cursor(), w.cursor() - 5, math.MaxInt64} {
			for _, mode := range []string{"", "page", "tail"} {
				p := w.read(ctx, off, mode, 7, 0)
				base := int64(max(0, len(all)-19))
				head := int64(len(all))
				from := min(head, max(off, base))
				start, end := from, head
				if mode == "page" {
					end = min(head, start+7)
				}
				if mode == "tail" {
					start = max(from, end-7)
				}
				if p.Start != start || p.End != end || p.Head != head || p.More != (end < head) || p.Gap != (off > 0 && off < base) || p.Truncated != start-from || !bytes.Equal(p.Data, all[start:end]) {
					t.Fatalf("%d %s %d %+v", i, mode, off, p)
				}
			}
		}
	}
	joined := make(chan bool, 12)
	off := w.cursor()
	for range cap(joined) {
		go func() { p := w.read(ctx, off, "page", 4, time.Second); joined <- string(p.Data) == "wake" }()
	}
	w.append([]byte("wake"))
	for range cap(joined) {
		if !<-joined {
			t.Fatal("reader did not resume")
		}
	}
	w.close()
	w.append([]byte("late"))
	if w.cursor() != off+4 {
		t.Fatal("closed buffer received data")
	}
}

func TestDiskLogEncodingAndPrivacy(t *testing.T) {
	for _, v := range [][3]string{{"a/b #+", "eeprom-onie", "a%2Fb%20%23%2B"}, {"..", "device-tree", "%2E%2E"}, {"中~", "boot-marker", "_provisional/boot-marker/%E4%B8%AD~"}, {"name", "other", "_provisional/unknown/name"}} {
		s, e := stationpath.ArchiveComponent(v[0], v[1])
		if e != nil || filepath.ToSlash(s) != v[2] {
			t.Error(s, e)
		}
	}
	root, e := os.OpenRoot(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	l := serialLog{root: root, directory: "demo"}
	value := []byte("before\r\x1b[32m中文\x1b[0m\r\nSD_DATA=Zml4dHVyZQ==\n__decklab_transfer=private\nprintf %s " + strings.Repeat("x", 90) + " | base64 -d\nfinal")
	for _, b := range value {
		l.append([]byte{b})
	}
	l.close()
	body, e := root.ReadFile(l.name)
	if e != nil || !bytes.Contains(body, []byte("  中文\n")) || bytes.Contains(body, []byte("private")) || bytes.Contains(body, []byte("Zml4dHVy")) || bytes.Count(body, []byte("[base64 omitted]")) != 2 || bytes.Count(body, []byte("\n")) != 4 {
		t.Errorf("%s %v", body, e)
	}
	status := l.snapshot()
	if len(status.Recent) != 3 || status.Recent[2].Text != "final" || status.Error != "" {
		t.Fatal(status)
	}
	root.Close()
	l.append([]byte("still here\n"))
	if s := l.snapshot(); s.Error == "" || s.Recent[2].Text != "still here" {
		t.Fatal(s)
	}
}
func TestHandoffRejectsInvalidLoginBanner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "handoff.json")
	for _, hint := range []string{`{"family":"bianbu","observed":101}`, `{"family":"debian","observed":0}`, `{"family":"custom","observed":99}`} {
		raw := fmt.Sprintf(`{"version":1,"boot_id":"boot","created":100,"connections":[{"by_path":"usb-a","dev":"demo","serial":"demo","identity":[4,5,6],"login_banner":%s}]}`, hint)
		if e := os.WriteFile(path, []byte(raw), 0600); e != nil {
			t.Fatal(e)
		}
		h, e := readHandoff(path, 105, 90, "boot")
		if e != nil || h.byPath["usb-a"].Serial != "demo" || h.byPath["usb-a"].Banner != nil {
			t.Fatal("invalid observation changed the handoff or was accepted")
		}
	}
}

func TestHandoffPreviousFormatAndRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "handoff.json")
	p := stationuart.Port{Key: "usb-a", Device: "demo", Identity: [3]uint64{4, 5, 6}}
	for _, tick := range []string{"", `,"monotonic":10`} {
		initial := fmt.Sprintf(`{"version":1,"boot_id":"boot","created":100,"connections":[{"by_path":"usb-a","dev":"demo","serial":"demo","identity":[4,5,6]}]%s}`, tick)
		if e := os.WriteFile(path, []byte(initial), 0600); e != nil {
			t.Fatal(e)
		}
		record, e := readHandoff(path, 180, 90, "boot")
		if e != nil {
			t.Fatal(e)
		}
		if _, ok := record.match(p, 220, 130); !ok {
			t.Error("eligible record rejected")
		}
		p.Identity[0]++
		if _, ok := record.match(p, 220, 130); ok {
			t.Error("reused device")
		}
		p.Identity[0]--
		if record.eligible(219, 131) || record.eligible(221, 110) || record.eligible(99, 110) {
			t.Error("extended eligibility")
		}
		record, e = readHandoff(path, 221, 131, "boot")
		if e != nil || record.eligible(110, 25) {
			t.Fatal(e)
		}
		raw, _ := os.ReadFile(path)
		var stale restartRecord
		if json.Unmarshal(raw, &stale) != nil || stale.Version != 2 {
			t.Fatal("missing stale marker")
		}
		r, e := readHandoff(path, 110, 25, "boot")
		if e != nil || r.eligible(110, 25) || r.byPath["usb-a"].Serial != "demo" {
			t.Fatal("stale marker lost")
		}
	}
	if !sameBoot("windows:123", "windows:152", true) || sameBoot("windows:123", "windows:154", true) || sameBoot("", "", false) {
		t.Error("boot identity")
	}
	if e := saveHandoff(path, []priorConnection{{Key: p.Key, Device: p.Device, Serial: "first", Identity: p.Identity[:]}}); e != nil {
		t.Fatal(e)
	}
	r, e := readHandoff(path, epoch(), uptime(), bootID())
	if e != nil || r.file == nil {
		t.Fatal(e)
	}
	if e := saveHandoff(path, []priorConnection{{Key: p.Key, Device: p.Device, Serial: "replacement", Identity: p.Identity[:]}}); e != nil {
		t.Fatal(e)
	}
	if r.consume() == nil {
		t.Error("consumed replacement")
	}
}
