//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"crypto/sha256"
	"decklab/mcp-gateway/internal/stationartifact"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func (f *apiFixture) stageFile(t *testing.T, content []byte) object {
	return f.stageNamed(t, "test.dat", content)
}
func (f *apiFixture) stageNamed(t *testing.T, name string, content []byte) object {
	t.Helper()
	init := object{"serial": f.a.serial(), "connection_id": f.a.id, "name": name, "size": len(content)}
	info := f.call(t, "artifact-create", init, 200)["artifact"].(object)
	id := text(info, "id")
	if id == "" || info["state"] != "receiving" {
		t.Fatal("upload not reserved")
	}
	for i := 0; i < len(content); {
		end := min(len(content), i+1<<20)
		payload := object{"id": id, "serial": f.a.serial(), "offset": i, "data_b64": base64.StdEncoding.EncodeToString(content[i:end])}
		for range 2 {
			if f.call(t, "artifact-append", payload, 200)["artifact"].(object)["received"] != float64(end) {
				t.Fatal("wrong upload offset")
			}
		}
		i = end
	}
	return f.call(t, "artifact-seal", object{"id": id, "serial": f.a.serial()}, 200)["artifact"].(object)
}
func TestArtifactRequests(t *testing.T) {
	f := apiStation(t, false)
	f.call(t, "artifact-create", object{"serial": "BOARD-1", "name": "../test", "size": 7}, 400)
	f.call(t, "artifact-create", object{"serial": "BOARD-1", "name": "test", "size": -1}, 413)
	raw := bytes.Repeat([]byte{0x01, 0xff, 0x00, 0x1a}, (1<<18)+3)
	row := f.stageFile(t, raw)
	id := text(row, "id")
	if row["sha256"] != fmt.Sprintf("%x", sha256.Sum256(raw)) || row["state"] != "ready" {
		t.Fatal("missing checksum")
	}
	f.call(t, "artifact?serial=OTHER&id="+id, nil, 404)
	f.call(t, "artifact-download?id="+id, nil, 409)
	f.call(t, "artifact-append", object{"id": id, "data_b64": "-_"}, 400)
	f.call(t, "artifact-append", object{"id": id, "offset": 0, "data_b64": "AAAA"}, 409)
	if f.call(t, "artifact-seal", object{"id": id}, 200)["artifact"].(object)["sha256"] != row["sha256"] {
		t.Fatal("seal replay")
	}
	if f.call(t, "artifact-delete", object{"id": id}, 200)["artifact"].(object)["state"] != "deleted" {
		t.Fatal("wrong deletion result")
	}
	f.call(t, "artifact-seal", object{"id": id}, 409)
	if f.stageFile(t, nil)["size"] != float64(0) {
		t.Fatal("empty file")
	}
}
func TestArtifactPartialDownload(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	f.interactive()
	args := f.openArgs("ssh")
	f.openShell(t, args)
	id := text(f.call(t, "task?request_id="+text(args, "request_id"), nil, 200)["task"].(object), "id")
	serial := "BOARD-1"
	o := stationartifact.Owner{Actor: "web", Serial: &serial}
	data := []byte("0123456789")
	ctx := t.Context()
	row, e := f.s.artifacts.Create(ctx, o, "download", "报告 \"a\".txt", int64(len(data)), &id)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.artifacts.Append(ctx, row.ID, o, id, 0, data); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.artifacts.Seal(ctx, row.ID, o, id, ""); e != nil {
		t.Fatal(e)
	}
	f.call(t, "artifact-append", object{"id": row.ID, "offset": 0, "data_b64": "AAAA"}, 409)
	for _, test := range []struct {
		value     string
		code      int
		body, rng string
	}{
		{"", 200, "0123456789", ""}, {"bytes=3-5", 206, "345", "bytes 3-5/10"}, {"bytes=8-500", 206, "89", "bytes 8-9/10"},
		{"bytes=1-", 416, "", ""}, {"bytes=3-1", 416, "", ""}, {"bytes=10-11", 416, "", ""}, {"bytes=0-1,7-8", 416, "", ""},
	} {
		req, _ := http.NewRequest("GET", f.server.URL+"/api/artifact-download?id="+row.ID, nil)
		if test.value != "" {
			req.Header.Set("Range", test.value)
		}
		resp, e := f.client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		buf, e := io.ReadAll(resp.Body)
		resp.Body.Close()
		if e != nil || resp.StatusCode != test.code {
			t.Fatal(test.value, resp.StatusCode, e)
		}
		if test.code == 416 {
			continue
		}
		if string(buf) != test.body || resp.Header.Get("Content-Range") != test.rng || !strings.Contains(resp.Header.Get("Content-Disposition"), "UTF-8''%E6%8A%A5%E5%91%8A%20%22a%22.txt") {
			t.Fatal("incorrect download", test.value)
		}
		if sum := resp.Header.Get("X-Checksum-SHA256"); test.code == 200 && sum != fmt.Sprintf("%x", sha256.Sum256(data)) || test.code == 206 && sum != "" {
			t.Fatal("wrong digest")
		}
	}
}
