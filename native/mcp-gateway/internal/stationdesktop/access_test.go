package stationdesktop

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
)

const (
	gnomeLimited = `{"desktop_access_limited":"gnome-grdctl","system":"debian","uid":"2000"}`
	lxqtLimited  = `{"desktop_access_limited":"lxqt-seat","system":"bianbu","uid":"2000","seat_uid":"1000"}`
)

type accessChannel struct {
	desktopChannel
	engine, diagnostic string
	status, calls      int
	err                error
	cancel             context.CancelFunc
}

func (c *accessChannel) Engine() string { return c.engine }
func (c *accessChannel) Run(ctx context.Context, command string, input io.Reader, out, stderr io.Writer) (int, error) {
	c.calls++
	if _, err := c.desktopChannel.Run(ctx, command, input, out, stderr); err != nil {
		return -1, err
	}
	if c.cancel != nil {
		c.cancel()
	}
	io.WriteString(stderr, c.diagnostic)
	return c.status, c.err
}

func automaticDevice() stationadb.Device {
	return stationadb.Device{Transport: "12", Serial: "DEMO", BootID: "12345678-0000-0000-0000-000000000001", UID: "2000"}
}

func TestAutomaticAccessLimited(t *testing.T) {
	d := automaticDevice()
	for _, engine := range []string{"adb-shell-cli", "native-adb-shell-v2"} {
		for _, reply := range []string{gnomeLimited, lxqtLimited} {
			channel := &accessChannel{engine: engine, desktopChannel: desktopChannel{reply: reply}}
			cfg, stage, err := LoginAutomatic(t.Context(), channel, d, "adb")
			if !errors.Is(err, ErrDesktopAccessLimited) || cfg != nil || stage != "" || channel.calls != 1 {
				t.Fatalf("%s did not report the read-only permission limit", engine)
			}
			for _, want := range []string{guard(d), "\nreport_lxqt(transport='adb')\n", "exec python3 -I - --usb-rdp --check-access <<"} {
				if !strings.Contains(channel.script, want) {
					t.Fatal("missing automatic probe guard")
				}
			}
		}
	}
	channel := &accessChannel{engine: "adb-shell-cli", desktopChannel: desktopChannel{reply: `{"stage":"lxqt-desktop"}`}}
	cfg, stage, err := LoginAutomatic(t.Context(), channel, d, "adb")
	if err != nil || stage != "lxqt-desktop" || cfg["provider"] != "vnc" || cfg["transport"] != "usb" {
		t.Fatal("available USB seat lost its binding")
	}
}

func TestAutomaticAccessRequiresCompleteReply(t *testing.T) {
	for name, reply := range map[string]string{
		"missing":        "",
		"generic":        `{"error":"Permission denied"}`,
		"unknown":        `{"stage":"unknown"}`,
		"unavailable":    `{"stage":"lxqt-unavailable"}`,
		"no-credentials": `{"stage":"login"}`,
		"stale":          strings.Replace(gnomeLimited, "2000", "2001", 1),
		"wrong-system":   strings.Replace(gnomeLimited, "debian", "bianbu", 1),
		"wrong-kind":     strings.Replace(lxqtLimited, "lxqt-seat", "gnome-grdctl", 1),
		"non-string":     strings.Replace(gnomeLimited, `"2000"`, "2000", 1),
		"same-user":      strings.Replace(lxqtLimited, "1000", "2000", 1),
		"bogus-seat":     strings.Replace(lxqtLimited, "1000", "-1", 1),
		"missing-seat":   strings.Replace(lxqtLimited, `,"seat_uid":"1000"`, "", 1),
		"stage":          strings.Replace(gnomeLimited, "}", `,"stage":"lxqt-desktop"}`, 1),
		"sensitive":      strings.Replace(gnomeLimited, "}", `,"password":"private-example"}`, 1),
		"duplicate":      strings.Replace(gnomeLimited, "}", `,"uid":"2000"}`, 1),
		"trailing":       gnomeLimited + " {}",
		"oversize":       lxqtLimited + strings.Repeat(" ", 65536),
	} {
		t.Run(name, func(t *testing.T) {
			channel := &accessChannel{engine: "adb-shell-cli", desktopChannel: desktopChannel{reply: reply}}
			cfg, _, err := LoginAutomatic(t.Context(), channel, automaticDevice(), "adb")
			if cfg != nil || errors.Is(err, ErrDesktopAccessLimited) || err != nil && strings.Contains(err.Error(), "private-example") || channel.calls != 1 {
				t.Fatal("unconfirmed reply was treated as a permission limit, replayed or exposed")
			}
		})
	}
}

