package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const durable = `{"api_version":1,"contract":{"name":"decklab-execution","revision":1},
"tasks":{"request_dedup":{"supported":true,"persistent":true,"parameter":"request_id","scope":["actor","request_id"],"kinds":["adb-command"]},
"request_lookup":{"supported":true,"endpoint":"/api/task","parameter":"request_id"},
"outcome":{"field":"outcome","independent_of_state":true,"values":["verified","unknown","not-issued","issued","observed","acknowledged"]}}}`

func TestSubmissionUsesOnlyOriginalAfterDisconnect(t *testing.T) {
	for _, mode := range []string{"accepted", "dropped", "mismatch", "unsupported", "rejected", "lookup-lost", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			var posts, lookups atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer sample" {
					t.Error("credential missing")
				}
				reply := `{"task":{"id":"one","state":"running","request_id":"original-123","kind":"adb-command"}}`
				switch r.URL.Path {
				case "/api/capabilities":
					if mode == "unsupported" {
						io.WriteString(w, strings.Replace(durable, `"persistent":true`, `"persistent":false`, 1))
					} else {
						io.WriteString(w, durable)
					}
				case "/api/task-start":
					posts.Add(1)
					var fields Object
					if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&fields) != nil || fields["key"] != "port1" || fields["serial"] != "first" || fields["connection_id"] != "live" || fields["actor"] != "test" || fields["request_id"] != "original-123" || fields["kind"] != "adb-command" {
						t.Error("incorrect admission")
					}
					switch mode {
					case "dropped", "lookup-lost":
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						conn.Close()
					case "mismatch":
						io.WriteString(w, strings.Replace(reply, "original-123", "other-321", 1))
					case "rejected":
						w.WriteHeader(423)
						io.WriteString(w, `{"error":"busy","blocking_task_id":"test-blocker"}`)
					case "redirect":
						http.Redirect(w, r, "/unexpected", 307)
					default:
						io.WriteString(w, reply)
					}
				case "/api/task":
					lookups.Add(1)
					q := r.URL.Query()
					if r.Method != "GET" || q.Get("request_id") != "original-123" || q.Get("key") != "port1" || q.Get("lookup_actor") != "test" {
						t.Error("wrong lookup")
					}
					if mode == "lookup-lost" {
						w.WriteHeader(503)
						return
					}
					io.WriteString(w, reply)
				default:
					t.Error("unexpected route", r.URL.Path)
				}
			}))
			defer srv.Close()
			client, err := Connect(srv.URL, "sample", "test", time.Second)
			if err != nil {
				t.Fatal(err)
			}
			a := Attachment{Key: "port1", Serial: "first", Connection: "live"}
			reply, err := client.Submit(t.Context(), a, "adb-command", "original-123", Object{"command": "true"})
			ok := mode == "accepted" || mode == "dropped"
			if (err == nil) != ok || ok && obj(reply, "task")["id"] != "one" {
				t.Fatal(reply, err)
			}
			var f *Failure
			if (mode == "mismatch" || mode == "lookup-lost") && (!errors.As(err, &f) || f.Detail["outcome"] != "unknown" || f.Detail["request_id"] != "original-123") {
				t.Fatal(err)
			}
			if mode == "rejected" && !strings.Contains(err.Error(), "test-blocker") {
				t.Fatal(err)
			}
			want := int32(1)
			if mode == "unsupported" {
				want = 0
			}
			if posts.Load() != want || lookups.Load() > 1 || (lookups.Load() == 1) != (mode == "dropped" || mode == "lookup-lost") {
				t.Fatal(posts.Load(), lookups.Load())
			}
		})
	}
}

func TestCredentialIsolationAndChangedTarget(t *testing.T) {
	for _, uri := range []string{"file:///tmp", "https://example.test?x", "http://person@example.test", "//example.test", "https://example.test/path#x"} {
		if _, err := Connect(uri, "", "", time.Second); err == nil {
			t.Fatal("invalid CLI origin")
		}
	}
	if _, err := Local("https://example.test"); err == nil {
		t.Fatal("public CLI host accepted for MCP")
	}
	api, err := Local("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	c := api.Session("", "actor", "")
	_, f := c.read(t.Context(), "/api/devices", nil)
	if f == nil || f.Attempted {
		t.Fatal("missing credential not rejected")
	}
	if _, err := c.Post(t.Context(), Attachment{Key: "k", Connection: "old"}, "/api/session-send", Object{"connection_id": "new"}); err == nil || err.Error() != staleConnection {
		t.Fatal(err)
	}
}

func TestShortFrameAndLongUTF8(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX sh")
	}
	for _, s := range []string{"echo run; exit 13", "printf '%s' " + strings.Repeat("'一二'", 210), "printf '%s' " + strings.Repeat("'a'", 580), "printf 'one\\ntwo\\n'"} {
		nonce := RandomID(12)
		framed, err := frameCommand(s, nonce)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(framed, "\n") {
			if len(line) > 512 {
				t.Fatal("overlong line")
			}
		}
		raw, err := exec.Command("sh", "-c", strings.TrimSuffix(framed, "\r")).Output()
		if err != nil {
			t.Fatal(err)
		}
		got, code := parseFrame(append([]byte(framed), raw...), nonce)
		want, execErr := exec.Command("sh", "-c", s).Output()
		expected := 0
		if execErr != nil {
			expected = execErr.(*exec.ExitError).ExitCode()
		}
		if got != string(want) || code != expected {
			t.Fatal("wrong output or status", len(got), len(want), code)
		}
	}
	for _, bad := range []string{"\x00", "\r", "a\x1b[0m", "", " ", strings.Repeat("a", 2049)} {
		if _, err := frameCommand(bad, "x"); err == nil {
			t.Fatal("bad script accepted")
		}
	}
}

func TestTargetFileSurvivesPartialOrCorruptDownload(t *testing.T) {
	for _, mode := range []string{"short", "mismatch", "concurrent"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			name := filepath.Join(root, "out")
			const sha = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
			save := func() {
				if err := os.WriteFile(name, []byte("keep"), 0600); err != nil {
					t.Error(err)
				}
			}
			if mode != "concurrent" {
				save()
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/task" {
					fmt.Fprintf(w, `{"task":{"id":"job","kind":"file-download","state":"completed","result":{"artifact_id":"111111111111111111111111","sha256":"%s","size":3}}}`, sha)
					return
				}
				w.Header().Set("X-Checksum-SHA256", sha)
				w.Header().Set("Content-Length", "3")
				switch mode {
				case "short":
					io.WriteString(w, "ab")
				case "mismatch":
					io.WriteString(w, "abd")
				case "concurrent":
					save()
					io.WriteString(w, "abc")
				}
			}))
			defer srv.Close()
			client, _ := Connect(srv.URL, "", "", time.Second)
			if _, err := client.Fetch(context.Background(), Attachment{}, "job", name, mode != "concurrent"); err == nil {
				t.Fatal("unexpected success")
			}
			b, err := os.ReadFile(name)
			files, _ := os.ReadDir(root)
			if err != nil || string(b) != "keep" || len(files) != 1 {
				t.Fatal(err, files)
			}
		})
	}
}
