package stationcases

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLayeredReleaseIndex(t *testing.T) {
	original, profiles := environmentFixture()
	pin := func(n int, target string) ReleaseReference {
		return ReleaseReference{ID: fmt.Sprint(n), Code: fmt.Sprintf("EXAMPLE_%d", n), Target: target, SHA: strings.Repeat("c", 64)}
	}
	pins := []ReleaseReference{*original.Checks[0].Both, *original.Checks[1].Both, *original.Checks[2].Both}
	for i := 10; i <= 14; i++ {
		pins = append(pins, pin(i, "board"))
	}
	layers := []object{}
	groups := map[string]int{"smoke": 11}
	desktop := []string{"PKG-05", "SVC-01", "SVC-02", "USR-02", "DSK-01", "DSK-02", "DSK-03", "APP-01", "APP-02"}
	for i, key := range []string{"delivery", "kernel", "io", "system", "media", "desktop", "power"} {
		layer := object{"key": key, "title": "Example " + key}
		layers = append(layers, layer)
		if i > 0 && i < 6 {
			layer["group_id"] = 100 + i
			board := [][]string{nil, {"FW-01", "SYS-03"}, {"NET-01"}, {"PKG-01"}, {"GPU-01"}, desktop}[i]
			var checks []object
			for _, id := range board {
				ref := pin(40+len(original.Checks), "board")
				original.Checks = append(original.Checks, ReleaseCheck{ID: id, Title: id, Mode: "board"})
				checks = append(checks, object{"check": id, "ref": ref})
			}
			layer["board"] = checks
		}
		if key == "kernel" {
			layer["daily"] = []string{"SYS-08", "SYS-09", "SYS-11", "TX-13", "TX-14"}
		}
		if key == "media" {
			layer["daily"] = []string{"TX-10", "TX-11", "TX-12"}
		}
		if station := map[string][]string{"system": {"system"}, "desktop": {"setup", "login", "desktop-basics", "desktop", "pinyin", "applications", "appearance", "sound", "camera", "video-site"}, "power": {"aging"}}[key]; len(station) > 0 {
			layer["station"] = station
			for _, v := range station {
				if v != "video-site" {
					groups[v] = 11 + len(groups)
				}
			}
		}
	}
	system := []object{{"ref": pin(90, "board"), "title": "Before"}, {"ref": pin(91, "pc"), "title": "After"}}
	rounds := object{"RBT-01": 3, "PWR-02": 10, "aging": 500}
	selection := object{"rounds": rounds, "layers": layers, "groups": groups, "batch_titles": []string{"A", "B", "C", "D", "E"}, "system": system}
	root := t.TempDir()
	write := func(base, name string, data any) {
		b, err := json.Marshal(data)
		if err != nil || os.WriteFile(filepath.Join(base, name), b, 0600) != nil {
			t.Fatal("write", name, err)
		}
	}
	source := object{"release_plan": original, "gui_checks": profiles}
	write(root, "visual-cases.json", source)
	load := func(base string) *ReleaseIndex {
		write(root, "release-batch.json", object{"version": 1, "pins": pins, "selection": selection})
		idx, e := InstalledReleaseIndex(base, root)
		if e != nil || idx == nil {
			t.Fatal(e)
		}
		return idx
	}
	idx := load(root)
	if !idx.HasBatch() || idx.Selection() == nil || len(idx.Selection().Layers) != 7 {
		t.Fatal("missing selection")
	}
	if r := idx.Selection().Rounds; r["PWR-02"] != 10 || r["RBT-01"] != 3 || r["aging"] != 500 {
		t.Fatal("changed daily / station rounds", r)
	}
	for _, model := range []string{"spacemit k1-x MUSE-Pi-Pro board", "SpacemiT K3 Pico-ITX", "SpacemiT K3 CoM260 IFX"} {
		for _, row := range idx.Selection().Layers {
			_, ids, e := idx.ForSelection("board", row.Key, model)
			if (e == nil) != (row.Group != 0) || !slices.Equal(ids, row.Checks) {
				t.Fatalf("%s: %v %v", row.Key, ids, e)
			}
		}
		if _, ids, e := idx.ForSelection("daily-batch", "", model); e != nil || len(ids) != 8 || ids[3] != "TX-10" {
			t.Fatal(ids, e)
		}
		_, ids, e := idx.ForSelection("system", "", model)
		if (e == nil) != (BoardChip(model) == "K3") || e == nil && !slices.Equal(ids, []string{"TX-90", "TX-91"}) {
			t.Fatal(ids, e)
		}
		for _, check := range idx.Checks {
			if check.Mode == "system" {
				env, err := idx.Environment(check.K3.Code, "", "Debian", false)
				if err != nil || !env.Debian || env.GNOME || env.Chip != "K3" || (env.BindDebianModel(model) == nil) != (BoardChip(model) == "K3") {
					t.Fatal("system supplement on wrong chip or desktop policy", check.ID, env, err)
				}
			}
			if check.Mode != "board" {
				continue
			}
			env, e := idx.Environment(check.Both.Code, "", "Debian", false)
			if e != nil || !env.Debian || env.BindDebianModel(model) != nil || env.GNOME != slices.Contains(desktop, check.ID) {
				t.Fatal(check.ID, env, e)
			}
			if _, e := env.Check("debian\nother\n" + model + "\nabsent\n"); (e != nil) != env.GNOME {
				t.Fatal("incorrect desktop dependency", check.ID)
			}
			if _, e := env.Check("debian\ngnome\n" + model + "\npresent\n"); e != nil {
				t.Fatal(check.ID, e)
			}
			if _, e := env.Check("other\ngnome\n" + model + "\npresent\n"); e == nil {
				t.Fatal("wrong system")
			}
			if model == "SpacemiT K3 CoM260 IFX" {
				if _, e := env.Check("debian\ngnome\nSpacemiT K3 CoM260\npresent\n"); e == nil {
					t.Fatal("qualified IFX model changed after review")
				}
			}
			if env.BindDebianModel("SpacemiT K3 Deb1") == nil {
				t.Fatal("unexpected unqualified model")
			}
		}
	}
	if _, _, e := idx.ForSelection("board", "io", "SpacemiT K3 Deb1"); e == nil {
		t.Fatal("unqualified board")
	}
	// A stale local catalogue keeps the legacy smoke pins, never the additional groups.
	base := t.TempDir()
	source["note"] = "local"
	write(base, "visual-cases.json", source)
	if old := load(base); old.Selection() != nil || !old.HasBatch() {
		t.Fatal("mixed revisions")
	}
	invalid := func() {
		t.Helper()
		if got := load(root); got.Selection() != nil || got.HasBatch() || len(got.Checks) != len(original.Checks) || got.Checks[6].Both != nil {
			t.Fatal("partial selection")
		}
	}
	for _, n := range []any{0, -1, 500, true} {
		rounds["PWR-02"] = n
		invalid()
	}
	rounds["PWR-02"] = 10
	group := layers[1]["group_id"]
	layers[1]["group_id"] = groups["smoke"]
	invalid()
	layers[1]["group_id"] = group
	layers[6]["daily"] = []string{"RBT-01"}
	invalid()
	delete(layers[6], "daily")
	layers[1]["board"].([]object)[0], layers[5]["board"].([]object)[0] = layers[5]["board"].([]object)[0], layers[1]["board"].([]object)[0]
	invalid()
	layers[1]["board"].([]object)[0], layers[5]["board"].([]object)[0] = layers[5]["board"].([]object)[0], layers[1]["board"].([]object)[0]
	system[1]["ref"] = pin(91, "board")
	invalid()
	system[1]["ref"] = pin(90, "pc")
	invalid()
}

