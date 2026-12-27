//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"decklab/mcp-gateway/internal/stationboard"
)

func TestBoardPluginCollectorOwnership(t *testing.T) {
	base := t.TempDir()
	s := &Station{ctx: t.Context(), config: Options{Base: base, Version: "1.2.3"}}
	for _, data := range []object{nil, {"id": "modbus-driver"}} {
		if status, _, _ := s.boardPlugins(request{data: data}); status != 403 {
			t.Fatal("non-owner reached the plugin market", status)
		}
	}
	check := func(data object, expected int) object {
		t.Helper()
		status, result, err := s.boardPlugins(request{owner: true, data: data})
		if status != expected || err != nil {
			t.Fatal(status, err)
		}
		return result
	}
	list := check(nil, 200)
	// A standalone test binary has no adjacent Mac driver archives or bundle manifest.
	// The complete macOS bundle exercises both driver installs in check_macos.py.
	if !stationboard.Supported() || runtime.GOOS == "darwin" {
		if list["available"] != false || text(list, "unavailable_reason") == "" || len(list["plugins"].([]object)) != 0 {
			t.Fatal("missing reason")
		}
		check(object{"id": "modbus-driver"}, 409)
		return
	}
	if list["available"] != true || len(list["plugins"].([]object)) != 2 {
		t.Fatal("missing plugin catalog")
	}
	check(object{"id": "unknown"}, 400)
	check(object{"id": "modbus-driver", "path": "/other"}, 400)
	// The installed plugin is returned synchronously without contacting a release site.
	dir := filepath.Join(base, "board-drivers", "modbus-driver", s.config.Version)
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"manifest.json", "receipt.json"} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if state := check(nil, 200)["plugins"].([]object)[1]; state["state"] != "failed" || state["manifest"] != "" {
		t.Fatal("collector advertised a driver with no executable", state)
	}
	binary := "decklab-modbus-driver"
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if e := os.WriteFile(filepath.Join(dir, binary), []byte("fixture executable"), 0755); e != nil {
		t.Fatal(e)
	}
	if result := check(object{"id": "modbus-driver"}, 202); result["state"] != "installed" {
		t.Fatal("collector did not recognize installed driver")
	}
}
