//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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

func (f *apiFixture) checkWriteProtected(t *testing.T, id string) {
	t.Helper()
	for range 2 {
		if reply := f.call(t, "task-cancel", object{"id": id}, 409); reply["code"] != "unsafe-task-cancel" {
			t.Fatalf("unexpected refusal: %v", reply)
		}
		task := child(f.call(t, "task?id="+id, nil, 200), "task")
		if task["state"] != "running" || task["cancel_requested"] != false || task["cancel_effective"] != false {
			t.Fatalf("rejected cancellation changed the receipt: %v", task)
		}
	}
}

func pendingStation(t *testing.T) *apiFixture {
	return pendingStationWithProfiles(t, nil)
}
func pendingStationWithProfiles(t *testing.T, profiles *Profiles) *apiFixture {
	opts := Options{Base: t.TempDir(), Directory: t.TempDir(), Profiles: profiles}
	v := virtualPort(t, opts.Directory, "demo")
	s := newTestStation(t, opts)
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	a := s.ports["demo"]
	if a == nil || a.board != nil {
		t.Fatal("fixture must begin pending")
	}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	return &apiFixture{s, v, a, server, &http.Client{Timeout: 5 * time.Second}}
}
