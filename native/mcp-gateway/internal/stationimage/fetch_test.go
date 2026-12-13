package stationimage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{}, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body))}
}

func TestCatalogAndCacheScopes(t *testing.T) {
	sources, e := Sources("https://repo.example.test", "")
	if e != nil {
		t.Fatal(e)
	}
	s := sources["internal"]
	raw := `<tr><td><a href="` + s.Download + `k3/b%20firmware.bin">link</a></td><td>Today</td><td>1024</td></tr>
<a href="./image/">image</a>
<a href="./_private/">_private</a>
<a href="https://other.example.test/k3/f.tar">Other</a>
<a href="` + s.Download + `k3/flash-all.zip">Excluded</a>
<a href="` + s.Download + `k3/board.img.gz">Excluded</a>
<a href="` + s.Download + `k3/folder/board.zip">Nested</a>
<a href="` + s.Download + `k3/%252e%252e%252fentry.zip">Encoded</a>
<a href="` + s.Download + `k3/LINUX.tar.gz">LINUX.tar.gz</a>   2026-01-01 10:00 137M`
	var c Catalog
	count := 0
	do := func(ctx context.Context, q FetchRequest) (*http.Response, error) {
		count++
		if !q.Index || !q.Organization || q.URL != s.Browse+"k3/" {
			t.Fatal(q.URL)
		}
		return response(200, raw), nil
	}
	for i := 0; i < 3; i++ {
		v, e := c.Page(t.Context(), sources, "internal", "k3", i == 2, do)
		if e != nil {
			t.Fatal(e)
		}
		entries := v["entries"].([]Fields)
		if len(entries) != 3 || entries[0]["kind"] != "directory" || entries[1]["size"] != int64(1024) || entries[1]["url"] != s.Download+"k3/b%20firmware.bin" || entries[1]["download_state"] != nil || entries[2]["size_label"] != "137M" {
			t.Fatal(entries)
		}
		entries[1]["download_state"] = "cached"
	}
	if count != 2 {
		t.Fatal(count)
	}
}

func TestDownloadRestrictions(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "0.0.0.0", "::", "::1", "fe80::1", "::ffff:127.0.0.1", "224.0.0.1", "240.0.0.2", "169.254.1.1"} {
		if usable(netip.MustParseAddr(s)) {
			t.Error("unsafe address accepted", s)
		}
	}
	for _, s := range []string{"192.0.2.20", "2001:db8::1"} {
		if !usable(netip.MustParseAddr(s)) {
			t.Error("invalid classification", s)
		}
	}
	for _, mode := range []string{"plain", "chunked", "truncated", "redirect", "downgrade", "gzip", "error", "loop", "fleet", "overflow", "bad-body", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sources, _ := Sources("https://repo.example.test", "")
			calls, got := 0, ""
			d := Download{URL: sources["internal"].Download + "k3/a.tar", Sources: sources, Name: "a.tar", Actor: "web", Limit: 20, Stage: func(string, int64, int64) error { return nil }, Receipt: func(Fields) error { return nil }, Reserve: func(int64) error { return nil },
				Append: func(at int64, b []byte) error {
					if int64(len(got)) != at {
						t.Error(at)
					}
					got += string(b)
					return nil
				}}
			if mode == "fleet" {
				d.Actor = "fleet/fixture"
			}
			d.Do = func(ctx context.Context, q FetchRequest) (*http.Response, error) {
				calls++
				if q.Organization != (d.Actor == "web" && (calls == 1 || mode == "loop")) {
					t.Error("wrong TLS policy", calls)
				}
				r := response(200, "abc")
				switch mode {
				case "truncated":
					r.ContentLength = 5
				case "overflow":
					r.ContentLength = 2
				case "chunked":
					r.ContentLength = -1
				case "bad-body":
					r.ContentLength = -1
					r.Body = io.NopCloser(io.MultiReader(r.Body, brokenBody{}))
				case "redirect", "fleet", "downgrade", "loop":
					if calls == 1 || mode == "loop" {
						r.StatusCode = 307
						where := "https://cdn.example.test/other.tar"
						if mode == "downgrade" {
							where = "http://cdn.example.test/a.tar"
						}
						if mode == "loop" {
							where = "a.tar"
						}
						r.Header.Set("Location", where)
					}
				case "cancel":
					cancel()
				case "gzip":
					r.Header.Set("Content-Encoding", "gzip")
				case "error":
					r.StatusCode = 502
				}
				return r, nil
			}
			_, e := d.Run(ctx)
			ok := mode == "plain" || mode == "chunked" || mode == "redirect"
			if ok != (e == nil) || ok && got != "abc" || mode == "cancel" && !errors.Is(e, context.Canceled) {
				t.Fatal(got, e)
			}
			want := 1
			if mode == "redirect" {
				want = 2
			}
			if mode == "loop" {
				want = 6
			}
			if calls != want {
				t.Fatal(calls)
			}
		})
	}
}

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
