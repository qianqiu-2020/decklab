//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

// A restoration receipt belongs to its flash attempt. It deliberately does
// not contain board output, login data, private keys or server host keys.
type keyRestoreResult struct {
	TaskID     string  `json:"task_id"`
	Status     string  `json:"status"`
	Channel    string  `json:"channel,omitempty"`
	Message    string  `json:"message"`
	StartedAt  float64 `json:"started_at"`
	FinishedAt float64 `json:"finished_at,omitempty"`
}

// The flash owns the board through this phase. No owner credential, SSH
// grant or new task is issued on behalf of the flash caller.
func (j *job) checkRestore(ctx context.Context, port string) error {
	return j.checkRestoreBinding(ctx, port, true)
}

// A system write without a reset must retire the previous host pins, but
// only a reset-enabled task may go on to probe or update the board.
func (j *job) checkRestoreBinding(ctx context.Context, port string, reset bool) error {
	v := j.target
	if err := j.terminalCheck(); err != nil {
		return err
	}
	if j.afterFlash == nil || v.byPort() || v.serial() == "" || v.serial() != j.afterFlash.q.Serial ||
		!stationuart.Attached(j.s.config.Directory, v.a.port) || v.a.transfer.Load() != nil {
		return problem(409, "刷机任务的原板卡连接已变化")
	}
	if owner := v.a.input.owner(); owner != nil && !j.r.owns(owner) {
		return problem(423, "其他用户正在操作串口")
	}
	q := j.afterFlash.record("restore")
	q.Serial = v.serial()
	return j.s.registry.CheckFlashRestore(ctx, q, v.connection(), v.a.port.Key, port, reset)
}

func (a *diskAttempt) restoreProgress(j *job, phase string, status *keyRestoreResult) error {
	if err := a.events(j)(object{"event": "phase", "phase": phase, "ssh_key_restore": status}); err != nil {
		return err
	}
	q := a.record("progress")
	q.Progress, _ = flashDocument(object{"phase": phase, "done": 0, "total": 0}, 4096)
	return a.persist(j, q)
}

// Only the host decides whether to restore. Neither a package nor the
// executor can supply an account, a new key or an authorization override.
func (a *diskAttempt) restoreSSH(parent *job, result object, reset bool) *keyRestoreResult {
	if result["write_result"] != "completed" || result["ok"] != true {
		return nil
	}
	key, err := parent.s.readBoardKey(a.q.Serial)
	if err == nil && (key == nil || key.Pins == "" && !key.VerifiedBefore) {
		return nil
	}
	r := &keyRestoreResult{TaskID: parent.id, StartedAt: epoch(), Status: "failed"}
	defer func() {
		if r.FinishedAt == 0 {
			r.FinishedAt = max(epoch(), r.StartedAt)
		}
		_ = a.events(parent)(object{"event": "ssh-key-restore", "ssh_key_restore": r})
	}()
	if err != nil {
		r.Message = stationtask.SSHKeyStorageError
		return r
	}
	v := a.restoreTarget
	if !v.live() || v.byPort() || v.serial() != a.q.Serial || !parent.s.current(v) {
		r.Message = "刷机时的板卡连接已变化，请核对板号后重新配置免密登录"
		return r
	}
	// A collector job, not the HTTP request, controls the lifetime. Closing
	// a browser does not cancel verification. No command survives shutdown.
	j := &job{s: parent.s, r: parent.r, id: parent.id, kind: parent.kind, target: v, afterFlash: a, ctx: parent.ctx}
	j.r.ctx = parent.ctx
	if j.checkRestoreBinding(j.ctx, "", reset) != nil {
		r.Message = "原刷机预约或板卡连接失效，未恢复免密登录"
		return r
	}
	v.a.restoredSSH.Store(nil)
	// Never display the old system as verified after the disk was replaced.
	// An interrupted write may be inspected, but is not retried on reconnect.
	key.Pins, key.VerifiedBefore = "", true
	switch {
	case key.DisableRestore:
		r.Status, r.Message = "skipped", "已关闭刷机后自动恢复免密登录"
	case !reset || result["boot_result"] != "observed" && result["boot_result"] != "reset-command-acknowledged":
		r.Status, r.Message = "skipped", "未确认刷机后重启，请在新系统启动后重新配置免密登录"
	default:
		r.Status, r.Message = "waiting", "等待新系统启动和 SSH 服务就绪"
	}
	key.Restore = r
	if r.Status == "skipped" {
		r.FinishedAt = max(epoch(), r.StartedAt)
	}
	if j.writeBoardKey(key) != nil {
		r.Status, r.Message = "failed", stationtask.SSHKeyStorageError
		return r
	}
	if r.Status != "waiting" {
		return r
	}
	var verified *restoredSSHLink
	if a.restoreProgress(j, "waiting-ssh-restore", r) != nil {
		r.Status, r.Message = "failed", "无法记录恢复进度，未发送公钥"
	} else {
		probe := *j
		probe.ctx, probe.stop = context.WithTimeout(j.ctx, 4*time.Minute)
		defer probe.stop()
		probe.r.ctx = probe.ctx
		verified = probe.waitForRestoration(key, r)
	}
	r.FinishedAt = max(epoch(), r.StartedAt)
	// A timeout of the readiness check does not cancel the parent flash
	// operation or erase its write/readback evidence.
	if j.checkRestore(j.ctx, "") != nil {
		r.Status, r.Message = "unconfirmed", "板卡连接或预约已变化，请核对原任务的免密登录结果"
		return r
	}
	if j.writeBoardKey(key) != nil {
		r.Status, r.Message = "failed", stationtask.SSHKeyStorageError
	} else if verified != nil {
		v.a.restoredSSH.Store(verified)
	}
	return r
}

