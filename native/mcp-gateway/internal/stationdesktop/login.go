package stationdesktop

import (
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/strictjson"
)

// These scripts run only on the selected target board, through the verified
// ADB transport. The workstation neither launches nor installs Python.
//
//go:embed desktop_gnome_target.py
var gnome string

//go:embed desktop_lxqt_target.py
var lxqt string

func Eligible(saved Object, hosts []string) bool {
	f := Fields(saved)
	return saved == nil || f["transport"] == "usb" || f["provider"] == "rdp" && f["username"] == "rdp" && slices.Contains(hosts, str(f, "host")) && (f["port"] == 3389 || f["port"] == 3390)
}

func guard(d stationadb.Device) string {
	return d.IdentityScript() + "[ \"$serial\" = " + stationshell.Quote(d.Serial) + " ] && [ \"$(cat /proc/sys/kernel/random/boot_id)\" = " + stationshell.Quote(d.BootID) + " ] || exit 1\n"
}

func loginScript(d stationadb.Device, usb, stageOnly bool) string {
	prefix := guard(d)
	// report_lxqt only inspects the active seat. Starting a display or
	// WayVNC is reserved for serve_lxqt, after the user opens a session.
	prefix += "if grep -qx 'ID=bianbu' /etc/os-release; then\nexec python3 -I - <<'LXQT_SETUP_PY'\n" + lxqt + "\nreport_lxqt()\nLXQT_SETUP_PY\nfi\n"
	args := ""
	if stageOnly {
		args = " --stage-only"
	} else if usb {
		args = " --usb-rdp"
	}
	return prefix + "exec python3 -I -" + args + " <<'GNOME_SETUP_PY'\n" + gnome + "\nGNOME_SETUP_PY\n"
}

type loginOutput struct{ b strings.Builder }

func (o *loginOutput) Write(p []byte) (int, error) {
	if len(p)+o.b.Len() > 65536 {
		return 0, ErrWorker
	}
	return o.b.Write(p)
}

// Login never returns a raw target response or includes its values in errors.
func Login(ctx context.Context, channel stationadb.Channel, d stationadb.Device, adb string, hosts []string, saved Object, stageOnly bool, requiredStage string) (Object, string, error) {
	if !stationadb.ValidBoot(d.BootID) || d.Serial == "" || d.Transport == "" {
		return nil, "", stationadb.ErrChanged
	}
	// USB bindings follow the board across image changes. The previous
	// provider is a hint for older clients, never evidence of a live service.
	// Even after switching from WayVNC, GNOME must use the verified USB
	// transport and collect its handover baseline, regardless of known IPs.
	usb := saved["transport"] == "usb" || saved == nil && len(hosts) == 0
	var out loginOutput
	code, e := channel.Run(ctx, "sh -s", strings.NewReader(loginScript(d, usb, stageOnly)), &out, io.Discard)
	if e != nil || code != 0 {
		return nil, "", ErrWorker
	}
	parsed, e := strictjson.Decode([]byte(out.b.String()))
	data, ok := parsed.(Object)
	if e != nil || !ok {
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
		if adb == "" || Fields(saved)["port"] == 3390 {
			return nil, stage, nil
		}
		for _, k := range []string{"engine", "secret_url", "text_input", "certificate_sha256", "certificate_policy"} {
			delete(c, k)
		}
		c["provider"], c["transport"], c["display_kind"] = "vnc", "usb", "physical"
		if stage == "lxqt-initial" && data["headless"] == true {
			c["display_kind"] = "virtual"
		}
		c["usb_vnc_argv"] = argv("exec python3 -I -c " + stationshell.Quote(lxqt+"\nserve_lxqt()"))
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
