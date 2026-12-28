//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationboard"
)

func TestSerialDriverPreviewAndEnabledBindingsAgree(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "examples", "serial-drivers", "relay.json"))
	if err != nil {
		t.Fatal(err)
	}
	relay := string(data)
	// Both requests close coil zero only at slot zero. Import cannot
	// assume a slot, whereas preview and activation know the binding.
	conflict := strings.Replace(relay, "05 00 {slot} 00 00", "05 00 00 FF 00", 1)
	for _, tc := range []struct {
		source     string
		slot, unit int
		reject     string
	}{
		{relay, 0, 0, "1 至 247"},
		{relay, 255, 247, ""},
		{relay, 0, 248, "1 至 247"},
		{conflict, 0, 1, "上电和断电"},
		{conflict, 1, 1, ""},
	} {
		input := object{"profile_json": tc.source}
		status, imported, err := previewSerialDriver(request{owner: true, data: input})
		if err != nil || status != 200 || imported["frames"] != nil {
			t.Fatalf("invalid profile-only import: %d %v", status, err)
		}
		row := object{"profile": imported["profile"], "port": "COM37", "serial": "BOARD-1",
			"unit": tc.unit, "slot": tc.slot, "enabled": false, "allow_agent": false}
		doc := object{"serial_drivers": []any{row}}
		if err := stationboard.CheckSerialDrivers(doc); err != nil {
			t.Fatalf("disabled draft should remain editable: %v", err)
		}
		input["slot"], input["unit"], row["enabled"] = tc.slot, tc.unit, true
		status, preview, previewErr := previewSerialDriver(request{owner: true, data: input})
		bindingErr := stationboard.CheckSerialDrivers(doc)
		if tc.reject == "" {
			if status != 200 || preview["frames"] == nil || previewErr != nil || bindingErr != nil {
				t.Fatalf("valid binding rejected: %d %v %v", status, previewErr, bindingErr)
			}
		} else if status != 400 || preview != nil || previewErr == nil || bindingErr == nil ||
			!strings.Contains(previewErr.Error(), tc.reject) || !strings.Contains(bindingErr.Error(), tc.reject) {
			t.Fatalf("expected %q in preview and activation: %d %v %v", tc.reject, status, previewErr, bindingErr)
		}
	}
}
