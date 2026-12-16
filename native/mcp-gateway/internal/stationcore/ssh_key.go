//go:build decklab_registry_slice

package stationcore

import (
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"golang.org/x/crypto/ssh"
)

//go:embed ssh_key_edit.sh
var editAuthorizedKeys string

type sshKeySetup struct {
	action, user, expected string
	link                   remoteCommand
}

// Use the existing owner-only ssh-enable admission, including its execution
// lease, cancellation, replay, recovery and per-connection task history.
func (j *job) configureBoardKey() error {
	r := j.r
	if !r.owner || r.actor != "web" || r.member != nil || r.share != "" || r.connection != "" {
		return problem(403, "只有工位主用户可以配置 SSH 免密登录")
	}
	if r.path != "task-start" || !r.only("ssh_key_action", "ssh_user", "ssh_key_fingerprint") ||
		j.target.byPort() || j.target.b == nil || text(r.data, "connection_id") == "" {
		return problem(400, "请在已识别板卡的 SSH 设置中配置免密登录")
	}
	action, user := text(r.data, "ssh_key_action"), text(r.data, "ssh_user")
	expected, ok := r.data["ssh_key_fingerprint"].(string)
	if !ok || expected != "" && !stationtask.SSHKeyFingerprint(expected) || !stationtask.SSHKeyUser(user) ||
		(action != "install" && action != "remove") || action == "remove" && expected == "" {
		return problem(400, "请核对 SSH 用户名和密钥状态")
	}
	setup := &sshKeySetup{action: action, user: user, expected: expected}
	j.prepare, j.run = setup.prepare, setup.run
	return nil
}

func (op *sshKeySetup) prepare(j *job) error {
	if err := j.requireExecution(); err != nil {
		return err
	}
	if op.action == "install" && sshAddress(j.target.b.info) == "" {
		return problem(409, "本板暂无可用的 SSH 地址")
	}
	// Discovery is read-only. Once the job is admitted the selected
	// transport may not change, even if the command response is lost.
	link := &op.link
	link.registered = j.s.adbPort(j.target.serial())
	device, err := j.s.findADB(j.r.ctx, j.target, false, nil)
	if errors.Is(err, stationadb.ErrOffline) || errors.Is(err, stationadb.ErrListing) {
		link.uart = true
	} else if err != nil {
		return problem(409, err.Error())
	} else {
		link.device = device
		j.admission.USBPort = device.Port
	}
	return link.current(j)
}

// This command has no password or private key. The board re-checks its
// identity and boot in the same shell that selects the account. Drop to
// that account before following any paths in its home directory.
func (op *sshKeySetup) script(key *boardKey, marker string) string {
	d := op.link.device
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.signer().PublicKey())))
	edit := stationshell.Quote(editAuthorizedKeys)
	if op.link.uart {
		// A staged UART probe escapes spaces, newlines and quotes as five
		// bytes each. Keep the fixed program short enough for slow consoles.
		edit = "$(printf '%s' " + stationshell.Quote(base64.StdEncoding.EncodeToString([]byte(editAuthorizedKeys))) + " | base64 -d) || exit 13"
	}
	return "(\n" + d.IdentityScript() + `
[ "$serial" = ` + stationshell.Quote(d.Serial) + ` ] &&
[ "$(cat /proc/sys/kernel/random/boot_id)" = ` + stationshell.Quote(d.BootID) + ` ] || exit 10
user=` + stationshell.Quote(key.User) + `
id -u "$user" >/dev/null || exit 11
edit=` + edit + `
set -- /bin/sh -c "$edit" decklab-key "$user" ` + stationshell.Quote(op.action) + " " + stationshell.Quote(pub) + `
if [ "$(id -un)" = "$user" ]; then
    "$@"
elif [ "$(id -u)" = 0 ] && command -v runuser >/dev/null; then
    runuser -u "$user" -- "$@"
elif command -v sudo >/dev/null && sudo -n -u "$user" -- /usr/bin/true; then
    sudo -n -H -u "$user" -- "$@"
else
    exit 12
fi
) </dev/null >/dev/null 2>&1
printf '\n%s:%s\n' ` + stationshell.Quote(marker) + ` "$?"
`
}

func (op *sshKeySetup) verify(j *job, key *boardKey, pins string) bool {
	if j.terminalCheck() != nil || op.link.current(j) != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(j.ctx, 15*time.Second)
	defer cancel()
	login := key.login(sshAddress(j.target.b.info))
	login.HostKeys = pins
	ch, err := j.s.config.OpenSSH(ctx, login, pins)
	if err != nil {
		return false
	}
	defer ch.Close()
	// An unprivileged account need not have access to the board EEPROM.
	// Use the pinned server and compare the boot ID and actual Unix user.
	var out commandOutput
	code, err := ch.Run(ctx, "cat /proc/sys/kernel/random/boot_id && id -un", nil, &out, io.Discard)
	return err == nil && code == 0 && out.size == int64(len(out.head)) &&
		strings.TrimSpace(string(out.head)) == op.link.device.BootID+"\n"+key.User &&
		op.link.current(j) == nil && j.terminalCheck() == nil
}

