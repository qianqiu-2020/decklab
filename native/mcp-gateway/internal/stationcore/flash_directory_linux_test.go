//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
)

func TestFlashDirectoryCapabilities(t *testing.T) {
	f := apiStation(t, false)
	// The old collector sealed sorted, compact JSON but wrote a separate
	// non-canonical directory sidecar. Only its aggregate size is public.
	doc := object{"version": 1, "directory": "/fixture/private-root", "files": []object{
		{"name": "fastboot.yaml", "size": 14, "modified_ns": 1700000000000000123},
		{"name": "private-member.img", "size": 123456789, "modified_ns": 1700000000000000456},
	}}
	descriptor := []byte(stationconfig.CompactASCII(doc))
	directory := f.stageNamed(t, "fixture.directory", descriptor)
	file := f.stageNamed(t, "ordinary.img", []byte("sealed"))
	fake := f.stageNamed(t, "other.directory", descriptor)
	sidecar := filepath.Join(f.s.config.Base, "transfers", text(directory, "id")+".directory.json")
	raw, e := json.MarshalIndent(doc, "", " ")
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(sidecar, raw, 0600); e != nil {
		t.Fatal(e)
	}
	d := f.diskSetup(t, func(context.Context, string, object, stationflash.EventSink) (object, error) {
		t.Fatal("unexpected executor call")
		return nil, context.Canceled
	})
	path := "flash-capabilities?target_id=" + text(d, "target_id") + "&target_generation=" + text(d, "target_generation") + "&serial=BOARD-1"
	reply := f.call(t, path, nil, 200)
	items := map[string]object{}
	for _, item := range reply["artifacts"].([]any) {
		row := item.(object)
		items[text(row, "id")] = row
	}
	summary := items[text(directory, "id")]
	if len(items) != 3 || summary["directory"] != true || summary["directory_bytes"] != float64(123456803) || summary["sha256"] != directory["sha256"] {
		t.Fatal("missing old directory summary")
	}
	for _, other := range []object{file, fake} {
		row := items[text(other, "id")]
		if row == nil || row["directory"] != nil || row["directory_bytes"] != nil || row["size"] != other["size"] {
			t.Fatal("ordinary upload treated as directory")
		}
	}
	encoded, _ := json.Marshal(reply)
	if bytes.Contains(encoded, []byte("private-")) || bytes.Contains(encoded, []byte("fastboot.yaml")) {
		t.Fatal("source or member path leaked")
	}
	store := f.s.artifacts
	var visible string
	for _, serial := range []string{"BOARD-1", "BOARD-2"} {
		owner := stationartifact.Owner{Actor: "fixture-agent", Serial: &serial}
		a, e := store.Create(t.Context(), owner, "upload", "agent.directory", int64(len(descriptor)), nil)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = store.Append(t.Context(), a.ID, owner, "", 0, descriptor); e != nil {
			t.Fatal(e)
		}
		if e = store.SetOrigin(t.Context(), a.ID, "", descriptor); e != nil {
			t.Fatal(e)
		}
		if _, e = store.Seal(t.Context(), a.ID, owner, "", ""); e != nil {
			t.Fatal(e)
		}
		if serial == "BOARD-1" {
			visible = a.ID
		}
	}
	u, _ := url.Parse(path)
	limited, e := f.s.flashCapabilities(request{ctx: t.Context(), q: u.Query(), actor: "fixture-agent", flashMaintainer: true})
	if e != nil {
		t.Fatal(e)
	}
	allowed, _ := limited["artifacts"].([]object)
	if limited["supported"] != true || len(allowed) != 1 || allowed[0]["id"] != visible || allowed[0]["directory_bytes"] != int64(123456803) {
		t.Fatal("maintainer directory scope changed")
	}
}