// The previous IP address may already belong to somebody else. Capture
// identity, Linux boot, host keys and addresses over the same local link.
const restoreProbe = stationadb.HostKeyProbe + `ip -4 -o addr show scope global 2>/dev/null | awk '{print "IP="$2" "$4}'
` + stationshell.SSHState + `
if command -v systemctl >/dev/null && systemctl is-active --quiet ssh.socket sshd.socket; then echo SSHD=active; fi
`

type restoreReadiness struct {
	reason       string
	serialFailed bool
}

func (j *job) waitForRestoration(key *boardKey, r *keyRestoreResult) *restoredSSHLink {
	v := j.target
	registered := j.s.adbPort(v.serial())
	until := time.Now().Add(3 * time.Minute)
	// On a board with a known USB link, allow the gadget time to appear
	// before interacting with a console. Never retry a failed serial login.
	port := registered
	if prev := v.a.verifiedADB.Load(); prev != nil && prev.Serial == v.serial() && prev.Port != "" {
		port = prev.Port
	}
	if port == "" {
		port = v.b.rememberedADB()
	}
	ready := restoreReadiness{reason: "新系统未就绪，请检查 USB ADB 或串口登录状态"}
	for {
		if j.checkRestore(j.ctx, port) != nil || registered != j.s.adbPort(v.serial()) {
			r.Status, r.Message = "failed", "原板卡连接、接线或预约已变化，未恢复公钥"
			return nil
		}
		// Avoid repeatedly interrogating unrelated devices as Linux boots.
		// A station without a known USB path uses normal serial matching.
		d, err := j.s.config.ADB.Find(j.ctx, stationadb.Search{Serial: v.serial(), Registered: port, Fixed: port != ""})
		op := &sshKeySetup{action: "install", user: key.User, expected: key.fingerprint(), link: remoteCommand{registered: registered, device: d}}
		switch {
		case err == nil:
			if link, done := j.tryRestore(op, key, r, &ready); done {
				return link
			}
		case errors.Is(err, stationadb.ErrOffline), errors.Is(err, stationadb.ErrListing):
			// Do not type into a loader, password prompt or a previous boot.
			// Only use a newly observed Linux console with a login/shell prompt.
			b := v.a.banners.last.Load()
			if !ready.serialFailed && b != nil && b.Observed >= j.afterFlash.issuedAt && (port == "" || epoch()-b.Observed >= 15) {
				tail := stationshell.Clean(v.a.stream.read(j.ctx, 0, "tail", 2048, 0).Data)
				if !secretPrompt.MatchString(tail) && (loginPrompt.MatchString(tail) || shellPrompt.MatchString(tail)) {
					op.link.uart = true
					if link, done := j.tryRestore(op, key, r, &ready); done {
						return link
					}
				}
			}
		case errors.Is(err, stationadb.ErrDuplicate), errors.Is(err, stationadb.ErrMany):
			r.Status, r.Message = "failed", "发现重复的 USB 调试连接，请核对接线和板号"
			return nil
		default:
			ready.reason = "未核实新系统的 USB 调试连接，请检查板号和 ADB 授权"
		}
		if time.Now().After(until) {
			r.Status, r.Message = "failed", ready.reason
			return nil
		}
		select {
		case <-j.ctx.Done():
			r.Status, r.Message = "failed", ready.reason
			return nil
		case <-time.After(3 * time.Second):
		}
	}
}

