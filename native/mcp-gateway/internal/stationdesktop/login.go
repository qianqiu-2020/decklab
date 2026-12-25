package stationdesktop

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/strictjson"
)

// These scripts run only on the selected target board, through the verified
// ADB or SSH channel. The workstation neither launches nor installs Python.
//
//go:embed desktop_gnome_setup.py
var setupFacts string

//go:embed desktop_gnome_target.py
var gnomeTarget string

var gnome = setupFacts + "\n" + gnomeTarget

//go:embed desktop_lxqt_target.py
var lxqt string

func Eligible(saved Object, hosts []string) bool {
	f := Fields(saved)
	return saved == nil || Automatic(f) || f["provider"] == "rdp" && f["username"] == "rdp" && slices.Contains(hosts, str(f, "host")) && (f["port"] == 3389 || f["port"] == 3390)
}

func guard(d stationadb.Device) string {
	return d.IdentityScript() + "[ \"$serial\" = " + stationshell.Quote(d.Serial) + " ] && [ \"$(cat /proc/sys/kernel/random/boot_id)\" = " + stationshell.Quote(d.BootID) + " ] || exit 1\n"
}

func loginScript(d stationadb.Device, usb, stageOnly, checkAccess bool) string {
	prefix := guard(d)
	// report_lxqt only inspects the active seat. Starting a display or
	// WayVNC is reserved for serve_lxqt, after the user opens a session.
	seatArgs := ""
	if checkAccess {
		seatArgs = "transport='adb'"
		if d.Transport == "" {
			seatArgs = "transport='ssh'"
		}
	}
	prefix += "if grep -qx 'ID=bianbu' /etc/os-release; then\nexec python3 -I - <<'LXQT_SETUP_PY'\n" + lxqt + "\nreport_lxqt(" + seatArgs + ")\nLXQT_SETUP_PY\nfi\n"
	args := ""
	if stageOnly {
		args = " --stage-only"
	} else if usb {
		args = " --usb-rdp"
		if checkAccess {
			args += " --check-access"
		}
	} else if checkAccess {
		args = " --ssh-inspect"
	}
	return prefix + "exec python3 -I -" + args + " <<'GNOME_SETUP_PY'\n" + gnome + "\nGNOME_SETUP_PY\n"
}

type loginOutput struct {
	b        strings.Builder
	overflow bool
}

func (o *loginOutput) Write(p []byte) (int, error) {
	if len(p)+o.b.Len() > 65536 {
		o.overflow = true
		return 0, ErrWorker
	}
	return o.b.Write(p)
}

// A noisy diagnostic channel makes a limited-access reply ambiguous. Keep
// only the presence of output, never a target diagnostic or its contents.
type loginDiagnostics bool

func (d *loginDiagnostics) Write(p []byte) (int, error) {
	if len(p) != 0 {
		*d = true
	}
	return len(p), nil
}

// Login never returns a raw target response or includes its values in errors.
func Login(ctx context.Context, channel stationadb.Channel, d stationadb.Device, adb string, hosts []string, saved Object, stageOnly bool, requiredStage string) (Object, string, error) {
	if d.Transport == "" {
		return nil, "", stationadb.ErrChanged
	}
	return login(ctx, channel, d, adb, hosts, saved, stageOnly, requiredStage, false)
}

// ErrDesktopAccessLimited is only returned by LoginAutomatic after a
// read-only inspection. No desktop connection has been attempted.
var ErrDesktopAccessLimited = errors.New("当前板端 ADB 用户无权读取桌面状态")

// ErrDesktopSSHAccessLimited is terminal. The verified SSH account was
// accepted, but cannot inspect the desktop. Do not try other accounts.
var ErrDesktopSSHAccessLimited = errors.New("当前板端 SSH 用户无权读取桌面状态")

// LoginAutomatic is the initial ADB inspection for an explicit automatic
// connection. Never opt in for fixed USB bindings or refreshes.
func LoginAutomatic(ctx context.Context, channel stationadb.Channel, d stationadb.Device, adb string) (Object, string, error) {
	id, err := strconv.ParseUint(d.Transport, 10, 64)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != d.Transport || adb == "" {
		return nil, "", stationadb.ErrChanged
	}
	return login(ctx, channel, d, adb, nil, nil, false, "", true)
}

func accessLimitError(data Object, d stationadb.Device, channel stationadb.Channel) error {
	validUID := func(s string) bool {
		n, err := strconv.ParseUint(s, 10, 32)
		return err == nil && n > 0 && n < 0xffffffff && strconv.FormatUint(n, 10) == s
	}
	uid := str(data, "uid")
	if !validUID(uid) {
		return ErrWorker
	}
	limited, fields := ErrDesktopAccessLimited, 3
	if d.Transport == "" {
		// The UID observed over UART does not identify the SSH account.
		if channel.Engine() != "native-ssh-exec" || data["transport"] != "ssh" {
			return ErrWorker
		}
		limited, fields = ErrDesktopSSHAccessLimited, 4
	} else if !one(channel.Engine(), "native-adb-shell-v2", "adb-shell-cli") || uid != d.UID {
		return ErrWorker
	}
	// A limit is a complete, separate reply. Never combine it with a
	// stage, a credential, a partial result or a generic failure.
	switch data["desktop_access_limited"] {
	case "gnome-grdctl":
		if len(data) == fields && data["system"] == "debian" {
			return limited
		}
	case "lxqt-seat":
		seat := str(data, "seat_uid")
		if len(data) == fields+1 && data["system"] == "bianbu" && validUID(seat) && seat != uid {
			return limited
		}
	}
	return ErrWorker
}