func TestCompleteScopeExcludesLabAndStandaloneChecks(t *testing.T) {
	v := &StationSelection{Layers: make([]ReleaseLayer, 7), Groups: map[string]int{"smoke": 1}, Batch: make([]string, 8), System: []string{"A", "B"}}
	v.Full = []ReleaseGroup{{Suite: "daily-batch", Group: 1, Checks: v.Batch}}
	for i, layer := range []string{"kernel", "io", "system", "media", "desktop"} {
		l := ReleaseLayer{Key: layer, Group: 2 + i, Checks: make([]string, boardLayerSizes[i])}
		v.Layers[i+1] = l
		v.Full = append(v.Full, ReleaseGroup{"board", layer, l.Group, l.Checks})
	}
	if _, e := v.FullGroups("version", "K3", true); e == nil {
		t.Fatal("incomplete version")
	}
	for i, suite := range []string{"system", "login", "desktop-basics", "desktop", "pinyin", "applications", "appearance", "sound", "video-site", "aging"} {
		g := ReleaseGroup{Suite: suite, Group: 10 + i, Layer: "desktop", Checks: []string{suite}}
		switch suite {
		case "system":
			g.Layer, g.Checks = "system", v.System
		case "aging":
			g.Layer, g.Checks = "power", []string{"RBT-01", "PWR-02"}
		case "video-site":
			g.Group = 0
		}
		v.Groups[suite] = g.Group
		v.Full = append(v.Full, g)
	}
	for _, chip := range []string{"K1", "K3"} {
		for _, video := range []bool{true, false} {
			daily, e := v.FullGroups("daily", chip, video)
			if e != nil || len(daily) != 6 || !daily[5].Batched() || daily[5].Visual() {
				t.Fatal(daily, e)
			}
			version, e := v.FullGroups("version", chip, video)
			var suites []string
			for _, g := range version {
				suites = append(suites, g.Suite)
			}
			if e != nil || !slices.Equal(suites[:6], []string{"daily-batch", "board", "board", "board", "board", "board"}) ||
				slices.Contains(suites, "system") != (chip == "K3") || slices.Contains(suites, "video-site") != video ||
				suites[len(suites)-1] != "aging" {
				t.Fatal(suites, e)
			}
		}
	}
	if _, e := v.FullGroups("release", "K3", true); e == nil {
		t.Fatal("legacy release silently expanded")
	}
}
