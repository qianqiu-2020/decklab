//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationimage"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

func TestCachedDownloadRefreshesOnlyLegacyCombinedPreparation(t *testing.T) {
	for _, scenario := range []string{"legacy", "legacy-evicted", "current", "os-only"} {
		t.Run(scenario, func(t *testing.T) {
			legacy := strings.HasPrefix(scenario, "legacy")
			f := apiStation(t, false)
			var fetches, prepares atomic.Int32
			f.s.config.FetchImage = func(context.Context, stationimage.FetchRequest) (*http.Response, error) {
				fetches.Add(1)
				return &http.Response{StatusCode: 200, ContentLength: 6, Body: io.NopCloser(strings.NewReader("sealed"))}, nil
			}
			resume := make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			f.s.config.Flash = func(ctx context.Context, op string, q object, _ stationflash.EventSink) (object, error) {
				if op != "prepare-image" {
					t.Error("unexpected device operation", op)
					return nil, context.Canceled
				}
				if prepares.Add(1) == 2 {
					select {
					case <-resume:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				// Keep the source and member seals valid. Only the EC decision
				// in the public preparation receipt should force a new job.
				artifact, dir := child(q, "artifact"), text(q, "workspace")
				src, err := os.Stat(text(artifact, "path"))
				if err != nil {
					return nil, err
				}
				member := filepath.Join(dir, "sample.bin")
				if err = os.WriteFile(member, []byte("sealed"), 0600); err != nil {
					return nil, err
				}
				info, err := os.Stat(member)
				if err != nil {
					return nil, err
				}
				doc := object{
					"version": 1, "artifact_sha256": artifact["sha256"], "artifact_size": src.Size(),
					"source_path": artifact["path"], "source_modified_ns": src.ModTime().UnixNano(), "root_path": dir,
					"files": []any{object{"name": "sample.bin", "size": info.Size(), "modified_ns": info.ModTime().UnixNano()}},
					"catalogue": []any{
						object{"name": "partition_universal.json", "format": "gpt", "selected": true, "referenced": true},
						object{"name": "partition_nor.json", "format": "mtd", "selected": scenario != "os-only", "referenced": true},
					},
				}
				raw, err := json.Marshal(doc)
				if err != nil {
					return nil, err
				}
				return doc, os.WriteFile(filepath.Join(dir, "prepared-"+text(artifact, "sha256")+".json"), raw, 0600)
			}
			const url = "https://images.example.test/combined.zip"
			req := object{"url": url, "request_id": randomID()}
			download := func(p object) object { return f.call(t, "image-download", p, 202) }
			prepID := func(job object) string { return text(child(child(job, "result"), "preparation_task"), "id") }
			id := text(child(download(req), "task"), "id")
			first := f.waitJob(t, id)
			old := prepID(first)
			if p := f.waitJob(t, old); p["state"] != "completed" ||
				(child(child(p, "result"), "preparation")["ec_checked"] == true) != (scenario != "os-only") {
				t.Fatal(p)
			}
			loader := filepath.Join(f.s.imageDir(fingerprint("sealed")), "ram-loaders", "k3", "u-boot.itb")
			if legacy {
				// Model an upgrade from the previous layout v2 in this fixture.
				db, err := openFixtureRegistry(f.s)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if _, err = db.Exec("UPDATE tasks SET result=json_remove(result,'$.preparation.ec_checked') WHERE id=?", old); err != nil {
					t.Fatal(err)
				}
				if scenario == "legacy-evicted" {
					if err := os.RemoveAll(f.s.imageDir(fingerprint("sealed"))); err != nil {
						t.Fatal(err)
					}
					sparseCacheFile(t, loader, 55)
					items := f.call(t, "image-library", nil, 200)["artifacts"].([]any)
					if len(items) != 1 || items[0].(object)["preparation_task"] != nil {
						t.Fatal("loader alone advertised a prepared image", items)
					}
				}
			}
			if replay := child(download(req), "task"); replay["id"] != id || prepID(replay) != old || prepares.Load() != 1 {
				t.Fatal("original request replayed offline preparation", replay)
			}
			alias := func() string {
				t.Helper()
				hit := download(object{"url": url, "request_id": randomID()})
				if hit["cache_hit"] != true || child(hit, "task")["id"] != id {
					t.Fatal("cache was not reused", hit)
				}
				return prepID(child(hit, "task"))
			}
			current := alias()
			if current == "" || (current != old) != legacy || alias() != current {
				t.Fatalf("wrong or repeated refresh, old %q current %q", old, current)
			}
			release()
			if p := f.waitJob(t, current); p["state"] != "completed" || alias() != current {
				t.Fatal("new receipt was not reusable", p)
			}
			file := child(child(first, "result"), "artifact")
			reused := child(f.call(t, "image-prepare", object{"id": file["id"]}, 202), "task")
			if scenario == "legacy-evicted" {
				if st, err := os.Stat(loader); err != nil || st.Size() != 55 {
					t.Fatal("refresh discarded a staged loader", err)
				}
			}
			want := int32(1)
			if legacy {
				want++
				if child(child(f.waitJob(t, old), "result"), "preparation")["ec_checked"] != nil {
					t.Fatal("old receipt changed")
				}
			}
			if reused["id"] != current || prepID(f.waitJob(t, id)) != old || prepares.Load() != want || fetches.Load() != 1 {
				t.Fatalf("changed history or repeated work: %d downloads, %d preparations", fetches.Load(), prepares.Load())
			}
		})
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