// LoginOverSSH runs only on a host-key verified channel. The identity
// guard in the very same command binds it to the boot seen on the UART.
// Never construct an ADB command or import a previous desktop secret here.
func LoginOverSSH(ctx context.Context, channel stationadb.Channel, d stationadb.Device, address string, stageOnly bool) (Object, string, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil || !ip.IsGlobalUnicast() || ip.Zone() != "" || d.Transport != "" {
		return nil, "", stationadb.ErrChanged
	}
	return login(ctx, channel, d, "", []string{ip.String()}, nil, stageOnly, "", !stageOnly)
}

func login(ctx context.Context, channel stationadb.Channel, d stationadb.Device, adb string, hosts []string, saved Object, stageOnly bool, requiredStage string, checkAccess bool) (Object, string, error) {
	if !stationadb.ValidBoot(d.BootID) || d.Serial == "" {
		return nil, "", stationadb.ErrChanged
	}
	// USB bindings follow the board across image changes. The previous
	// provider is a hint for older clients, never evidence of a live service.
	// Even after switching from WayVNC, GNOME must use the verified USB
	// transport and collect its handover baseline, regardless of known IPs.
	usb := Automatic(saved) || saved == nil && len(hosts) == 0
	var out loginOutput
	var diagnostics loginDiagnostics
	code, e := channel.Run(ctx, "sh -s", strings.NewReader(loginScript(d, usb, stageOnly, checkAccess)), &out, &diagnostics)
	if e != nil || code != 0 || out.overflow || ctx.Err() != nil {
		return nil, "", ErrWorker
	}
	parsed, e := strictjson.Decode([]byte(out.b.String()))
	data, ok := parsed.(Object)
	if e != nil || !ok {
		return nil, "", ErrWorker
	}
	if _, limited := data["desktop_access_limited"]; limited {
		if checkAccess && !bool(diagnostics) && ctx.Err() == nil {
			return nil, "", accessLimitError(data, d, channel)
		}
		return nil, "", ErrWorker
	}
	stage := str(data, "stage")
	if !one(stage, "initial", "finishing", "login", "no-user", "lxqt-initial", "lxqt-finishing", "lxqt-greeter", "lxqt-desktop", "lxqt-unavailable", "lxqt-not-installed") {
		return nil, "", nil
	}
	if stageOnly || requiredStage != "" && stage != requiredStage || one(stage, "no-user", "lxqt-unavailable", "lxqt-not-installed") {
		return nil, stage, nil
	}
	argv := func(script string) []string {
		return []string{adb, "-t", d.Transport, "shell", "-T", guard(d) + script}
	}
	c := maps.Clone(saved)
	if c == nil {
		c = Object{}
	}
	c["display"] = "desktop"
	if strings.HasPrefix(stage, "lxqt-") {
		if d.Transport != "" && adb == "" || Fields(saved)["port"] == 3390 {
			return nil, stage, nil
		}
		for _, k := range []string{"engine", "secret_url", "text_input", "certificate_sha256", "certificate_policy"} {
			delete(c, k)
		}
		c["provider"], c["display_kind"] = "vnc", "physical"
		if stage == "lxqt-initial" && data["headless"] == true {
			c["display_kind"] = "virtual"
		}
		if d.Transport != "" {
			c["transport"] = "usb"
			c["usb_vnc_argv"] = argv(wayVNCCommand())
		}
		return c, stage, nil
	}
	pin, port := str(data, "pin"), integer(data["port"])
	user, pw := str(data, "username"), str(data, "password")
	if !fingerprint.MatchString(pin) || port < 1 || port > 65535 {
		return nil, stage, nil
	}
	for _, v := range []string{user, pw} {
		if one(v, "", "(hidden)", "(null)") || utf8.RuneCountInString(v) > 4096 || strings.ContainsRune(v, 0) {
			return nil, stage, nil
		}
	}
	host := ""
	if requiredStage == "" {
		host = str(Fields(saved), "host")
	}
	delete(c, "transport")
	if usb {
		host = "127.0.0.1"
		c["transport"], c["usb_rdp_endpoint"] = "usb", d.Transport
		if baseline, ok := data["usb_handover_baseline"].([]any); ok && len(baseline) <= 64 && adb != "" {
			raw, _ := json.Marshal(baseline)
			if len(raw) <= 8192 {
				c["usb_rdp_handover_argv"] = argv("exec python3 -I -c " + stationshell.Quote(gnome) + " --usb-handover " + stationshell.Quote(string(raw)))
			}
		}
	} else if len(hosts) == 0 {
		return nil, stage, nil
	} else if !slices.Contains(hosts, host) {
		host = hosts[0]
	}
	c["provider"], c["engine"], c["text_input"], c["display_kind"] = "rdp", "freerdp", "clipboard", "unknown"
	c["certificate_sha256"], c["secret_url"] = strings.ToLower(pin), secretURL("rdp", host, port, user, pw)
	delete(c, "certificate_policy")
	return c, stage, nil
}
