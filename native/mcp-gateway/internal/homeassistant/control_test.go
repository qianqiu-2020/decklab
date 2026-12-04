package homeassistant

import (
	"strings"
	"testing"
)

func TestControlTokenLength(t *testing.T) {
	target := Target{Origin: "https://example.test", Key: "fixture/0",
		Action: "reset", Entity: "switch.fixture_board_0_reset"}
	for _, length := range []int{0, 1, 4096, 4097} {
		target.Token = strings.Repeat("a", length)
		want := length > 0 && length <= 4096
		if target.Valid() != want {
			t.Errorf("token length %d: expected valid=%v", length, want)
		}
	}
}

func TestPowerActionsRequireMatchingEntityOnSlotZero(t *testing.T) {
	for _, tc := range []struct {
		key, action, entity string
		valid               bool
	}{
		{"fixture/0", "power-on", "button.fixture_board_0_power_on", true},
		{"fixture/0", "power-off", "button.fixture_board_0_power_off", true},
		{"fixture/0", "power-off", "button.fixture_board_0_power_on", false},
		{"fixture/1", "power-off", "button.fixture_board_1_power_off", false},
		{"fixture/1", "power-on", "button.fixture_board_0_power_on", false},
		{"fixture/0", "power-on", "button.fixture_board_0_power_key", true},
		{"fixture/0", "power-off", "button.fixture_board_0_power_key", true},
		{"fixture/0", "wake", "button.fixture_board_0_power_key", true},
		{"fixture/1", "wake", "button.fixture_board_0_power_key", false},
		{"fixture/0", "reset", "button.fixture_board_0_power_key", false},
		{"fixture/1", "power-off", "button.fixture_board_0_power_key", false},
		{"fixture/0", "power-on", "switch.fixture_board_0_power_key", false},
	} {
		target := Target{Origin: "https://example.test", Token: "fixture-token", Key: tc.key, Action: tc.action, Entity: tc.entity}
		if target.Valid() != tc.valid {
			t.Errorf("%s %s %s: expected valid=%v", tc.key, tc.action, tc.entity, tc.valid)
		}
	}
}
