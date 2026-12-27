//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationlog"
)

func datedFixture(t *testing.T, dir, name, content string) string {
	t.Helper()
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, name)
	if e := os.WriteFile(path, []byte(content), 0600); e != nil {
		t.Fatal(e)
	}
	then := time.Date(2003, 1, 5, 0, 0, 0, 0, time.Local)
	if e := os.Chtimes(path, then, then); e != nil {
		t.Fatal(e)
	}
	return path
}

func TestSettingsRetentionPreservesMarksWritersAndBoots(t *testing.T) {
	t.Setenv("DECKLAB_LOG_RETENTION_DAYS", "0")
	f := apiStation(t, false)
	dir := filepath.Join(f.s.logs.Name(), f.a.board.archive)
	old := datedFixture(t, dir, "serial-20030101.log", "2003-01-01 10:00:00  history\n")
	start := datedFixture(t, dir, "serial-20030102.log", "2003-01-02 10:00:00  U-Boot 2003.01\n")
	second := datedFixture(t, dir, "serial-20030103.log", "2003-01-03 10:00:00  continuation\n")
	unmarked := datedFixture(t, dir, "serial-20030104.log", "2003-01-04 10:00:00  U-Boot 2003.01\n")
	running := datedFixture(t, dir, "serial-20030105.log", "2003-01-05 10:00:00  U-Boot 2003.01\n")
	open := datedFixture(t, dir, "ssh-one-20030102.log", "session")
	h := &shell{kind: "ssh", sid: "fixture"}
	var e error
	h.log.file, e = os.OpenFile(open, os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	h.log.name = open
	f.a.shells.add(h)
	defer func() { f.a.shells.remove(h); h.log.file.Close() }()
	r := request{ctx: t.Context()}
	v := view{a: f.a, b: f.a.board}
	l, e := f.s.logsFor(v, r)
	if e != nil {
		t.Fatal(e)
	}
	boots, _, e := l.snapshot(r, false)
	l.close()
	if e != nil || len(boots) != 3 {
		t.Fatalf("boot count %d, %v", len(boots), e)
	}
	for kind, name := range map[string]string{"file": filepath.Base(old), "boot": boots[2].ID} {
		r.data = object{"serial": v.serial(), "name": name, "kind": kind, "alias": "keep"}
		if _, e = f.s.logAlias(r, v); e != nil {
			t.Fatal(e)
		}
	}
	result := f.s.pruneLogs(t.Context(), time.Now(), 7, true)
	if result.removed != 1 || result.errors != 0 {
		t.Fatalf("unexpected result %+v", result)
	}
	if _, e = os.Stat(unmarked); !os.IsNotExist(e) {
		t.Fatal("unmarked boot left behind")
	}
	for _, path := range []string{old, start, second, running, open} {
		if _, e = os.Stat(path); e != nil {
			t.Fatal("protected file removed")
		}
	}
	if report := f.s.pruneLogs(t.Context(), time.Now(), 7, false); report.removed != 3 || report.errors != 0 {
		t.Fatalf("unexpected unprotected result %+v", report)
	}
	if _, e = os.Stat(running); e != nil {
		t.Fatal("running boot removed")
	}
	if status := f.s.retentionStatus(); status["removed"] != 3 || status["last_run"].(float64) <= 0 {
		t.Fatal("missing evidence")
	}
}

func TestDelayedBootKeepsLegacyLinksAliasesAndRetention(t *testing.T) {
	t.Setenv("DECKLAB_LOG_RETENTION_DAYS", "0")
	f := apiStation(t, false)
	v := view{a: f.a, b: f.a.board}
	dir := filepath.Join(f.s.logs.Name(), f.a.board.archive)
	r := request{ctx: t.Context(), path: "logs"}
	list := func(count int) stationlog.Boot {
		t.Helper()
		res, err := f.s.archives(r, v)
		if err != nil {
			t.Fatal(err)
		}
		b := res["boots"].([]stationlog.Boot)
		if len(b) != count {
			t.Fatalf("unexpected boots: %+v", b)
		}
		return b[len(b)-1]
	}
	label := func(id, alias string) {
		t.Helper()
		r.data = object{"serial": v.serial(), "name": id, "kind": "boot", "alias": alias}
		if _, err := f.s.logAlias(r, v); err != nil {
			t.Fatal(err)
		}
	}
	loader := "2003-01-02 23:47:00  U-Boot 2003.01\n"
	kernel := "2003-01-03 00:00:07  Starting kernel ...\n2003-01-03 00:00:07  Linux version 6.1\n"
	datedFixture(t, dir, "serial-20030103.log", kernel)
	id := list(1).ID
	label(id, "kernel")
	datedFixture(t, dir, "serial-20030102.log", loader)
	datedFixture(t, dir, "serial-20030104.log", "2003-01-04 00:00:00  U-Boot 2003.01\n")
	b := list(2)
	if b.ID == id || !b.CrossDay || b.Alias != "kernel" {
		t.Fatalf("missing marked boot: %+v", b)
	}
	for key, expected := range map[string]string{b.ID: loader + kernel, id: "2003-01-03 00:00:07  Linux version 6.1\n"} {
		body, err := f.s.archives(request{ctx: t.Context(), path: "boot-log", q: url.Values{"id": {key}}}, v)
		if err != nil || body["id"] != key || body["data"] != expected || body["size"] != int64(len(expected)) {
			t.Fatal(key, body, err)
		}
		q := url.Values{"id": {key}, "view": {"bytes"}, "limit": {"8"}, "tail": {"1"}}
		tail, err := f.s.archives(request{ctx: t.Context(), path: "boot-log", q: q}, v)
		if err != nil || tail["id"] != key || tail["current"] != false || tail["data"] != expected[len(expected)-8:] ||
			tail["off"] != int64(len(expected)) || tail["truncated_bytes"] != int64(len(expected)-8) {
			t.Fatal(key, tail, err)
		}
	}
	if result := f.s.pruneLogs(t.Context(), time.Now(), 7, true); result.removed != 0 || result.errors != 0 {
		t.Fatalf("merged boot not protected: %+v", result)
	}
	label(b.ID, "both")
	if list(2).Alias != "both" {
		t.Fatal("cannot rename former kernel alias")
	}
	label(b.ID, "")
	if list(2).Alias != "" {
		t.Fatal("old alias appeared again")
	}
	if result := f.s.pruneLogs(t.Context(), time.Now(), 7, true); result.removed != 2 || result.errors != 0 {
		t.Fatalf("unexpected protection after clearing alias: %+v", result)
	}
}

func TestBootWindowGrowth(t *testing.T) {
	f := apiStation(t, false)
	v := view{a: f.a, b: f.a.board}
	dir := filepath.Join(f.s.logs.Name(), v.b.archive)
	name, first := "serial-20030103.log", "2003-01-03 00:00:07  Linux version 6.1\n"
	datedFixture(t, dir, name, first)
	listing, err := f.s.archives(request{ctx: t.Context(), path: "logs"}, v)
	if err != nil || listing["current_boot"] == "" {
		t.Fatal(listing, err)
	}
	q := url.Values{"id": {listing["current_boot"].(string)}, "view": {"bytes"}, "limit": {"6"}}
	read := func() (object, error) {
		return f.s.archives(request{ctx: t.Context(), path: "boot-log", q: q}, v)
	}
	q.Set("off", strconv.Itoa(len(first)))
	if page, err := read(); err != nil || page["current"] != true || page["more"] != false || page["data"] != "" {
		t.Fatal(page, err)
	}
	datedFixture(t, dir, name, first+"新增输出\n")
	if page, err := read(); err != nil || page["current"] != true || page["more"] != true || page["data"] != "新增" {
		t.Fatal(page, err)
	}
	for k, value := range map[string]string{"off": "-1", "limit": "65537", "tail": "invalid"} {
		q.Set(k, value)
		if _, err := read(); err == nil {
			t.Errorf("accepted invalid %s", k)
		}
		q.Del(k)
	}
}

func TestSettingsRetentionScheduleAndSafeEnumeration(t *testing.T) {
	t.Setenv("DECKLAB_LOG_RETENTION_DAYS", "7")
	t.Setenv("DECKLAB_DISK_MIN_FREE_PERCENT", "100")
	s := newTestStation(t, Options{Base: t.TempDir(), Directory: t.TempDir()})
	dir := s.logs.Name()
	expired := datedFixture(t, dir, "adb-test-20030102.log", "OLD")
	invalid := datedFixture(t, dir, "serial-20039901.log", "unknown")
	unrelated := datedFixture(t, dir, "notes.log", "unknown")
	target := datedFixture(t, t.TempDir(), "serial-20030101.log", "outside")
	if os.Symlink(filepath.Dir(target), filepath.Join(dir, "other")) != nil || os.Symlink(target, filepath.Join(dir, "serial-20030102.log")) != nil {
		t.Fatal("fixture symlink")
	}
	recent := datedFixture(t, dir, "serial-20030103.log", "recently updated")
	if e := os.Chtimes(recent, time.Now(), time.Now()); e != nil {
		t.Fatal(e)
	}
	if result := s.pruneLogs(t.Context(), time.Now(), 0, true); result.removed != 0 {
		t.Fatal("disabled cleanup")
	}
	if e := s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(3 * time.Second)
	for s.retention.last.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	report := s.retention.last.Load()
	if report == nil || report.removed != 1 || report.bytes != 3 || report.errors != 0 {
		t.Fatalf("cleanup result %+v", report)
	}
	if _, e := os.Stat(expired); !os.IsNotExist(e) {
		t.Fatal("old adb file retained")
	}
	for _, name := range []string{invalid, unrelated, target, recent} {
		if _, e := os.Stat(name); e != nil {
			t.Fatal("removed non-candidate")
		}
	}
	if s.storage()["warning"] != true {
		t.Fatal("ignored configured disk threshold")
	}
}

func TestSettingsRetentionRaceAndLiveSpeed(t *testing.T) {
	s := newTestStation(t, Options{Base: t.TempDir(), Directory: t.TempDir()})
	dir := s.logs.Name()
	name := "serial-20030101.log"
	path := datedFixture(t, dir, name, "old")
	prior, e := os.Lstat(path)
	if e != nil {
		t.Fatal(e)
	}
	protection, e := s.protectArchive(t.Context(), ".", true)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(path, path+".retained"); e != nil {
		t.Fatal(e)
	}
	datedFixture(t, dir, name, "new")
	if removed, e := s.removeExpired(t.Context(), ".", name, prior, protection, time.Now()); e != nil || removed {
		t.Fatal("replacement removed")
	}
	tx, e := stationconfig.Begin(s.settingsPath(), "")
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Close()
	saved := stationconfig.Clone(tx.Saved)
	child(saved, "environment")["FLASH_K3_USB_SPEED"] = "usb2"
	if tx.Commit(saved, nil) != nil || !s.useUSB2(object{}) {
		t.Fatal("speed not applied live")
	}
}

// The directory spelling on disk need not match the serial in the registry.
// The same test covers both case-sensitive and case-insensitive volumes.
func TestSettingsRetentionArchiveSpelling(t *testing.T) {
	t.Setenv("DECKLAB_LOG_RETENTION_DAYS", "0")
	f := apiStation(t, false)
	v := view{a: f.a, b: f.a.board}
	dir := filepath.Join(f.s.logs.Name(), v.b.archive)
	other := filepath.Join(f.s.logs.Name(), strings.ToLower(v.b.archive))
	if dir == other {
		t.Fatal("fixture must have an upper case serial")
	}
	name := "ssh-sample-20030101.log"
	marked := datedFixture(t, dir, name, "marked")
	if _, err := f.s.logAlias(request{ctx: t.Context(), data: object{
		"serial": v.serial(), "kind": "file", "name": name, "alias": "keep",
	}}, v); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	a, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(other)
	if err != nil {
		t.Fatal(err)
	}
	expired := name
	if os.SameFile(a, b) {
		if err := os.Rename(dir, other); err != nil {
			t.Fatal(err)
		}
		expired = "ssh-unmarked-20030102.log"
	}
	unmarked := datedFixture(t, other, expired, "expired")
	got := f.s.pruneLogs(t.Context(), time.Now(), 7, true)
	if _, err := os.Stat(marked); err != nil {
		t.Fatalf("marked log lost after pruning: %v, %+v", err, got)
	}
	if _, err := os.Stat(unmarked); !os.IsNotExist(err) || got.removed != 1 || got.errors != 0 {
		t.Fatalf("unmarked log not pruned: %v, %+v", err, got)
	}

	// If two registry entries resolve to the same directory there is
	// no single set of aliases that could justify deleting a file.
	alt := &board{archive: strings.ToLower(v.b.archive)}
	station := &Station{logs: f.s.logs, boards: map[string]*board{v.b.archive: v.b, alt.archive: alt}}
	found, err := station.archiveView(alt.archive)
	if os.SameFile(a, b) {
		if err != stationlog.ErrMissing {
			t.Fatal("ambiguous archive allowed cleanup")
		}
	} else if err != nil || found.b != alt {
		t.Fatal("independent archives were treated as aliases")
	}
}
