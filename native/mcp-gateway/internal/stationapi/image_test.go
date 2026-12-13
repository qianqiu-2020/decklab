package stationapi

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestImageLookupAndAliases(t *testing.T) {
	for _, mode := range []string{"direct", "cache", "lost", "lookup", "wrong", "read"} {
		t.Run(mode, func(t *testing.T) {
			var writes, reads atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if mode == "read" {
					if r.URL.Path != "/api/image-library" || r.URL.Query().Get("history") != "1" {
						t.Error("wrong link")
					}
					_ = json.NewEncoder(w).Encode(Object{"tasks": []any{}})
					return
				}
				var m Object
				if r.URL.Path != "/api/image-download" || r.Method != "POST" || json.NewDecoder(r.Body).Decode(&m) != nil || m["request_id"] != request || m["url"] != "https://images.example.test/k1/test.bin" {
					t.Error("wrong payload")
				}
				if m["lookup_only"] == true {
					reads.Add(1)
				} else {
					writes.Add(1)
					if mode == "lost" {
						http.Error(w, "unavailable", 502)
						return
					}
				}
				serial := ""
				if mode == "wrong" {
					serial = "OTHER"
				}
				task := Object{"kind": "image-download", "state": "running", "request_id": request, "id": taskID, "targets": []Object{{"serial": serial, "connection_id": "image-downloads"}}}
				if mode == "cache" {
					task["request_id"] = "previous-id"
				}
				_ = json.NewEncoder(w).Encode(Object{"request_id": request, "task": task})
			})
			if mode == "read" {
				if _, e := s.Flash(t.Context(), "list_downloaded_images", Object{"history": true}); e != nil {
					t.Fatal(e)
				}
				return
			}
			_, e := s.Flash(t.Context(), "download_controller_image", Object{"request_id": request, "url": "https://images.example.test/k1/test.bin", "lookup_only": mode == "lookup"})
			if (mode == "wrong") != (e != nil) || writes.Load() > 1 || mode == "lookup" && writes.Load() != 0 || mode == "lost" && reads.Load() != 1 {
				t.Fatal(e, writes.Load(), reads.Load())
			}
		})
	}
}