// false means that only a readiness probe ran. After the public key edit
// is issued, return a final result even when its response is lost.
func (j *job) tryRestore(op *sshKeySetup, key *boardKey, r *keyRestoreResult, ready *restoreReadiness) (*restoredSSHLink, bool) {
	a, link := j.target.a, &op.link
	var term console
	var raw string
	var err error
	if j.checkRestore(j.ctx, link.device.Port) != nil || link.current(j) != nil {
		r.Status, r.Message = "failed", "板卡连接或占用已变化，未发送公钥"
		return nil, true
	}
	channel := "adb"
	if link.uart {
		channel = "uart"
		if !a.write.TryLock() {
			return nil, false
		}
		defer a.write.Unlock()
		defer a.begin(j.ctx, j.stop, j.kind, j.r.actor, 100*time.Second)()
		term, err = j.console()
		if err != nil || term.ensure() != nil {
			ready.serialFailed, ready.reason = true, stationtask.SSHKeyNoConsole
			return nil, false
		}
		term.verifyProbe = true
		raw, err = term.run(restoreProbe, 15*time.Second, false, nil, nil)
	} else {
		probe, openErr := link.open(j)
		if openErr != nil {
			ready.reason = "无法通过原 USB 连接核实新系统"
			return nil, false
		}
		ctx, cancel := context.WithTimeout(j.ctx, 10*time.Second)
		var out commandOutput
		var code int
		code, err = probe.Run(ctx, restoreProbe, nil, &out, io.Discard)
		cancel()
		probe.Close()
		if code == 0 && out.size == int64(len(out.head)) {
			raw = string(out.head)
		}
	}
	if err != nil || raw == "" {
		ready.reason = "无法读取新系统的 SSH 服务状态"
		ready.serialFailed = ready.serialFailed || link.uart
		return nil, false
	}
	device, err := stationadb.ParseIdentity(raw)
	if err != nil || device.Serial != key.Serial || device.BootID == key.BootID || device.BootID == j.afterFlash.previousBoot ||
		!link.uart && device.BootID != link.device.BootID {
		r.Status, r.Message = "failed", "无法核实原板卡的新启动编号，未发送公钥"
		return nil, true
	}
	if link.uart {
		link.device = device
	}
	var ips []string
	active := false
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if address, ok := strings.CutPrefix(line, "IP="); ok {
			ips = append(ips, address)
		}
		active = active || line == "SSHD=active"
	}
	op.address = sshAddress(object{"ips": ips})
	pins := stationadb.HostKeyPins(raw)
	if !active || pins == "" {
		ready.reason = "SSH 服务未启动或未生成主机公钥，请检查新系统的 SSH 服务"
		return nil, false
	}
	if op.address == "" {
		ready.reason = "新系统未取得可用的 SSH 地址，请检查网络"
		return nil, false
	}
	// ADB channels are single-use. Opening a separate edit channel also
	// rechecks the USB path, board and boot against the readiness probe.
	var edit stationadb.Channel
	if !link.uart {
		edit, err = link.open(j)
		if err != nil {
			r.Status, r.Channel, r.Message = "failed", channel, "无法重新确认原 USB 调试连接和本次启动，未发送公钥"
			return nil, true
		}
		defer edit.Close()
	}
	r.Status, r.Channel, r.Message = "restoring", channel, "恢复原公钥并验证 SSH 登录"
	if j.afterFlash.restoreProgress(j, "restoring-ssh-key", r) != nil || j.checkRestore(j.ctx, link.device.Port) != nil || link.current(j) != nil {
		r.Status, r.Message = "failed", "无法确认原刷机任务和板卡连接，未发送公钥"
		return nil, true
	}
	marker := "DECKLAB-KEY-" + randomID()
	code, confirmed := sendBoardKey(j, term, edit, op.script(key, marker), marker)
	if !confirmed {
		r.Status, r.Message = "unconfirmed", stationtask.SSHKeyUnconfirmed
		return nil, true
	}
	if code != 0 {
		_, r.Message = op.finish(j, key, pins, code)
		r.Status = "failed"
		return nil, true
	}
	if j.checkRestore(j.ctx, link.device.Port) != nil || !op.verify(j, key, pins) {
		r.Status, r.Message = "failed", stationtask.SSHKeyVerifyFailed
		return nil, true
	}
	r.Status, r.Message = "verified", "已恢复免密登录并通过 SSH 验证"
	key.Pins, key.BootID = pins, device.BootID
	return &restoredSSHLink{board: j.target.b, ips: ips}, true
}
