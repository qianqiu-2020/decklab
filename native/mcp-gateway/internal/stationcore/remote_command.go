//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

type remoteCommand struct {
	input                 *commandInput
	authFailed            bool
	command               string
	timeout               time.Duration
	transport, registered string
	device                stationadb.Device
	login                 *credentials
	loginSource           string
	uart                  bool
	serialPublic          string
}

func (s *Station) adbPort(serial string) string {
	wiring := s.wiring.Load()
	if wiring == nil {
		return ""
	}
	return text(stationconfig.ObjectAt(*wiring, "board_tests", serial), "usb_port")
}

func (s *Station) findADB(ctx context.Context, v view, strict bool, stage func(string, string) error) (stationadb.Device, error) {
	release, err := s.borrowTransport(ctx, v, "adb")
	if err != nil {
		return stationadb.Device{}, err
	}
	defer release()
	return s.searchADB(ctx, v, stationadb.Search{Strict: strict, Stage: stage})
}

// The caller also holds the transport during any follow-up handshake.
func (s *Station) searchADB(ctx context.Context, v view, q stationadb.Search) (stationadb.Device, error) {
	if !v.live() || v.b == nil || !s.current(v) {
		return stationadb.Device{}, problem(409, "板卡串口连接已变化")
	}
	if !s.config.ADB.Ready() {
		return stationadb.Device{}, stationadb.ErrListing
	}
	hint := v.b.rememberedADB()
	previous := v.a.verifiedADB.Load()
	if previous != nil && previous.Serial == v.serial() {
		hint = previous.Port
	}
	q.Serial, q.Registered, q.Remembered, q.Previous = v.serial(), s.adbPort(v.serial()), hint, previous
	d, err := s.config.ADB.Find(ctx, q)
	if (err == nil || q.GuardPort) && (!s.current(v) || q.Registered != s.adbPort(v.serial()) || q.GuardPort && ctx.Err() != nil) {
		return stationadb.Device{}, stationadb.ErrChanged
	}
	if err != nil {
		return stationadb.Device{}, err
	}
	if d.Generation.Known() {
		v.a.verifiedADB.Store(&d)
	}
	return d, nil
}

func (j *job) remoteCommand() (object, error) {
	r, v := j.r, j.target
	command := text(r.data, "command")
	timeout, e := intField(r.data, "timeout", 60, 1, 604800)
	allowed := []string{"command", "timeout", "stdin_artifact", "titanx", "command_session"}
	if j.kind == "ssh-command" {
		allowed = append(allowed, "ssh_login")
	}
	if !r.only(allowed...) || e != nil || len(command) > 2048 || !utf8.ValidString(command) || strings.TrimSpace(command) == "" || strings.ContainsRune(command, 0) {
		return nil, problem(400, "invalid board command parameters")
	}
	if v.serial() == "" || text(r.data, "serial") != v.serial() {
		return nil, problem(409, "an identified board is required")
	}
	c := &remoteCommand{command: command, timeout: time.Duration(timeout) * time.Second, transport: "adb"}
	doc := object{"kind": j.kind, "serial": v.serial(), "connection_id": r.data["connection_id"], "command": command, "timeout": timeout}
	if j.kind == "ssh-command" {
		c.transport = "ssh"
		if raw, ok := r.data["ssh_login"]; ok {
			m, valid := raw.(object)
			if !valid || len(m) != 2 {
				return nil, problem(400, "SSH 作业登录参数无效")
			}
			c.login, e = parseLogin(m, "user", "password")
			if e != nil {
				return nil, e
			}
			doc["ssh_user"] = c.login.user
			delete(j.r.data, "ssh_login")
		}
	}
	c.input, e = j.commandInput(doc, true)
	if e != nil {
		return nil, e
	}
	j.prepare = c.prepare
	j.run = c.run
	return doc, nil
}

