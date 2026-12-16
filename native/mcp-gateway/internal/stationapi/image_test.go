package stationapi

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestUSBImageDownloadRecoversByBoard(t *testing.T) {
	var posts, reads atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/flash-capabilities":
			json.NewEncoder(w).Encode(Object{"board_serial": serial})
		case "/api/image-download":
			posts.Add(1)
			var body Object
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil ||
				body["serial"] != serial || body["target_id"] != taskID || body["target_generation"] != generation {
				t.Error("download lost the selected USB target")
			}
			http.Error(w, "lost response", http.StatusBadGateway)
		case "/api/task":
			reads.Add(1)
			q := r.URL.Query()
			if r.Method != "GET" || q.Get("serial") != serial || q.Get("request_id") != request ||
				q.Has("target_id") || q.Has("target_generation") {
				t.Error("download receipt must use the original board and request")
			}
			json.NewEncoder(w).Encode(Object{"task": Object{"id": taskID, "kind": "image-download", "request_id": request,
				"targets": []Object{{"connection_id": "image-downloads", "serial": serial}}}})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	target := Object{"target_id": taskID, "target_generation": generation, "serial": serial}
	_, err := s.Flash(t.Context(), "download_image", Object{"target": target, "request_id": request, "url": "https://images.example.test/test.bin"})
	if err != nil || posts.Load() != 1 || reads.Load() != 1 {
		t.Fatalf("posts=%d reads=%d err=%v", posts.Load(), reads.Load(), err)
	}
}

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
