package stationcli

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationapi"
)

func TestFlashPlanVerificationDefault(t *testing.T) {
	for args, expected := range map[string]string{"": "none", "--mode full": "none", "--mode partitions": "if-supported", "--mode boot-card": "none", "--mode production-card": "none", "--mode boot-card --verify required": "required", "--mode production-card --verify if-supported": "if-supported", "--verify required": "required", "--verify if-supported": "if-supported", "--verify none": "none"} {
		var c invocation
		if err := c.parse(strings.Fields("flash-plan " + args)); err != nil || c.options["verify"] != expected {
			t.Fatal(args, c.options["verify"], err)
		}
	}
}

func TestTaskCommandCursor(t *testing.T) {
	var inv invocation
	if err := inv.parse([]string{"task", "example", "--commands-after", "10", "--commands-limit", "100"}); err != nil || inv.integer("commands_after") != 10 || inv.integer("commands_limit") != 100 {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"--commands-limit", "0"}, {"--commands-limit", "101"}, {"--commands-after", "-1"}} {
		var bad invocation
		if bad.parse([]string{"task", "example", pair[0], pair[1]}) == nil {
			t.Fatal(pair)
		}
	}
}

func TestInputOwnerChannels(t *testing.T) {
	for _, name := range []string{"serial", "adb", "ssh", "other"} {
		var c invocation
		if err := c.parse([]string{"input-owner", "--channel", name}); (err == nil) != (name != "other") {
			t.Fatal(name, err)
		}
	}
	var c invocation
	if err := c.parse([]string{"input-owner"}); err != nil || c.has("channel") {
		t.Fatal("implicit channel changed the query", err)
	}
	for _, kind := range []string{"ssh", "adb"} {
		var named invocation
		if err := named.parse([]string{"input-owner", "--channel", kind, "--session-name", "monitor"}); err != nil || named.options["session_name"] != "monitor" {
			t.Fatal(kind, err)
		}
	}
	for _, raw := range []string{"--session-name monitor", "--channel serial --session-name monitor", "--channel ssh --session-name @bad"} {
		var invalid invocation
		if invalid.parse(strings.Fields("input-owner "+raw)) == nil {
			t.Fatal(raw)
		}
	}
}

func TestSSHNewSession(t *testing.T) {
	for _, kind := range []string{"ssh-connect", "adb-connect", "identify"} {
		var c invocation
		if err := c.parse([]string{"task-start", kind, "--new-session"}); (err == nil) != (kind == "ssh-connect") {
			t.Fatal(kind, err)
		}
	}
}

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

func TestIdentifyLoginOS(t *testing.T) {
	for _, prefix := range []string{"task-start identify", "identify"} {
		var c invocation
		if err := c.parse(strings.Fields(prefix + " --login-os debian")); err != nil || c.options["login_os"] != "debian" {
			t.Fatal("identification hint", prefix, err)
		}
	}
	for _, raw := range []string{"task-start ssh-enable --login-os debian", "identify --login-os unsupported", "identify --login-os bianbu --init-boot-marker"} {
		var c invocation
		if c.parse(strings.Fields(raw)) == nil {
			t.Fatal("unexpected login selection", raw)
		}
	}
}

func TestIdentifyLoginSubmission(t *testing.T) {
	for _, prefix := range []string{"identify", "task-start identify"} {
		t.Run(prefix, func(t *testing.T) {
			var inv invocation
			if e := inv.parse(strings.Fields(prefix + " --login-os debian")); e != nil {
				t.Fatal(e)
			}
			a := stationapi.Attachment{Key: "pending", Connection: "original"}
			calls := 0
			api := stationapi.InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/capabilities":
					io.WriteString(w, `{"api_version":1,"contract":{"name":"decklab-execution","revision":1},
"tasks":{"identify_login_os_parameter":"login_os","request_dedup":{"supported":true,"persistent":true,"parameter":"request_id","scope":["actor","request_id"],"kinds":["identify"]},
"request_lookup":{"supported":true,"endpoint":"/api/task","parameter":"request_id"},
"outcome":{"field":"outcome","independent_of_state":true,"values":["verified","unknown","not-issued","issued","observed","acknowledged"]}}}`)
				case "/api/task-start":
					calls++
					var d fields
					if err := json.NewDecoder(r.Body).Decode(&d); err != nil || d["connection_id"] != a.Connection || d["kind"] != "identify" || d["login_os"] != "debian" || d["request_id"] == nil {
						t.Error("missing identification target")
					}
					json.NewEncoder(w).Encode(fields{"task": fields{"id": "original-task", "state": "completed", "request_id": d["request_id"], "kind": "identify", "targets": []any{fields{"connection_id": a.Connection}}, "result": fields{"os_id": "ubuntu"}}})
				default:
					t.Error("unexpected request", r.URL.Path)
				}
			})).Session("Bearer sample", "web", "")
			data, e := inv.perform(t.Context(), api, a, stationapi.Attachment{}, nil)
			if e != nil || calls != 1 {
				t.Fatal(e, calls)
			}
			if prefix == "identify" && data["os_id"] != "ubuntu" || prefix != "identify" && data["task"] == nil {
				t.Error("lost identification result")
			}
		})
	}
}