func (j *job) requireExecution() error {
	q := j.admission
	if q.Proof == nil {
		return problem(423, "此命令需要当前板卡执行占用")
	}
	lease, err := j.s.registry.Lease(j.r.ctx, stationtask.LeaseRequest{
		Actor: q.Actor, ClientID: q.ClientID, Action: "check", Required: true, Proof: q.Proof,
		Serial: q.Serial, ConnectionID: q.ConnectionID, Channel: q.Proof.Channel,
		BeforeCommand: j.id == "" && q.Proof.Channel != "",
	})
	if err == nil && lease.InputOwner != nil {
		j.leaseExpires = time.Unix(0, int64(lease.InputOwner.Expires*1e9))
	}
	return err
}

func adbUnavailable(err error) bool {
	return errors.Is(err, stationadb.ErrOffline) || errors.Is(err, stationadb.ErrListing)
}

func adbLookupFailure(err error) error {
	var failure *stationtask.QueueFailure
	if errors.As(err, &failure) || errors.Is(err, stationtask.ErrRegistryLost) {
		return err
	}
	return problem(409, err.Error())
}

func (c *remoteCommand) prepare(j *job) error {
	if e := j.requireExecution(); e != nil {
		return e
	}
	if c.input.file != nil && c.input.file.State != "ready" {
		return problem(409, "命令输入文件未就绪")
	}
	c.registered = j.s.adbPort(j.target.serial())
	// ADB opens a separate stream for host-key verification. It never
	// borrows a PTY or another session's stdin.
	d, e := j.s.findADB(j.r.ctx, j.target, false, nil)
	if c.transport == "ssh" && adbUnavailable(e) {
		if sshAddress(j.target.sshInfo()) == "" {
			j.transportUnavailable = true
			return problem(409, "本板暂无可用的 SSH 地址")
		}
		// Host keys only, before admission. The serial writer and the
		// original SSH authorization are checked for every probe write.
		c.uart = true
		probe := *j
		probe.ctx, probe.stop = context.WithTimeout(j.r.ctx, 30*time.Second)
		defer probe.stop()
		c.serialPublic, e = c.hostKeys(&probe)
		if e != nil {
			return e
		}
		return c.current(j)
	}
	if e != nil {
		j.transportUnavailable = adbUnavailable(e)
		return adbLookupFailure(e)
	}
	c.device = d
	j.admission.USBPort = d.Port
	return c.current(j)
}

func (c *remoteCommand) current(j *job) error {
	s, v := j.s, j.target
	if !s.current(v) || !v.live() {
		return problem(409, "板卡串口连接已变化，命令未执行")
	}
	if s.adbPort(v.serial()) != c.registered {
		return problem(409, "USB 调试接线配置已变化，命令未执行")
	}
	if !c.uart && !s.config.ADB.Verify(c.device) {
		return problem(409, "原 USB 调试连接不可用，命令未执行")
	}
	return nil
}

func (c *remoteCommand) open(j *job) (stationadb.Channel, error) {
	if c.uart {
		return c.openSSH(j)
	}
	// SSH commands and file copies re-verify the host key via ADB after
	// their admission. Recheck that auxiliary channel before touching it.
	if c.transport == "ssh" {
		release, err := j.s.borrowTransport(j.ctx, j.target, "adb")
		if err != nil {
			return nil, err
		}
		defer release()
	}
	d, e := j.s.config.ADB.Find(j.ctx, stationadb.Search{Serial: j.target.serial(), Registered: c.device.Port, Fixed: true, Previous: &c.device})
	if e != nil {
		j.transportUnavailable = adbUnavailable(e) && j.ctx.Err() == nil
		return nil, problem(409, "原 USB 调试连接不可用，命令未执行")
	}
	if !c.device.SameBoot(d) {
		return nil, problem(409, "板卡已重新启动，命令未执行")
	}
	if err := c.current(j); err != nil {
		return nil, err
	}
	c.device = d
	if c.transport == "ssh" {
		return c.openSSH(j)
	}
	channel, e := j.s.config.ADB.Prepare(j.ctx, d)
	if e != nil {
		j.transportUnavailable = adbUnavailable(e) && j.ctx.Err() == nil
		return nil, problem(409, "控制机无法准备 ADB 原生命令通道，命令未执行")
	}
	return channel, nil
}

