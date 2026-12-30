package stationlog

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
)

func TestSupportPagesWholeTaskAcrossArchives(t *testing.T) {
	const (
		lo = "2026-01-05 23:50:00"
		hi = "2026-01-06 00:10:00"
	)
	var expected strings.Builder
	for i := range 20000 {
		fmt.Fprintf(&expected, "%s  第 %06d 行 · 正常日志\n", lo, i)
	}
	first := "2026-01-05 23:49:59  earlier\n" + expected.String()
	r, _ := fixture(t, first)
	expected.WriteString(hi + "  tail\n")
	second := hi + "  tail\n2026-01-06 00:10:01  later\nunframed\n"
	if err := r.Root.WriteFile("serial-20260106.log", []byte(second), 0600); err != nil {
		t.Fatal(err)
	}
	files, err := Files(r.Root)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(files)
	r.Files = files
	// Append in the very same second. An mtime or timestamp alone would
	// make this extra line visible to an old grant.
	f, err := r.Root.OpenFile(files[1].Name, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(hi + "  future\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	var got strings.Builder
	var after int64
	var pages int
	for {
		page, err := r.SupportPage(t.Context(), after, lo, hi, nil)
		if err != nil {
			t.Fatal(err)
		}
		if page["next"].(int64) <= after {
			t.Fatal("stalled page")
		}
		after = page["next"].(int64)
		got.WriteString(page["data"].(string))
		pages++
		if page["more"] == false {
			break
		}
	}
	if pages < 3 || after != int64(len(first)+len(second)) || expected.String() != got.String() {
		t.Fatal("missing, duplicated, or out-of-window data", pages, after, got.Len(), expected.Len())
	}
	if page, e := r.SupportPage(t.Context(), after, lo, hi, nil); e != nil || page["more"] != false || page["data"] != "" {
		t.Fatal("unstable EOF", e)
	}
	if _, e := r.SupportPage(t.Context(), after+1, lo, hi, nil); !errors.Is(e, ErrCursor) {
		t.Fatal("past end", e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := r.SupportPage(ctx, 0, lo, hi, nil); !errors.Is(e, context.Canceled) {
		t.Fatal("cancellation", e)
	}
}

func TestSupportPageMasksCredentialsAndRejectsMidRecordOrReplacedSource(t *testing.T) {
	const start = "2026-01-05 09:30:00"
	when, err := time.ParseInLocation(Clock, start, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a5", 32)
	content := start + "  sha256 " + sha + "\n"
	secrets := []string{
		"Authorization: Bearer fixture", "pa\x1b[0mssword=fixture", (&url.URL{Scheme: "https", Host: "example.test", User: url.UserPassword("guest", "fixture")}).String(),
		"nmcli --show-secrets fixture", "api_key=fixture", "token=fixture", strings.Repeat("fixtureX", 8),
		"\x1b]0;token=fixture\x07safe caption",
	}
	for _, line := range secrets {
		content += start + "  " + line + "\n"
	}
	content += "2026-01-05 09:30:01  wrapped fragment\n2026-01-05 09:30:02  tail\n"
	r, _ := fixture(t, content)
	private := float64(when.Unix() + 1)
	page, err := r.SupportPage(t.Context(), 0, "", "", [][2]float64{{private, private}})
	if err != nil {
		t.Fatal(err)
	}
	got := page["data"].(string)
	if strings.Contains(got, "fixture") || strings.Contains(got, "fragment") || !strings.Contains(got, sha) || !strings.Contains(got, "tail") || strings.Count(got, stationshell.HiddenSupportLine) != len(secrets)+1 {
		t.Fatal("wrong redaction", got)
	}
	if _, err := r.SupportPage(t.Context(), int64(strings.Index(content, "fixture")), "", "", nil); !errors.Is(err, ErrCursor) {
		t.Fatal("mid-line cursor", err)
	}
	name := r.Files[0].Name
	if err := r.Root.Rename(name, name+".old"); err != nil {
		t.Fatal(err)
	}
	if err := r.Root.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SupportPage(t.Context(), 0, "", "", nil); !errors.Is(err, ErrMissing) {
		t.Fatal("followed replacement", err)
	}
}