func TestAutomaticAccessRequiresVerifiedTransport(t *testing.T) {
	for _, name := range []string{"unknown-engine", "ssh", "exit", "timeout", "cancel", "diagnostic", "transport", "boot", "serial", "root", "unknown-uid", "noncanonical-uid", "reserved-uid"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			channel := &accessChannel{engine: "native-adb-shell-v2"}
			d := automaticDevice()
			switch name {
			case "unknown-engine":
				channel.engine = ""
			case "ssh":
				channel.engine = "native-ssh-exec"
			case "exit":
				channel.status = 1
			case "timeout":
				channel.err = context.DeadlineExceeded
			case "cancel":
				channel.cancel = cancel
			case "diagnostic":
				channel.diagnostic = "private-example"
			case "transport":
				d.Transport = "0"
			case "boot":
				d.BootID = ""
			case "serial":
				d.Serial = ""
			case "root":
				d.UID = "0"
			case "unknown-uid":
				d.UID = ""
			case "noncanonical-uid":
				d.UID = "02000"
			case "reserved-uid":
				d.UID = "4294967295"
			}
			channel.reply = strings.Replace(gnomeLimited, "2000", d.UID, 1)
			cfg, stage, err := LoginAutomatic(ctx, channel, d, "adb")
			if err == nil || errors.Is(err, ErrDesktopAccessLimited) || strings.Contains(err.Error(), "private-example") || cfg != nil || stage != "" || channel.calls > 1 {
				t.Fatal("unverified transport gave a usable outcome")
			}
		})
	}
}

func TestAccessLimitRestrictedToAutomaticConnections(t *testing.T) {
	for _, name := range []string{"stage-only", "required-stage", "manual", "usb", "ssh"} {
		t.Run(name, func(t *testing.T) {
			channel := &accessChannel{engine: "adb-shell-cli", desktopChannel: desktopChannel{reply: gnomeLimited}}
			d := automaticDevice()
			var err error
			if name == "ssh" {
				d.Transport = ""
				_, _, err = LoginOverSSH(t.Context(), channel, d, "192.0.2.1", false)
			} else {
				var saved Object
				var required string
				if name == "usb" {
					saved = Object{"provider": "rdp", "transport": "usb"}
				}
				if name == "required-stage" {
					required = "login"
				}
				_, _, err = Login(t.Context(), channel, d, "adb", nil, saved, name == "stage-only", required)
			}
			if !errors.Is(err, ErrWorker) || strings.Contains(channel.script, "\nreport_lxqt(transport='adb')\n") || strings.Contains(channel.script, "python3 -I - --usb-rdp --check-access <<") {
				t.Fatal("another path opted in to limited-access handling")
			}
		})
	}
}

func TestSSHAccessLimitedIsTerminal(t *testing.T) {
	d := automaticDevice()
	d.Transport, d.UID = "", "0" // UART user is independent of the SSH login.
	for _, original := range []string{gnomeLimited, lxqtLimited} {
		reply := strings.Replace(original, "}", `,"transport":"ssh"}`, 1)
		for _, tc := range []struct {
			engine, data string
			stageOnly    bool
			want         error
		}{
			{"native-ssh-exec", reply, false, ErrDesktopSSHAccessLimited},
			{"native-ssh-exec", reply, true, ErrWorker},
			{"native-ssh-exec", original, false, ErrWorker},
			{"native-ssh-exec", strings.Replace(reply, "2000", "0", 1), false, ErrWorker},
			{"native-adb-shell-v2", reply, false, ErrWorker},
		} {
			ch := &accessChannel{engine: tc.engine, desktopChannel: desktopChannel{reply: tc.data}}
			cfg, stage, err := LoginOverSSH(t.Context(), ch, d, "192.0.2.1", tc.stageOnly)
			if !errors.Is(err, tc.want) || errors.Is(err, ErrDesktopAccessLimited) || cfg != nil || stage != "" || ch.calls != 1 {
				t.Fatal("SSH access limit confused with an ADB result or another probe")
			}
			if strings.Contains(ch.script, "python3 -I - --ssh-inspect <<") == tc.stageOnly ||
				strings.Contains(ch.script, "\nreport_lxqt(transport='ssh')\n") == tc.stageOnly {
				t.Fatal("wrong SSH inspection mode")
			}
		}
		ch := &accessChannel{engine: "adb-shell-cli", desktopChannel: desktopChannel{reply: reply}}
		if _, _, err := LoginAutomatic(t.Context(), ch, automaticDevice(), "adb"); !errors.Is(err, ErrWorker) {
			t.Fatal("SSH receipt accepted as ADB")
		}
	}
}

func TestAutomaticAccessBoardScripts(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("target simulation needs Python 3 and POSIX")
	}
	cmd := exec.CommandContext(t.Context(), python, "-I", "-B", "testdata/access_probe.py")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("target simulation: %v\n%s", err, output)
	}
}
