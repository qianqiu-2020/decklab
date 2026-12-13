//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationimage"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestImageDownloadOnController(t *testing.T) {
	f := apiStation(t, false)
	const link = "https://images.example.test/k3/test.iso"
	var calls atomic.Int32
	gate := make(chan struct{})
	f.s.config.FetchImage = func(ctx context.Context, q stationimage.FetchRequest) (*http.Response, error) {
		if q.URL != link || q.Organization {
			t.Error("changed source")
		}
		if calls.Add(1) == 1 {
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &http.Response{StatusCode: 200, ContentLength: 6, Body: io.NopCloser(strings.NewReader("sealed"))}, nil
	}
	p := object{"url": link, "request_id": randomID()}
	q := maps.Clone(p)
	q["lookup_only"] = true
	f.call(t, "image-download", q, 404)
	first := f.call(t, "image-download", p, 202)
	id := text(child(first, "task"), "id")
	other := object{"url": link, "name": "test.iso", "request_id": randomID()}
	next := f.call(t, "image-download", other, 202)
	close(gate)
	if child(next, "task")["id"] != id || next["cache_hit"] != false || next["request_id"] != other["request_id"] {
		t.Fatal(next)
	}
	row := f.waitJob(t, id)
	if row["state"] != "completed" || row["outcome"] != "observed" {
		t.Fatal(row)
	}
	item := child(child(row, "result"), "artifact")
	if item["name"] != "test.iso" || item["sha256"] != fingerprint("sealed") || item["state"] != "ready" {
		t.Fatal(row)
	}
	if got := child(f.call(t, "image-download", q, 200), "task"); got["id"] != id {
		t.Fatal(got)
	}
	q["url"] = link + "?v=2"
	f.call(t, "image-download", q, 409)
	other["request_id"] = randomID()
	if res := f.call(t, "image-download", other, 202); res["cache_hit"] != true || child(res, "task")["id"] != id || calls.Load() != 1 {
		t.Fatal(res)
	}
	if res := f.call(t, "image-library", nil, 200); len(res["artifacts"].([]any)) != 1 || len(res["tasks"].([]any)) != 0 {
		t.Fatal(res)
	}
	if res := f.call(t, "image-library?history=1", nil, 200); len(res["tasks"].([]any)) != 1 {
		t.Fatal(res)
	}
	if e := os.Remove(filepath.Join(f.s.config.Base, "transfers", text(item, "id")+".bin")); e != nil {
		t.Fatal(e)
	}
	other["request_id"] = randomID()
	second := text(child(f.call(t, "image-download", other, 202), "task"), "id")
	if again := f.waitJob(t, second); again["state"] != "completed" || calls.Load() != 2 {
		t.Fatal(again)
	}
}

func TestImageDownloadFailures(t *testing.T) {
	for _, tc := range []string{"checksum", "truncated", "unknown", "error", "cancel", "signed", "valid"} {
		t.Run(tc, func(t *testing.T) {
			f := apiStation(t, false)
			var calls atomic.Int32
			f.s.config.FetchImage = func(ctx context.Context, q stationimage.FetchRequest) (*http.Response, error) {
				calls.Add(1)
				if tc == "cancel" {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				if tc == "signed" {
					return nil, errors.New("download link includes private fixture value")
				}
				size := int64(3)
				if tc == "unknown" {
					size = -1
				}
				if tc == "truncated" {
					size++
				}
				code := 200
				if tc == "error" {
					code = 404
				}
				return &http.Response{StatusCode: code, ContentLength: size, Body: io.NopCloser(strings.NewReader("abc"))}, nil
			}
			m := object{"request_id": randomID(), "url": "https://images.example.test/image.iso?q=test", "sha256": fingerprint("abc")}
			if tc == "checksum" {
				m["sha256"] = fingerprint("xyz")
			}
			id := text(child(f.call(t, "image-download", m, 202), "task"), "id")
			if tc == "cancel" {
				for until := time.Now().Add(time.Second); calls.Load() == 0 && time.Now().Before(until); {
					time.Sleep(time.Millisecond)
				}
				f.call(t, "task-cancel", object{"id": id}, 200)
			}
			row := f.waitJob(t, id)
			expected := "failed"
			if tc == "cancel" {
				expected = "cancelled"
			}
			if tc == "unknown" || tc == "valid" {
				expected = "completed"
			}
			if row["state"] != expected || calls.Load() != 1 || strings.Contains(text(row, "error"), "private fixture") {
				t.Fatal(row)
			}
			if expected == "completed" && (row["outcome"] != "verified" || child(child(row, "result"), "artifact")["size"] != float64(3)) {
				t.Fatal(row)
			}
			if expected != "completed" {
				rows := f.call(t, "image-library", nil, 200)
				if len(rows["artifacts"].([]any)) != 0 || len(rows["tasks"].([]any)) != 0 {
					t.Fatal(rows)
				}
			}
			if replay := child(f.call(t, "image-download", m, 202), "task"); replay["id"] != id || calls.Load() != 1 {
				t.Fatal(replay)
			}
		})
	}
}

func TestImageCatalogMarksOnlyMatchingCache(t *testing.T) {
	f := apiStation(t, false)
	f.s.config.ImageBrowse = "https://images.example.test"
	var hits atomic.Int32
	f.s.config.FetchImage = func(ctx context.Context, q stationimage.FetchRequest) (*http.Response, error) {
		data := "abc"
		if q.Index {
			hits.Add(1)
			data = `<a href="/repository/image/k1/test.tar">test.tar</a>`
		}
		if !q.Organization {
			t.Error("organization policy omitted")
		}
		return &http.Response{StatusCode: 200, ContentLength: int64(len(data)), Body: io.NopCloser(strings.NewReader(data))}, nil
	}
	get := func() object {
		return f.call(t, "image-catalog?source=internal&path=k1", nil, 200)["entries"].([]any)[0].(object)
	}
	item := get()
	if item["download_state"] != nil {
		t.Fatal(item)
	}
	m := object{"url": item["url"], "request_id": randomID()}
	id := text(child(f.call(t, "image-download", m, 202), "task"), "id")
	if row := f.waitJob(t, id); row["state"] != "completed" {
		t.Fatal(row)
	}
	if hit := get(); hit["download_state"] != "cached" || hits.Load() != 1 {
		t.Fatal(hit)
	}
}
