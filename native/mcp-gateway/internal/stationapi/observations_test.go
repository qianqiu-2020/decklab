package stationapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOlderWindowBinaryOffsetsAndPublicFields(t *testing.T) {
	const start = 9007199254741001
	input := []byte("中ab文")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("key") != "fixture" || q.Get("serial") != "card" {
			t.Error("unscoped read")
		}
		if r.URL.Path == "/api/input-owner" {
			if q.Has("connection_id") {
				t.Error("board owner tied to a serial connection")
			}
			io.WriteString(w, `{"input_owner":{"id":"only","token":"private","generation":3},"execution_lease":"private"}`)
			return
		}
		if r.URL.Path != "/api/session" || q.Get("connection_id") != "observed" || q.Get("include_owner") != "1" || q.Get("wait") != "0" || q.Get("max_bytes") != "2" {
			t.Error(q)
		}
		fmt.Fprintf(w, `{"key":"fixture","sid":"serial","data_b64":"%s","off":%d}`, base64.StdEncoding.EncodeToString(input), start+len(input))
	}))
	defer srv.Close()
	api, err := Local(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := api.Session("Bearer sample", "web", "")
	a := Attachment{Key: "fixture", Serial: "card", Connection: "observed"}
	var raw []byte
	for i := range 4 {
		args := Object{"mode": "page", "offset": json.Number(fmt.Sprint(start + 2*i)), "limit": json.Number("2")}
		r, err := client.Terminal(t.Context(), a, args)
		if err != nil || r["gap"] != false || r["more"] != (i < 3) || r["start_off"] != int64(start+2*i) || r["off"] != int64(start+2*i+2) {
			t.Fatal(err, r)
		}
		if i == 0 && r["data"] != "�" {
			t.Errorf("split UTF-8: %q", r["data"])
		}
		chunk, err := base64.StdEncoding.DecodeString(str(r, "data_b64"))
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, chunk...)
	}
	if string(raw) != string(input) {
		t.Fatal("different raw bytes")
	}
	r, err := client.Terminal(t.Context(), a, Object{"offset": json.Number("1"), "limit": json.Number("2")})
	if err != nil || r["gap"] != true || has(r, "data_b64") || r["truncated_bytes"] != int64(len(input)-2) {
		t.Fatal(r, err)
	}
	owner, err := client.InputOwner(t.Context(), a, nil)
	b, _ := json.Marshal(owner)
	if err != nil || strings.Contains(string(b), "private") || obj(owner, "input_owner")["id"] != "only" {
		t.Fatal(err)
	}
}

func TestArchiveCursorStaysInOriginalFile(t *testing.T) {
	for _, raw := range []string{`{"off":0,"file":"other"}`, `{"seek":0,"after":0}`, `{"tail":true}`, `{"off":-1,"file":"sample"}`, `{"after":9007199254740992}`, `{"file":"sample","off":0,"before":false}`} {
		cursor, _ := Decode([]byte(raw))
		if err := previewCursor(Object{"file": "sample"}, cursor); err == nil {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{`{"seek":0}`, `{"after":9007199254740991}`, `{"off":0,"file":"sample","before":"1"}`, `{"tail":1}`} {
		cursor, _ := Decode([]byte(raw))
		if err := previewCursor(Object{"file": "sample"}, cursor); err != nil {
			t.Fatal(err)
		}
	}
}
