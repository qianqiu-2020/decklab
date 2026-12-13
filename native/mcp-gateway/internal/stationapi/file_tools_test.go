package stationapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestFileToolsSingleSubmit(t *testing.T) {
	for _, condition := range []string{"normal", "stale", "unsupported", "no-destination", "bad-channel", "unknown"} {
		t.Run(condition, func(t *testing.T) {
			posts := 0
			calls := 0
			const request = "operator-file-copy"
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("missing credential")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/devices":
					io.WriteString(w, `{"devices":[{"key":"dest","serial":"TARGET","connection_id":"current","alive":true}]}`)
				case "/api/capabilities":
					spec := strings.Replace(durable, "adb-command", "file-copy", 1)
					policy := `"file_transfer":{"channels":["serial","adb","ssh"],"copy_channel_parameters":["source_channel","destination_channel"],"automatic_fallback":false},`
					if condition == "unsupported" {
						policy = strings.Replace(policy, "false", "true", 1)
					}
					io.WriteString(w, "{"+policy+spec[1:])
				case "/api/task-start":
					posts++
					var opts Object
					if json.NewDecoder(r.Body).Decode(&opts) != nil || opts["to_serial"] != "TARGET" || opts["connection_id"] != "original" || opts["to_connection_id"] != "current" || opts["source_channel"] != "adb" || opts["destination_channel"] != "ssh" || opts["request_id"] != request {
						t.Error("unbound operation")
					}
					if condition == "unknown" {
						panic(http.ErrAbortHandler)
					}
					fallthrough
				case "/api/task":
					calls++
					io.WriteString(w, `{"task":{"id":"1234567890abcdef12345678","kind":"file-copy","request_id":"operator-file-copy","state":"queued","outcome":"not-issued"}}`)
				default:
					t.Error("unexpected API path", r.URL.Path)
				}
			})
			v := InProcess(handler).Session("Bearer fixture", "web", "")
			args := Object{"connection_id": "original", "source_channel": "adb", "destination_channel": "ssh", "to_device": "dest", "to_connection_id": "current", "path": "/input", "to_path": "/output", "request_id": request}
			switch condition {
			case "stale":
				args["to_connection_id"] = "old"
			case "no-destination":
				args["to_device"] = "missing"
			case "bad-channel":
				args["source_channel"] = "other"
			}
			_, e := v.Action(t.Context(), Attachment{Key: "one", Serial: "SOURCE", Connection: "original"}, "copy_file", args)
			if condition == "normal" || condition == "unknown" {
				if e != nil || posts != 1 || calls != 1 {
					t.Fatal(e, posts, calls)
				}
			} else if e == nil || posts != 0 || calls != 0 {
				t.Fatal("unexpected submit", e, posts, calls)
			}
		})
	}
}
func TestArtifactRangeContract(t *testing.T) {
	const id = "1234567890abcdef12345678"
	for _, mode := range []string{"ok", "eof", "short", "ignore", "bad-range", "wrong-size", "over-limit"} {
		t.Run(mode, func(t *testing.T) {
			count := 0
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture" || r.URL.Query().Get("id") != id {
					t.Error("bad request")
				}
				if r.URL.Path == "/api/artifact" {
					fmt.Fprintf(w, `{"artifact":{"id":"%s","state":"available","direction":"download","sha256":"%s","size":12}}`, id, strings.Repeat("1", 64))
					return
				}
				count++
				if r.URL.Path != "/api/artifact-download" || r.Header.Get("Range") != "bytes=7-9" {
					t.Error("wrong range")
				}
				status := 206
				w.Header().Set("Content-Range", "bytes 7-9/12")
				w.Header().Set("Content-Length", "3")
				switch mode {
				case "bad-range":
					w.Header().Set("Content-Range", "bytes 6-8/12")
				case "ignore":
					status = 200
				case "wrong-size":
					w.Header().Set("Content-Length", "4")
				}
				w.WriteHeader(status)
				if mode == "short" {
					io.WriteString(w, "a")
					return
				}
				io.WriteString(w, "abc")
			})
			args := Object{"artifact_id": id, "offset": json.Number("7"), "limit": json.Number("3")}
			if mode == "eof" {
				args["offset"] = json.Number("12")
			}
			if mode == "over-limit" {
				args["limit"] = json.Number("65537")
			}
			v := InProcess(handler).Session("Bearer fixture", "web", "")
			result, e := v.Action(t.Context(), Attachment{}, "read_download_artifact", args)
			switch mode {
			case "ok":
				if e != nil || result["data_b64"] != "YWJj" || count != 1 {
					t.Fatal(e, count)
				}
			case "eof":
				if e != nil || result["more"] != false || count != 0 {
					t.Fatal(e, count)
				}
			default:
				if e == nil || count > 1 || mode == "over-limit" && count != 0 {
					t.Fatal("unexpected range result", count)
				}
			}
		})
	}
}
