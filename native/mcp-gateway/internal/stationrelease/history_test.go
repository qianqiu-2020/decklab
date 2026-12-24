package stationrelease

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

const logFixture = "## [Unreleased]\n- WIP\n## [2.0.0] - 2026-04-01\n- future\n" +
	"## [1.2.11] - 2026-03-10\n### Fixed\n- 修复\n" +
	"## [1.2.10] - 2026-02-01\n- ten\n## [1.2.9] - 2026-01-20\n- nine\n" +
	"## [1.1.1] - 2026-01-01\n- old\n\n[1.1.1]: https://example.test/old\n"

func TestDatedReleaseRange(t *testing.T) {
	for _, raw := range []string{logFixture, strings.ReplaceAll(logFixture, "\n", "\r\n")} {
		rows, ok := Changelog(raw, "1.2.9", "1.2.11")
		if !ok || len(rows) != 2 || rows[0].Notes != "### Fixed\n- 修复" || rows[1].Notes != "- ten" || rows[1].Date != "2026-02-01" {
			t.Fatal(ok, rows)
		}
		rows, ok = Changelog(raw, "1.0.0", "1.2.9")
		if ok || len(rows) != 2 || rows[1].Notes != "- old" {
			t.Fatal(ok, rows)
		}
	}
	for _, raw := range []string{"", strings.Replace(logFixture, "2026-02-01", "2026-02-31", 1),
		strings.Replace(logFixture, "- ten", "- ten\n## [1.2.10] - 2026-02-02\n- duplicate", 1),
		strings.Repeat("x", MaxChangelog+1), strings.Replace(logFixture, "- ten", "", 1)} {
		if _, ok := Changelog(raw, "1.2.9", "1.2.11"); ok {
			t.Fatal("invalid log marked complete")
		}
	}
	if rows, ok := Changelog(logFixture, "2.0.0", "1.1.1"); ok || len(rows) != 0 {
		t.Fatal(rows)
	}
}

func TestHistoryUsesOnlySelectedReleaseAndChannel(t *testing.T) {
	const base = "https://example.test/repository/public/components"
	for _, root := range []string{"", base} {
		t.Run(map[bool]string{true: "internal", false: "community"}[root != ""], func(t *testing.T) {
			calls := 0
			data := object{"version": "1.2.11", "schema": 1, "changelog": logFixture}
			url := base + "/v1.2.11/changelog.json"
			if root == "" {
				url = strings.TrimSuffix(githubTags, "releases/tags/v") + "contents/CHANGELOG.md?ref=v1.2.11"
				data = object{"type": "file", "path": "CHANGELOG.md", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(logFixture))}
			}
			c := &Channel{base: root, client: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() != url || r.Method != "GET" {
					t.Fatalf("unplanned URL %v", r.URL)
				}
				b, _ := json.Marshal(data)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b))}, nil
			})}}
			r := &Release{Channel: c, Version: "1.2.11", Notes: "latest"}
			if rows, ok := r.History(t.Context(), "1.2.10"); !ok || len(rows) != 1 || calls != 0 {
				t.Fatal(ok, rows, calls)
			}
			if rows, ok := r.History(t.Context(), "1.2.9"); !ok || len(rows) != 2 || calls != 1 || rows[1].Version != "1.2.10" {
				t.Fatal(ok, rows, calls)
			}
			data["version"] = "1.2.12"
			data["content"] = "invalid!"
			if rows, ok := r.History(t.Context(), "1.1.1"); ok || len(rows) != 1 || rows[0].Notes != "latest" || calls != 2 {
				t.Fatal(ok, rows, calls)
			}
		})
	}
}

func TestLegacyInternalHistory(t *testing.T) {
	const base = "https://example.test/repository/channel/packages"
	stale := false
	c := &Channel{base: base, client: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		var b []byte
		status := 200
		switch r.URL.String() {
		case base + "/v1.2.11/changelog.json":
			status = 404
		case base + "/v1.2.10/release.json":
			v := "1.2.10"
			if stale {
				v = "1.2.9"
			}
			b, _ = json.Marshal(object{"edition": "internal", "schema": 1, "version": v, "notes": "older", "packages": object{}})
		default:
			t.Fatalf("unexpected URL %v", r.URL)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(b))}, nil
	})}}
	r := &Release{Channel: c, Version: "1.2.11", Notes: "latest"}
	if rows, ok := r.History(t.Context(), "1.2.9"); !ok || len(rows) != 2 || rows[1].Notes != "older" {
		t.Fatal(ok, rows)
	}
	stale = true
	if rows, ok := r.History(t.Context(), "1.2.9"); ok || len(rows) != 1 {
		t.Fatal(ok, rows)
	}
}
