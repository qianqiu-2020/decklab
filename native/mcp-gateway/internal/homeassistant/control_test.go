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
