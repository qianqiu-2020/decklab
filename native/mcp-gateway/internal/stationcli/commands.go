package stationcli

// Command names and flags are part of the standalone client contract.
// A positional argument has no leading dashes. Each partition is a triple.
type option struct {
	name, kind              string
	required                bool
	fallback, choices, help string
}
type command struct {
	description string
	options     []option
}

var loginOS = option{"--login-os", "text", false, "", "bianbu debian ubuntu buildroot", "select a login profile for this Linux serial identification only"}

func usbOptions(opts ...option) []option {
	return append([]option{
		{"--target-id", "text", false, "", "", "USB target ID from flash-targets (instead of --device)"},
		{"--target-generation", "text", false, "", "", "generation for this exact USB attachment"},
		{"--serial", "text", false, "", "", "expected board serial, required for USB upload, preview and write"},
	}, opts...)
}

var usbRequest = option{"--request-id", "text", true, "", "", "stable request ID; check task-request before retrying"}

var (
	channelSerial     = option{"--serial", "text", false, "", "", "board serial from channels, omit for a standalone probe or managed port"}
	channelConnection = option{"--connection-id", "text", false, "", "", "exact connection_id supplied by channels"}
	channelRequest    = option{"--request-id", "text", true, "", "", "stable request ID, check channel-request before retrying"}
	channelSession    = option{"--session-id", "text", true, "", "", "session_id from channel-open"}
	channelTTL        = option{"--ttl", "int", false, "", "", "session seconds from 30 to 3600, default 300"}
)