func TestDriverActionOptions(t *testing.T) {
	revision := strings.Repeat("d", 64)
	pins := " --connection-id link --wiring-revision " + revision
	custom := "task-start hardware-driver --driver-action read-v" + pins + " --request-id measure-01"
	for _, bad := range []string{
		"task-start hardware-driver" + pins,
		strings.Replace(custom, " --request-id measure-01", "", 1),
		strings.Replace(custom, " --connection-id link", "", 1),
		strings.Replace(custom, " --wiring-revision "+revision, "", 1),
		strings.Replace(custom, "read-v", "reset", 1),
		strings.Replace(custom, "hardware-driver", "hardware-reset", 1),
		"task-start identify" + pins,
		"task-start hardware-reset" + pins + " --request-id=",
		custom + " --send-hex 00",
	} {
		var c invocation
		if c.parse(strings.Fields(bad)) == nil {
			t.Fatal("accepted", bad)
		}
	}
	for _, cmd := range []string{custom, "task-start hardware-reset" + pins, "task-start hardware-wake"} {
		var inv invocation
		if err := inv.parse(strings.Fields(cmd)); err != nil {
			t.Fatal(cmd, err)
		}
		board := stationapi.Attachment{Key: "port", Serial: "DEMO", Connection: "link"}
		calls := 0
		api := stationapi.InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/capabilities":
				io.WriteString(w, `{"api_version":1,"contract":{"name":"decklab-execution","revision":1},
"tasks":{"request_dedup":{"supported":true,"persistent":true,"parameter":"request_id","scope":["actor","request_id"],"kinds":["hardware-driver","hardware-reset","hardware-wake"]},
"request_lookup":{"supported":true,"endpoint":"/api/task","parameter":"request_id"},
"outcome":{"field":"outcome","independent_of_state":true,"values":["verified","unknown","not-issued","issued","observed","acknowledged"]}}}`)
			case "/api/task-start":
				calls++
				var p fields
				if json.NewDecoder(r.Body).Decode(&p) != nil || p["serial"] != board.Serial || p["connection_id"] != board.Connection || p["kind"] != inv.options["kind"] || p["request_id"] == nil {
					t.Error("lost submission target")
				}
				if inv.has("wiring_revision") && p["wiring_revision"] != revision {
					t.Error("lost wiring pin")
				}
				if cmd == custom && (p["driver_action"] != "read-v" || p["request_id"] != "measure-01") || cmd != custom && p["driver_action"] != nil {
					t.Error("wrong action")
				}
				json.NewEncoder(w).Encode(fields{"task": fields{"id": "task", "state": "queued", "kind": p["kind"], "request_id": p["request_id"], "targets": []fields{{"serial": board.Serial, "connection_id": board.Connection}}}})
			default:
				t.Error("unexpected request", r.URL.Path)
			}
		})).Session("Bearer sample", "agent", "")
		if inv.has("connection_id") {
			stale := board
			stale.Connection = "new"
			if _, err := inv.perform(t.Context(), api, stale, stationapi.Attachment{}, nil); err == nil || calls != 0 {
				t.Fatal("followed a replacement connection")
			}
		}
		if _, err := inv.perform(t.Context(), api, board, stationapi.Attachment{}, nil); err != nil || calls != 1 {
			t.Fatal(cmd, err, calls)
		}
	}
}