func (op *sshKeySetup) run(j *job) error {
	key, err := j.s.readBoardKey(j.target.serial())
	if err != nil {
		return err
	}
	if key.fingerprint() != op.expected || key != nil && key.User != op.user {
		return problem(409, stationtask.SSHKeyChanged)
	}
	if key == nil {
		key = newBoardKey(j.target.serial(), op.user)
	}
	link := &op.link
	var ch stationadb.Channel
	if !link.uart {
		// Re-find the original port and boot after taking the USB hold.
		ch, err = link.open(j)
		if err != nil {
			return err
		}
		defer ch.Close()
	}
	var pins string
	if link.uart || op.action == "install" {
		host, err := link.hostKeys(j)
		if err != nil {
			if link.uart {
				return problem(409, stationtask.SSHKeyNoConsole)
			}
			return err
		}
		pins = stationadb.HostKeyPins(host)
		if op.action == "install" && pins == "" {
			return problem(409, "未读到与本板身份匹配的 SSH 主机公钥")
		}
	}
	a := j.target.a
	var term console
	channel := "adb"
	if link.uart {
		channel = "uart"
		if !a.write.TryLock() {
			return problem(423, stationtask.SSHKeyNoConsole)
		}
		defer a.write.Unlock()
		defer a.begin(j.ctx, j.stop, j.kind, j.r.actor, 100*time.Second)()
		term, err = j.console()
		if err != nil || term.ensure() != nil {
			return problem(409, stationtask.SSHKeyNoConsole)
		}
		term.verifyProbe = true
	}
	if err = link.current(j); err != nil {
		return err
	}
	if err = j.terminalCheck(); err != nil {
		return err
	}
	// Save a new key before the first write. On retry the original record
	// is already durable. Do not disable a working login on a preflight error.
	if op.expected == "" {
		if err = j.writeBoardKey(key); err != nil {
			return err
		}
	}
	marker := "DECKLAB-KEY-" + randomID()
	script := op.script(key, marker)
	start := epoch()
	receipt := object{"state": "running", "started_at": start,
		"serial_window": object{"connection_id": a.id, "start_off": a.stream.cursor()},
		"channel":       channel, "usb_port": link.device.Port, "key_action": op.action, "key_user": key.User, "key_fingerprint": key.fingerprint()}
	result := object{"ssh_enable_receipt": receipt, "cleanup_confirmed": false}
	if err = j.change("issue", result, ""); err != nil {
		if op.expected == "" {
			// The board command has not been sent. If ownership was lost
			// the pending record is safer to keep than to delete blindly.
			_ = j.deleteBoardKey(key)
		}
		return err
	}
	var raw string
	if link.uart {
		raw, err = term.run(script, 20*time.Second, false, nil, nil)
	} else {
		ctx, cancel := context.WithTimeout(j.ctx, 20*time.Second)
		defer cancel()
		var out commandOutput
		_, err = ch.Run(ctx, script, nil, &out, io.Discard)
		if out.size == int64(len(out.head)) {
			raw = string(out.head)
		}
	}
	receipt["end_off"] = a.stream.cursor()
	response, found := strings.CutPrefix(strings.TrimSpace(raw), marker+":")
	code, parseErr := strconv.ParseUint(response, 10, 8)
	if err != nil || !found || parseErr != nil {
		receipt["state"], receipt["finished_at"] = "unconfirmed", max(start, epoch())
		if e := j.change("retain", result, ""); e != nil {
			return e
		}
		return problem(502, stationtask.SSHKeyUnconfirmed)
	}
	status, message := op.finish(j, key, pins, code)
	receipt["state"], receipt["key_status"], receipt["finished_at"] = "exited", status, max(start, epoch())
	result["cleanup_confirmed"] = true
	if err = j.change("update", result, "observed"); err != nil {
		return err
	}
	if message != "" {
		return problem(502, message)
	}
	return j.change("complete", result, "")
}

func (op *sshKeySetup) finish(j *job, key *boardKey, pins string, code uint64) (string, string) {
	if code != 0 {
		// A definite refusal before any write must not lock a first-time
		// user into a typo. If the outcome is uncertain, keep the same key.
		if op.expected == "" && (code == 10 || code == 11 || code == 12 || code == 13 || code == 15 || code == 125) {
			if err := j.deleteBoardKey(key); err != nil {
				return "storage-error", stationtask.SSHKeyStorageError
			}
		}
		switch code {
		case 10, 125:
			return "identity-changed", "板端身份或启动编号已变化，命令未执行"
		case 11:
			return "unknown-user", stationtask.SSHKeyNoUser
		case 12:
			return "permission-denied", stationtask.SSHKeyPermissions
		case 13:
			return "unsupported", stationtask.SSHKeyUnsupported
		case 14:
			return "modified", stationtask.SSHKeyChanged
		default:
			return "write-failed", stationtask.SSHKeyWriteFailed
		}
	}
	if op.action == "remove" {
		if err := j.deleteBoardKey(key); err != nil {
			return "storage-error", stationtask.SSHKeyStorageError
		}
		return "removed", ""
	}
	if !op.verify(j, key, pins) {
		if key.Pins != "" {
			key.Pins = ""
			if err := j.writeBoardKey(key); err != nil {
				return "storage-error", stationtask.SSHKeyStorageError
			}
		}
		return "verification-failed", stationtask.SSHKeyVerifyFailed
	}
	key.Pins = pins
	if err := j.writeBoardKey(key); err != nil {
		return "storage-error", stationtask.SSHKeyStorageError
	}
	return "verified", ""
}