var commands = map[string]command{
	"channels": {"discover permitted extension channels, actions and current bindings", []option{
		{"--channel", "text", false, "", "", "channel id"}, channelSerial, channelConnection}},
	"channel-open": {"reserve a listed channel with its exact binding and probe generation", []option{
		{"--channel", "text", true, "", "", "channel id from channels"},
		{"--revision", "text", true, "", "", "channel configuration revision"},
		{"--generation", "text", true, "", "", "current probe generation"},
		channelSerial, channelConnection, channelTTL, channelRequest}},
	"channel-call": {"invoke one declared operation, never replay an uncertain write", []option{
		channelSession, channelRequest, {"--operation", "text", true, "", "", "action id from channels"},
		{"--params", "text", false, "", "", "JSON object containing declared parameters only"}}},
	"channel-renew":   {"renew your extension session", []option{channelSession, channelTTL, channelRequest}},
	"channel-close":   {"close your extension session", []option{channelSession, channelRequest}},
	"channel-request": {"check the original extension request using the same client and credential", []option{channelRequest}},
	"flash-targets":   {"list USB download targets without a UART; the owner must identify unknown boards in the Web UI or use owner credentials and --actor web", []option{}},
	"flash-probe":     {"inspect one selected USB download target", usbOptions()},
	"flash-identify":  {"read board identity via a temporary loader without a UART (unknown boards require the owner or an all-device maintainer)", usbOptions(usbRequest)},
	"flash-download":  {"download and seal an image URL for this USB target", usbOptions(usbRequest, option{"--image-url", "text", true, "", "", "source URL"}, option{"--sha256", "text", false, "", "", "trusted archive SHA-256"})},
	"flash-disks": {"inspect system disks or separately find removable card targets", usbOptions(usbRequest,
		option{"--binding-revision", "nonnegative", true, "", "", "current revision from flash-capabilities"},
		option{"--removable", "flag", false, "", "", "only list SD cards and supported USB drives on the board"})},
	"": {"Operate a DeckLab station. Use --device for a registered device or flash-targets for USB without a UART.", []option{{"--url", "text", false, "http://127.0.0.1:8898", "", ""},
		{"--http-timeout", "positive_timeout", false, "180", "", ""},
		{"--token", "text", false, "", "", "access token; defaults to DECKLAB_TOKEN"},
		{"--device", "text", false, "", "", "device label (key), immutable board serial, or port:<alias>"},
		{"--actor", "text", false, "agent", "", "operator name shown in history, e.g. claude-code/session-name"},
		{"--ssh-user", "text", false, "", "", "SSH login user for this request; otherwise server configuration"},
		{"--ssh-password", "text", false, "", "", "SSH password for this request; prefer the environment variable"}}},
	"health":             {"show collector process health and uptime", []option{}},
	"devices":            {"list devices without probing them", []option{}},
	"capabilities":       {"show supported protocol features without accessing boards", []option{}},
	"diagnostics":        {"export a sanitized platform summary without logs or credentials", []option{}},
	"hardware":           {"list configured board hardware actions without executing them", []option{}},
	"flash-capabilities": {"inspect configured flashing capabilities without resetting the board", usbOptions()},
	"flash-upload":       {"stage an image with size/SHA-256 verification; does not flash", usbOptions(option{"--local", "text", true, "", "", "local image or flashing package"})},
	"flash-plan": {"preview exact image/partition writes; does not reset or flash", append(usbOptions(), []option{{"--artifact", "text", false, "", "", "sealed image artifact returned by flash-upload"},
		{"--mode", "text", false, "full", "full partitions boot-card production-card", ""},
		{"--partition", "partition", false, "", "", "explicit storage/partition and sealed payload; omit to prepare partition selection"},
		{"--verify", "text", false, "", "none required if-supported", "full images and cards default to none, partitions to if-supported"},
		{"--target-storage", "text", false, "", "", "explicit storage ID for a complete disk image"},
		{"--media-id", "text", false, "", "", "media_id from flash-disks --removable for card modes"},
		{"--firmware-artifact", "text", false, "", "", "separate sealed NOR firmware for a full USB-target preview"},
		{"--firmware-table", "text", false, "", "", "NOR table in the system archive for a full USB-target preview"},
		{"--binding-revision", "nonnegative", false, "", "", "required for a USB preview"},
		{"--request-id", "text", false, "", "", "required for a USB preview"}}...)},
	"flash-start": {"start one previewed flash; assumes download mode is ready", append(usbOptions(), []option{{"plan_id", "text", true, "", "", ""},
		{"--binding-revision", "nonnegative", true, "", "", ""},
		{"--request-id", "text", true, "", "", "stable submission ID; query task-request after a lost response"}}...)},
	"flash-events": {"read bounded flash events after a saved cursor", usbOptions(option{"id", "text", true, "", "", "flash task ID"},
		option{"--after", "nonnegative", false, "0", "", ""})},
	"flash-selection": {"preview selected partitions in an awaiting-selection task", []option{{"id", "text", true, "", "", "original flash task ID"},
		{"--layout-digest", "text", true, "", "", "actual layout digest returned by the task"},
		{"--partition", "partition", true, "", "", ""}}},
	"flash-continue": {"submit the final preview to the same waiting flash task", []option{{"id", "text", true, "", "", "original flash task ID"},
		{"--layout-digest", "text", true, "", "", ""},
		{"--plan-id", "text", true, "", "", "plan returned by flash-selection"},
		{"--request-id", "text", true, "", "", "stable ID for this exact selection submission"}}},
	"flash-recovery": {"confirm a stopped executor and release its recovery hold; web owner only", []option{{"id", "text", true, "", "", "original interrupted or failed flash task ID"},
		{"--attempt-id", "text", true, "", "", "original execution attempt from task details"},
		{"--reason", "text", true, "", "", "how execution termination was independently checked"},
		{"--confirm-stopped", "flag", true, "", "", "explicit confirmation that no executor process remains active"}}},
	"tasks": {"list durable tasks; optionally select a device", []option{{"--limit", "nonnegative", false, "20", "", ""},
		{"--offset", "nonnegative", false, "0", "", ""}}},
	"task": {"read a durable task by ID", []option{{"id", "text", true, "", "", ""},
		{"--commands-after", "nonnegative", false, "", "", "for a command session, read entries after this index (0 for the first page)"},
		{"--commands-limit", "nonnegative", false, "", "", "command entries per page (1–100, default 20)"}}},
	"task-request": {"query an original durable submission without resending it", []option{{"request_id", "text", true, "", "", ""}}},
	"task-cancel":  {"request cancellation of a durable task", []option{{"id", "text", true, "", "", ""}}},
	"file-fetch": {"save a completed download task with size/SHA-256 verification", []option{{"id", "text", true, "", "", "completed file-download task ID"},
		{"--local", "text", true, "", "", ""},
		{"--overwrite", "flag", false, "", "", ""}}},
	"task-start": {"start a background device operation", []option{{"kind", "text", true, "", "identify ssh-enable ssh-connect adb-connect hardware-power-on hardware-power-off hardware-reset hardware-enter-download hardware-flash hardware-wake hardware-driver", ""},
		loginOS,
		{"--new-session", "flag", false, "", "", "open a separate SSH terminal (ssh-connect only)"},
		{"--driver-action", "text", false, "", "", "custom action ID from hardware serial_drivers (hardware-driver only)"},
		{"--wiring-revision", "text", false, "", "", "reviewed hardware revision, required for a custom action"},
		{"--connection-id", "text", false, "", "", "reviewed hardware connection from devices, required for a custom action"},
		{"--request-id", "text", false, "", "", "stable request ID; required for hardware-driver, otherwise generated once if omitted"}}},
	"adb-command": {"start an audited ADB shell task on an identified USB board", []option{{"command", "text", true, "", "", "board shell text, saved with its output in the task record"},
		{"--timeout", "int", false, "60", "", "seconds to wait for the ADB receipt"},
		{"--request-id", "text", false, "", "", "stable attempt ID; generated once if omitted"}}},
	"operation":        {"show the active serial operation and cancellation ID", []option{}},
	"operation-cancel": {"cancel your active serial operation by ID", []option{{"id", "text", true, "", "", "operation ID returned by operation"}}},
	"input-claim":      {"reserve serial input for your actor; others can watch", []option{}},
	"input-owner": {"show public board and channel leases", []option{
		{"--channel", "text", false, "", "serial adb ssh", "show only this command channel"},
		{"--session-name", "text", false, "", "", "select this caller's named ADB or SSH session"},
	}},
	"input-release": {"release your serial input reservation", []option{{"id", "text", true, "", "", "reservation ID returned by input-claim or operation"}}},
	"read": {"read captured output; save off for the next call", []option{{"--sid", "text", false, "serial", "", ""},
		{"--off", "nonnegative", false, "0", "", ""},
		{"--tail", "nonnegative", false, "16384", "", "maximum bytes; 0 returns all"}}},
	"send": {"send terminal input; does not wait for a command result", []option{{"--sid", "text", false, "serial", "", ""},
		{"--text", "text", false, "", "", ""},
		{"--file", "text", false, "", "", "UTF-8 input file, or - for stdin"},
		{"--enter", "flag", false, "", "", "append CR (otherwise input is literal)"}}},
	"exec": {"run a command in your persistent SSH session", []option{{"--command", "text", true, "", "", "quote for the LOCAL shell"},
		{"--timeout", "positive_timeout", false, "60", "", "SSH login + command timeout, after session creation"}}},
	"identify":  {"actively identify board; may log in on the serial console", []option{loginOS, {"--init-boot-marker", "flag", false, "", "", "explicitly create /boot/decklab-id once as a software identity fallback"}}},
	"sessions":  {"list serial, USB ADB and SSH sessions", []option{}},
	"adb-open":  {"open an interactive USB ADB shell", []option{}},
	"adb-close": {"close an interactive USB ADB shell", []option{{"--sid", "text", true, "", "", ""}}},
	"ssh-open":  {"open or reuse your persistent interactive SSH session", []option{}},
	"ssh-close": {"close only your own SSH session", []option{{"--sid", "text", true, "", "", ""}}},
	"logs":      {"list stored log files and boot IDs", []option{}},
	"boot-log": {"read one complete archived boot, including across days", []option{{"--latest", "flag", false, "", "", "read the newest detected boot"},
		{"--id", "text", false, "", "", "stable boot ID from logs"}}},
	"boot-search": {"search all archived boots on this device", []option{{"--query", "text", true, "", "", ""},
		{"--offset", "nonnegative", false, "0", "", ""}}},
	"boot-compare": {"compare two archived boots, possibly across boards", []option{{"--baseline-id", "text", true, "", "", "boot ID from logs on baseline device"},
		{"--target-id", "text", true, "", "", "boot ID from logs on --device"},
		{"--baseline-device", "text", false, "", "", "different baseline board; defaults to --device"}}},
	"activity": {"show USB ADB and SSH session history and agent activity", []option{}},
	"log": {"read a stored log online", []option{{"--file", "text", true, "", "", ""},
		{"--off", "nonnegative", false, "", "", ""}}},
	"rename": {"change a known board label without moving its logs", []option{{"--label", "text", true, "", "", ""}}},
	"file-put": {"upload a local file to the board", []option{{"--local", "text", true, "", "", ""},
		{"--remote", "text", true, "", "", "absolute path on the board"},
		{"--channel", "text", false, "", "serial adb ssh", "board transfer channel (default: serial)"},
		{"--overwrite", "flag", false, "", "", ""},
		{"--background", "flag", false, "", "", "stage locally, then return a durable collector task"}}},
	"file-get": {"download a board file", []option{{"--remote", "text", true, "", "", "absolute path on the board"},
		{"--channel", "text", false, "", "serial adb ssh", "board transfer channel (default: serial)"},
		{"--local", "text", false, "", "", "local output path; required unless --background"},
		{"--overwrite", "flag", false, "", "", ""},
		{"--background", "flag", false, "", "", "return a durable task; retrieve it with file-fetch <task-id> --local <path>"}}},
	"file-copy": {"copy a file to another board through this host", []option{{"--remote", "text", true, "", "", "absolute source path"},
		{"--to-device", "text", true, "", "", ""},
		{"--to-path", "text", true, "", "", "absolute destination path"},
		{"--source-channel", "text", false, "", "serial adb ssh", "source board channel (default: serial)"},
		{"--destination-channel", "text", false, "", "serial adb ssh", "destination board channel (default: serial)"},
		{"--overwrite", "flag", false, "", "", ""},
		{"--background", "flag", false, "", "", "return a durable collector task without waiting"}}},
}