type commandOutput struct {
	head, tail []byte
	stream     *commandStream
	size       int64
}

func (o *commandOutput) Write(p []byte) (int, error) {
	if o.stream != nil {
		o.stream.append(p)
	}
	o.head = append(o.head, p[:min(len(p), 4096-len(o.head))]...)
	if len(p) >= 128 {
		o.tail = append(o.tail[:0], p[len(p)-128:]...)
	} else {
		o.tail = append(o.tail, p...)
		if len(o.tail) > 128 {
			o.tail = append(o.tail[:0], o.tail[len(o.tail)-128:]...)
		}
	}
	o.size += int64(len(p))
	return len(p), nil
}

// A matching final frame proves dispatch, even if the local process reports
// a later close error. An arbitrary exit from adb or ssh is never enough.
func (o *commandOutput) receipt(marker string) (string, int64, string) {
	n := o.size
	outcome := ""
	if marker != "" && bytes.HasSuffix(o.tail, []byte("\n")) {
		start := "\x1e" + marker + ":"
		if offset := bytes.LastIndex(o.tail, []byte(start)); offset >= 0 {
			code := strings.TrimSuffix(string(o.tail[offset+len(start):len(o.tail)-1]), "\r")
			exit, e := strconv.ParseUint(code, 10, 8)
			if code == "rejected" || e == nil && strconv.FormatUint(exit, 10) == code {
				n -= int64(len(o.tail) - offset)
				outcome = code
				if o.stream != nil {
					o.stream.trim(n)
				}
			}
		}
	}
	return strings.ToValidUTF8(string(o.head[:min(n, int64(len(o.head)))]), "�"), max(0, n-int64(len(o.head))), outcome
}

func (c *remoteCommand) script(marker string, withInput bool) string {
	stdin := " </dev/null"
	if withInput {
		stdin = ""
	}
	return c.device.IdentityScript() + `boot=$(cat /proc/sys/kernel/random/boot_id)
if [ "$serial" != ` + stationshell.Quote(c.device.Serial) + ` ] || [ "$boot" != ` + stationshell.Quote(c.device.BootID) + ` ]; then
 printf '\036` + marker + `:rejected\n'; exit 0
fi
/bin/sh -c ` + stationshell.Quote(c.command) + stdin + `
printf '\036` + marker + `:%s\n' "$?"
`
}

