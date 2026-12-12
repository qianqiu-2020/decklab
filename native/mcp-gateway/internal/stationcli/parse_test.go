package stationcli

import (
	"strings"
	"testing"
)

func TestParseExplicitActionsOnly(t *testing.T) {
	for _, raw := range []string{"flash-recovery t --attempt-id x --reason v", "flash-selection t --layout-digest h --partition a b", "send --file - --text abc", "send", "exec --timeout NaN --command x", "task-start not-supported", "read --off -1", "boot-log --id z --latest", "file-get --remote x --channel unsupported", "flash-start x --request-id req --binding-revision -3", "--url --device x task a", "--http-timeout 3601 health", "task x y", "rename --label", "task-request"} {
		var c invocation
		if c.parse(strings.Fields(raw)) == nil {
			t.Fatal("accepted", raw)
		}
	}
	t.Setenv("DECKLAB_URL", "https://example.test")
	t.Setenv("SERIALD_ACTOR", "fallback")
	t.Setenv("DECKLAB_ACTOR", "local")
	var c invocation
	if err := c.parse(strings.Fields("--actor=cli --device port:x task-start --request-id abc12345 identify")); err != nil || c.options["actor"] != "cli" || c.options["url"] != "https://example.test" || c.options["request_id"] != "abc12345" {
		t.Fatal(err)
	}
}
