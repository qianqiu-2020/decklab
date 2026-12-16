//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationram"
	"decklab/mcp-gateway/internal/stationtask"
)

func TestFlashBootHandoff(t *testing.T) {
	const serial = "BOARD-1"
	const size = 16653082624
	ack := object{"handoff": "acknowledged", "serial": serial, "model": stationram.K1Model, "ram_bytes": json.Number("16653082624")}
	if e := verifyRAMHandoff(ack, serial, stationram.K1Model, size); e != nil {
		t.Fatal(e)
	}
	if e := verifyRAMHandoff(object{"handoff": "acknowledged"}, serial, stationram.K3Model, size); e != nil {
		t.Fatal(e)
	}
	for _, patch := range []object{{"handoff": "pending"}, {"serial": "BOARD-2"}, {"serial": nil}, {"model": stationram.K3Model}, {"model": nil}, {"ram_bytes": json.Number("16653082623")}, {"ram_bytes": "16653082624"}, {"ram_bytes": nil}} {
		data := maps.Clone(ack)
		for k, v := range patch {
			if v == nil {
				delete(data, k)
			} else {
				data[k] = v
			}
		}
		want := 409
		if patch["handoff"] != nil {
			want = 502
		}
		var err *stationtask.QueueFailure
		if e := verifyRAMHandoff(data, serial, stationram.K1Model, size); !errors.As(e, &err) || err.Status != want {
			t.Errorf("%v: %v", patch, e)
		}
	}
}

func TestFlashBootCapabilities(t *testing.T) {
	for _, tt := range []struct {
		name, family                   string
		installed, builtin, partitions bool
	}{
		{"stock-loader", "k3", true, true, true},
		{"nor-only", "k1", true, false, true},
		{"k1-no-materials", "k1", false, false, false},
		{"no-materials", "k3", false, false, false},
		{"missing-component", "k3", true, false, false},
		{"already-listed", "k3", true, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := apiStation(t, false)
			if tt.installed {
				f.s.config.Loaders = loaderFixture(t)
				if tt.name == "missing-component" {
					if err := os.Remove(filepath.Join(filepath.Dir(f.s.config.Loaders), "k3-fsbl")); err != nil {
						t.Fatal(err)
					}
				}
			}
			rom := bootUSB(tt.family)
			rom["modes"] = []string{"full"}
			if tt.name == "already-listed" {
				rom["modes"] = []string{"full", "partitions"}
			}
			f.s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				if op != "discover" {
					t.Errorf("unexpected %s", op)
					return nil, context.Canceled
				}
				return singleUSB(rom), nil
			}
			d := f.discoverOne(t)
			// Establish the same association as a verified controlled download.
			db, e := openFixtureRegistry(f.s)
			if e != nil {
				t.Fatal(e)
			}
			b, _ := json.Marshal(rom)
			_, e = db.Exec("UPDATE flash_targets SET serial='BOARD-1',document=json_patch(document,?) WHERE id=?", string(b), d["id"])
			db.Close()
			if e != nil {
				t.Fatal(e)
			}
			caps := f.call(t, "flash-capabilities?target_id="+text(d, "id")+"&target_generation="+text(d, "generation")+"&serial=BOARD-1", nil, 200)
			if tt.family == "k1" && (caps["nor_workspace_supported"] != tt.installed || caps["storage_inventory_supported"] != tt.installed ||
				caps["storage_inventory_preferred"] == true || caps["storage_inventory_versions_supported"] == true) {
				t.Fatal("wrong K1 maintenance loader capabilities", caps)
			}
			sources, _ := caps["loader_sources"].([]any)
			modes, _ := caps["modes"].([]any)
			wantSources := []any{"image"}
			if tt.builtin {
				wantSources = []any{"builtin", "image"}
			}
			wantModes := []any{"full"}
			if tt.partitions {
				wantModes = append(wantModes, "partitions")
			}
			if caps["bootrom_preview_supported"] != true || !slices.Equal(sources, wantSources) || !slices.Equal(modes, wantModes) {
				t.Fatalf("supported=%v sources=%v modes=%v", caps["supported"], sources, modes)
			}
		})
	}
}