func (c *remoteCommand) run(j *job) (err error) {
	v := j.target
	proof := j.admission.Proof
	receipt := j.commandReceipt(c.command, proof.ID)
	receipt["usb_port"], receipt["stderr"] = c.device.Port, ""
	c.input.annotate(receipt, true)
	result := object{c.transport + "_receipt": receipt}
	if e := j.change("update", result, ""); e != nil {
		return e
	}
	channel, e := c.open(j)
	if c.loginSource != "" {
		receipt["login_source"] = c.loginSource
	}
	if e != nil {
		receipt["state"], receipt["finished_at"] = "unavailable", epoch()
		if j.transportUnavailable {
			receipt["state"] = "transport-unavailable"
		}
		if c.authFailed {
			receipt["state"] = "auth-failed"
		}
		if err := j.change("update", result, ""); err != nil {
			return err
		}
		return e
	}
	defer channel.Close()
	if c.transport == "ssh" && j.admission.CommandSession {
		receipt["transport_reused"] = stationadb.ReusedSSH(channel)
	}
	var input io.Reader
	claimed := false
	if item := c.input.file; item != nil {
		if _, e = j.s.artifacts.Claim(j.ctx, item.ID, c.input.owner, j.id); e != nil {
			return e
		}
		claimed = true
		defer func() {
			if claimed {
				if end := c.input.finish(j, false); end != nil {
					err = end
				}
			}
		}()
		data, e := c.input.read(j, receipt)
		if e != nil {
			return e
		}
		input = bytes.NewReader(data)
	}
	receipt["serial_window"] = object{"connection_id": v.connection(), "start_off": v.a.stream.cursor()}
	receipt["started_at"], receipt["transport_id"], receipt["transport_engine"] = epoch(), c.device.Transport, channel.Engine()
	receipt["identity_channel"] = "adb"
	if c.transport == "adb" {
		receipt["boot_id"], receipt["lease_generation"] = c.device.BootID, proof.Generation
	}
	if c.uart {
		receipt["identity_channel"], receipt["transport_id"] = "uart", nil
	}
	if e = j.ctx.Err(); e != nil {
		return e
	}
	receipt["state"], result["cleanup_confirmed"] = "running", false
	if e = j.change("issue", result, ""); e != nil {
		return e
	}
	reject := func(reason error) error {
		receipt["state"], receipt["finished_at"], result["cleanup_confirmed"] = "rejected", epoch(), true
		if err := j.change("update", result, "not-issued"); err != nil {
			return err
		}
		return reason
	}
	if e = c.current(j); e != nil {
		return reject(e)
	}
	if e = j.ctx.Err(); e != nil {
		return reject(e)
	}
	if e = j.s.grants.CheckActor(j.ctx, j.r.actor, j.r.generation); e != nil {
		return reject(e)
	}
	if e = c.dispatch(j, channel, input, receipt, result, reject); e != nil {
		return e
	}
	if claimed {
		claimed = false
		if e = c.input.finish(j, receipt["exit_code"] == 0); e != nil {
			return e
		}
	}
	if e = j.change("complete", result, ""); e == nil && j.ctx.Err() == nil {
		stationadb.KeepSSH(channel)
	}
	return e
}

func (c *remoteCommand) dispatch(j *job, channel stationadb.Channel, input io.Reader, receipt, result object, reject func(error) error) error {
	var stdout, stderr commandOutput
	hidden := hiddenCommand(receipt)
	if !hidden && j.commandLog != nil {
		stdout.stream, stderr.stream = &j.commandLog.stdout, &j.commandLog.stderr
	}
	marker := "DECKLAB-" + strings.ToUpper(c.transport) + "-" + randomID()
	ctx, stop := context.WithTimeout(j.ctx, c.timeout)
	defer stop()
	exit, transportErr := channel.Run(ctx, c.script(marker, input != nil), input, &stdout, &stderr)
	out, n, code := stdout.receipt(marker)
	errout, m, _ := stderr.receipt("")
	if hidden {
		// The command may be echoed in either stream. Keep the exit marker.
		out, n, errout, m = "", 0, "", 0
	}
	receipt["finished_at"] = epoch()
	receipt[c.transport+"_exit_code"] = exit
	receipt["stdout"], receipt["stderr"], receipt["stdout_truncated_bytes"], receipt["stderr_truncated_bytes"] = out, errout, n, m
	if !hidden && j.commandLog != nil {
		j.commandLog.seal(j, receipt)
	}
	if code == "rejected" {
		return reject(problem(409, "板端身份或启动编号已变化，命令未执行"))
	}
	if code != "" && (transportErr == nil || input == nil) {
		status, _ := strconv.Atoi(code)
		receipt["state"], receipt["exit_code"], result["cleanup_confirmed"] = "exited", status, true
		if err := j.change("update", result, "observed"); err != nil {
			return err
		}
		return nil
	}
	state := "unconfirmed"
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		state = "timed-out"
	case j.ctx.Err() != nil:
		state = "cancelled"
	case transportErr != nil:
		state = "disconnected"
	}
	receipt["state"] = state
	if err := j.change("update", result, ""); err != nil {
		return err
	}
	return problem(502, strings.ToUpper(c.transport)+" 未收到退出回执，请从串口核对原命令")
}
