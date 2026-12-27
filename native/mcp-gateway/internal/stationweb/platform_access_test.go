//go:build decklab_registry_slice

package stationweb

import (
	"net/http"
	"testing"
)

func TestMacAccessKeepsSerialSetup(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }, nil)
	for _, platform := range []string{"darwin", "linux", "windows"} {
		for _, demo := range []bool{false, true} {
			for _, owner := range []bool{false, true} {
				access := object{
					"board_recovery_authorized": owner, "maintainer_recovery_authorized": owner,
					"usb_topology_enabled": owner, "desktop_preview_enabled": owner, "desktop_quick_connect_enabled": owner,
				}
				s.applyPlatformAccess(t.Context(), access, platform, demo)
				mac := platform == "darwin"
				if access["board_recovery_authorized"] != (owner && !demo) ||
					access["maintainer_recovery_authorized"] != (owner && !demo) ||
					access["usb_topology_enabled"] != (owner && (!mac || demo)) ||
					access["desktop_preview_enabled"] != (owner && !mac && !demo) ||
					access["desktop_quick_connect_enabled"] != (owner && !mac && !demo) ||
					(access["flashing_enabled"] == false) != (mac && !demo) ||
					(access["collector_capabilities_pending"] == true) != (mac && !demo && owner) {
					t.Fatal(platform, demo, owner, access)
				}
			}
		}
	}
}

func TestMacMaintainerUSBAccessRecoversAfterCollectorReload(t *testing.T) {
	ready := false
	s := fixture(t, func(w http.ResponseWriter, _ *http.Request) {
		if !ready {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		reply(w, http.StatusOK, object{"features": object{"flashing": true, "usb_topology": true}})
	}, nil)
	for _, ready = range []bool{false, true} {
		out := object{"board_recovery_authorized": false, "maintainer_recovery_authorized": true, "usb_topology_enabled": false}
		s.applyPlatformAccess(t.Context(), out, "darwin", false)
		if (out["collector_capabilities_pending"] == true) != !ready || out["flashing_enabled"] != ready ||
			out["board_recovery_authorized"] != false || out["usb_topology_enabled"] != false {
			t.Fatal(ready, out)
		}
	}
}

func TestMacUSBAccessFollowsCollector(t *testing.T) {
	var enabled, topology any
	calls := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "GET" || r.URL.Path != "/api/capabilities" || r.Header.Get("X-DeckLab-Owner") != "" {
			t.Error("unexpected discovery", r)
		}
		reply(w, 200, object{"features": object{"flashing": enabled, "usb_topology": topology}})
	}, nil)
	for _, enabled = range []any{true, false, "true", nil} {
		out := object{"board_recovery_authorized": false}
		s.applyPlatformAccess(t.Context(), out, "darwin", false)
		if out["flashing_enabled"] != (enabled == true) || out["usb_topology_enabled"] != false ||
			out["board_recovery_authorized"] != false || out["desktop_preview_enabled"] != false {
			t.Fatal(enabled, out)
		}
	}
	for _, topology = range []any{true, false, "true", nil} {
		for _, owner := range []bool{true, false} {
			out := object{"board_recovery_authorized": owner, "usb_topology_enabled": owner}
			s.applyPlatformAccess(t.Context(), out, "darwin", false)
			if out["collector_capabilities_pending"] != nil || out["usb_topology_enabled"] != (owner && topology == true) || out["flashing_enabled"] != false {
				t.Fatal("topology requires the owner and explicit support, independent of flashing", owner, topology, out)
			}
		}
	}
	if calls != 12 {
		t.Fatal("stale capability result", calls)
	}
}

func TestMacDesktopAccessRequiresComponentAndGrant(t *testing.T) {
	var feature any
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, object{"features": object{"desktop": feature, "adb": feature}})
	}, nil)
	for _, feature = range []any{false, true, "true", nil} {
		for _, preview := range []bool{true, false} {
			for _, quick := range []bool{true, false} {
				out := object{"desktop_preview_enabled": preview, "desktop_quick_connect_enabled": quick}
				s.applyPlatformAccess(t.Context(), out, "darwin", false)
				if out["desktop_preview_enabled"] != (feature == true && preview) ||
					out["desktop_quick_connect_enabled"] != (feature == true && quick) || out["adb_enabled"] != (feature == true) {
					t.Fatal("incorrect Mac component access", feature, out)
				}
			}
		}
	}
}
