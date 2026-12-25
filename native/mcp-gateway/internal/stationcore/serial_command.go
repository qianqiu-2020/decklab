//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

var (
	noShellResponse = problem(409, stationtask.SerialPromptMissing)
	shellPrompt     = regexp.MustCompile(`[#$]\s*$`)
	loginPrompt     = regexp.MustCompile(`(?i)(?:^|\s)(?:login|用户名)[:：]?\s*$`)
	secretPrompt    = regexp.MustCompile(`(?:[Pp]assword|密码)[:：]\s*$`)
	deniedPrompt    = regexp.MustCompile(`[Ll]ogin incorrect|登录错误|认证失败|Authentication failure`)
)

func (j *job) serialCommand() (object, error) {
	r, v := j.r, j.target
	if _, selected := r.data["serial_case"]; selected {
		return j.serialCase()
	}
	command := text(r.data, "command")
	timeout, e := intField(r.data, "timeout", 60, 1, 604800)
	if !r.only("command", "timeout", "titanx", "stdin_artifact", "command_session") || e != nil || len(command) > 2048 || strings.TrimSpace(command) == "" || !utf8.ValidString(command) || strings.ContainsFunc(command, func(c rune) bool { return c != '\n' && c < 32 || c == 127 }) {
		return nil, problem(400, "invalid serial command parameters")
	}
	if v.serial() == "" && !v.byPort() || text(r.data, "serial") != v.serial() {
		return nil, problem(409, "an identified board is required")
	}
	j.admission.Port = v.portTarget()
	doc := object{"kind": j.kind, "serial": v.serial(), "connection_id": r.data["connection_id"], "command": command, "timeout": timeout, "titanx": nil}
	input, e := j.commandInput(doc, false)
	if e != nil {
		return nil, e
	}
	if input.file != nil && input.file.State != "ready" {
		j.prepare = func(*job) error { return problem(409, "串口输入文件未就绪") }
	}
	j.run = func(j *job) error { return j.runSerial(command, time.Duration(timeout)*time.Second, input, nil) }
	return doc, nil
}

type console struct {
	turns       bool
	verifyProbe bool
	staging     bool
	observe     func([]byte, string)
	capture     *window
	idleAt      *int64
	idleEnding  string
	ctx         context.Context
	a           *attachment
	guard       func(context.Context) error
	beforeFirst func(context.Context) error
	settings    consoleSettings
}
type consoleSettings struct {
	ending string
	manual bool
	login  func(context.Context) (credentials, error)
}

func (c console) write(line string) error {
	// Keep one deadline for the whole write, including the pauses.
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	c.ctx = ctx

	// The shell's line length and the UART's receive capacity are different
	// limits. Private idle samples can overrun the same port just after
	// identification. A staged stdin frame also contains many shell lines.
	// Pace that link separately from interactive input and standalone transfers.
	burst := 32
	quiet := 10 * time.Millisecond
	if c.staging {
		burst = 24
		quiet = 4 * time.Millisecond
	}
	idleSample := c.idleAt != nil && c.capture != nil
	if !c.verifyProbe && !idleSample && !c.staging || len(line) <= burst {
		return c.writeBurst(line, 0)
	}
	baud := time.Duration(max(1, c.a.settings.Baud))
	// Refuse before the first byte if this frame cannot fit the write budget.
	if idleSample || c.staging {
		need := time.Duration(len(line))*10*time.Second/baud + time.Duration((len(line)-1)/burst)*quiet
		if deadline, _ := ctx.Deadline(); time.Until(deadline) <= need {
			return context.DeadlineExceeded
		}
	}
	for off := 0; ; off += burst {
		end := min(off+burst, len(line))
		if err := c.writeBurst(line[off:end], off); err != nil || end == len(line) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(burst)*10*time.Second/baud + quiet):
		}
	}
}

func (c console) checkWrite(ctx context.Context, offset int) error {
	if err := c.guard(ctx); err != nil {
		return err
	}
	// Once a byte has been sent, a new cursor can be our own echo.
	if c.idleAt != nil && (c.a.input.owner() != nil || offset == 0 && c.a.stream.cursor() != *c.idleAt) {
		return problem(409, "console no longer idle")
	}
	if c.beforeFirst != nil && offset == 0 {
		return c.beforeFirst(ctx)
	}
	return nil
}

func (c console) writeBurst(line string, offset int) error {
	if e := c.ctx.Err(); e != nil {
		return e
	}
	c.a.preventProbe()
	beforeWrite := func(ctx context.Context, written int) error {
		return c.checkWrite(ctx, offset+written)
	}
	n, e := c.a.device.Write(c.ctx, []byte(line), stationuart.WriteGuards{BeforeOpen: c.guard, BeforeWrite: beforeWrite})
	if e != nil {
		return e
	}
	if n != len(line) {
		return problem(502, "serial delivery unconfirmed")
	}
	return nil
}

// Wait only on the existing reader's byte cursor. Never consume from the OS
// descriptor, and never splice an older reply into a new command.
func (c console) wait(start int64, timeout time.Duration, match func([]byte) bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(c.ctx, timeout)
	defer cancel()
	off := start
	var b []byte
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if c.a.stopping.Load() {
			return nil, problem(409, "serial connection changed")
		}
		p := c.raw().read(ctx, off, "", 0, time.Second)
		if p.Start != off || p.End-start > int64(len(c.raw().bytes)) {
			return nil, problem(502, "serial frame exceeded the capture window")
		}
		if len(p.Data) == 0 {
			continue
		}
		b = append(b, p.Data...)
		off = p.End
		if match(b) {
			return b, nil
		}
	}
}

func (c console) prompt(base int64, timeout time.Duration, patterns ...*regexp.Regexp) (int, error) {
	index := -1
	_, e := c.wait(base, timeout, func(raw []byte) bool {
		tail := stationshell.Clean(raw[max(0, len(raw)-4096):])
		for i, p := range patterns {
			if p.MatchString(tail) {
				index = i
				return true
			}
		}
		return false
	})
	return index, e
}
func (c console) ensure() error {
	a := c.a
	if err := c.checkPendingTurn(false); err != nil {
		return err
	}
	if c.settings.manual {
		// An explicit command or file transfer can use an already open
		// shell. Never send login details or a probe to an unknown board.
		if a.portID != "" && shellPrompt.MatchString(stationshell.Clean(a.stream.read(c.ctx, 0, "tail", 2048, 0).Data)) {
			if a.newline == "" {
				a.newline = "\r"
			}
			return nil
		}
		return problem(409, "manual terminal; complete login before retrying")
	}
	tail := stationshell.Clean(a.stream.read(c.ctx, 0, "tail", 2048, 0).Data)
	if secretPrompt.MatchString(tail) {
		return problem(409, "finish the existing serial login first")
	}
	if a.newline != "" && shellPrompt.MatchString(tail) {
		return nil
	}
	login := a.newline != "" && loginPrompt.MatchString(tail)
	if !login {
		endings := []string{"\r", "\n"}
		if c.settings.ending != "" {
			endings = []string{c.settings.ending}
		} else if a.newline == "\n" {
			endings[0], endings[1] = endings[1], endings[0]
		}
		for _, end := range endings {
			start, err := c.writeLogin("", end, nil)
			if err != nil {
				return err
			}
			i, e := c.prompt(start, 4*time.Second, shellPrompt, loginPrompt, secretPrompt)
			if errors.Is(e, context.DeadlineExceeded) {
				continue
			}
			if e != nil {
				return e
			}
			if i == 2 {
				return problem(409, "finish the existing serial login first")
			}
			a.newline = end
			if i == 0 {
				return nil
			}
			login = true
			break
		}
	}
	if !login {
		return noShellResponse
	}
	if c.settings.login == nil {
		return problem(409, "serial shell not ready")
	}
	account, e := c.settings.login(c.ctx)
	if e != nil {
		return e
	}
	if account.user == "" || !loginPrompt.MatchString(stationshell.Clean(a.stream.read(c.ctx, 0, "tail", 2048, 0).Data)) {
		return problem(409, "serial shell not ready")
	}
	start, e := c.writeLogin(account.user, a.newline, loginPrompt)
	if e != nil {
		return e
	}
	i, e := c.prompt(start, 12*time.Second, deniedPrompt, shellPrompt, secretPrompt)
	if e != nil {
		return e
	}
	if i == 1 {
		return nil
	}
	if i != 2 {
		return problem(409, stationtask.SerialLoginRefused)
	}
	start, e = c.writeLogin(account.password, a.newline, secretPrompt)
	if e != nil {
		return e
	}
	i, e = c.prompt(start, 20*time.Second, deniedPrompt, shellPrompt)
	if e != nil {
		return e
	}
	if i != 1 {
		return problem(409, stationtask.SerialLoginRefused)
	}
	return nil
}

func (c console) frameEnding() string {
	if c.idleAt != nil && c.idleEnding != "" {
		return c.idleEnding
	}
	return c.a.newline
}

func (c console) sendFrame(command, nonce string, transfer bool, before func() error) (int64, error) {
	if c.turns {
		return c.sendTurns(command, nonce, before)
	}
	if c.staging {
		if err := c.stageTransfer(command, nonce); err != nil {
			return 0, err
		}
		command = stationshell.RunTransfer + c.a.newline
	} else if c.verifyProbe {
		if e := c.stageProbe(command, nonce); e != nil {
			return 0, e
		}
		if err := c.ctx.Err(); err != nil {
			return 0, err
		}
		command = stationshell.RunProbe + c.a.newline
	} else {
		command = stationshell.Frame(command, nonce, c.frameEnding(), transfer)
	}
	// Charge the command to this task only after verification. Its reply
	// window excludes the echoed data and the shell's delivery check.
	start := c.raw().cursor()
	if before != nil {
		if e := before(); e != nil {
			return 0, e
		}
	}
	return start, c.write(command)
}

func (c console) run(command string, timeout time.Duration, transfer bool, before, after func() error) (string, error) {
	if c.frameEnding() == "" {
		return "", problem(409, "no confirmed console line ending")
	}
	nonce := randomID()
	if transfer {
		capture := c.a.captureFrame(nonce)
		defer c.a.finishFrame(capture)
		c.capture = capture.w
	}
	start, e := c.sendFrame(command, nonce, transfer, before)
	if e != nil {
		return "", e
	}
	if after != nil {
		if e := after(); e != nil {
			return "", e
		}
	}
	end := []byte("__SD_E_" + nonce + "__")
	raw, e := c.wait(start, timeout, func(b []byte) bool {
		if c.observe != nil {
			c.observe(b, nonce)
		}
		i := bytes.LastIndex(b, end)
		return i >= 0 && bytes.IndexByte(b[i+len(end):], '\n') >= 0
	})
	if e != nil {
		return "", e
	}
	reply, ok := stationshell.Response(raw, nonce)
	if !ok {
		return "", problem(502, "incomplete serial frame")
	}
	if c.turns {
		c.a.turnPending = nil
	}
	return reply, nil
}

// A short ownership check may already have the writer when the registry
// admits a command. Wait only before the first byte, never retry the command.
func (j *job) acquireConsole() error {
	a := j.target.a
	leave, err := a.prioritizeConsole(j.ctx)
	if err != nil {
		return err
	}
	defer leave()
	if a.write.TryLock() {
		return nil
	}
	if err := j.stage("acquiring-console"); err != nil {
		return err
	}
	deadline := time.NewTimer(250 * time.Millisecond)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for a.operation.Load() == nil && a.transfer.Load() == nil {
		select {
		case <-j.ctx.Done():
			return j.ctx.Err()
		case <-deadline.C:
			return problem(423, stationtask.SerialInputBusy)
		case <-tick.C:
			if a.write.TryLock() {
				return nil
			}
		}
	}
	return problem(423, stationtask.SerialInputBusy)
}

func (j *job) runSerial(command string, timeout time.Duration, input *commandInput, test *stationtask.SerialCaseReport) (err error) {
	var reservationID string
	if j.admission.Port != nil {
		reservationID = j.id
	} else if proof := j.admission.Proof; proof != nil {
		reservationID = proof.ID
	} else {
		return problem(423, "current execution lease required")
	}
	receipt := j.commandReceipt(command, reservationID)
	input.annotate(receipt, false)
	if test != nil {
		receipt["local_case"] = test
	}
	result := object{"serial_receipt": receipt}
	// Persist the association before trying the UART. Edge asks for the
	// task and its output together, including when dispatch was refused.
	if e := j.change("update", result, ""); e != nil {
		return e
	}
	a := j.target.a
	if e := j.acquireConsole(); e != nil {
		return e
	}
	defer a.write.Unlock()
	if e := j.ctx.Err(); e != nil {
		return e
	}
	defer a.begin(j.ctx, j.stop, j.kind, j.r.actor, timeout)()
	if e := j.stage("checking-shell"); e != nil {
		return e
	}
	c, e := j.console()
	if e != nil {
		return e
	}
	if e := c.ensure(); e != nil {
		if errors.Is(e, noShellResponse) {
			receipt["state"], receipt["finished_at"] = "transport-unavailable", epoch()
			if err := j.change("update", result, ""); err != nil {
				return err
			}
		}
		if test != nil && c.settings.manual {
			return problem(409, "请先在接口串口终端手动登录 Shell")
		}
		return e
	}
	nonce := randomID()
	issued, observed := false, false
	defer func() {
		if !issued || observed || j.s.registry.Lost() {
			return
		}
		receipt["state"], receipt["finished_at"] = "unconfirmed", epoch()

		if e := j.change("retain", result, ""); e != nil {
			err = e
		}
	}()
	script := stationshell.Command(command, nonce)
	checking := false
	if input.file != nil {
		plan, e := j.stageSerialInput(c, input, receipt, result, nonce)
		if e != nil {
			return e
		}
		defer func() {
			if !issued && !j.s.registry.Lost() {
				if e := j.discardSerialInput(plan, receipt, result, !checking); e != nil {
					err = e
				}
			}
		}()
		upload, e := plan.execute(j, "upload", j.progress)
		if e != nil {
			return e
		}
		receipt["stdin_transfer"] = upload
		script = stationshell.CommandWithInput(command, nonce)
	}
	hidden := hiddenCommand(receipt)
	if !hidden && j.commandLog != nil {
		c.observe = j.commandLog.serialObserver(nonce)
	}
	protect := func() error {
		if issued {
			return j.change("update", result, "")
		}
		if receipt["serial_window"] == nil {
			receipt["serial_window"] = object{"connection_id": a.id, "start_off": a.stream.cursor()}
		}
		receipt["state"], receipt["started_at"], result["cleanup_confirmed"] = "running", epoch(), false
		if e := j.change("issue", result, ""); e != nil {
			return e
		}
		issued = true
		return nil
	}
	if test != nil {
		// One timeout and one lock for the entire case, including the gaps
		// between steps. Every write still checks the pinned attachment.
		var cancel context.CancelFunc
		c.ctx, cancel = context.WithTimeout(c.ctx, timeout)
		defer cancel()
	}
	var data string
	var code int
	var failure error
	for i := 0; ; i++ {
		if test != nil {
			step := &test.Steps[i]
			nonce = randomID()
			script = stationshell.Command(step.Command, nonce)
		}
		// Serial file transfer verified stdin, not the wrapper that consumes
		// it. Also stage long and multi-line commands without a file. Demo
		// consoles decode a complete frame and do not run a shell.
		cc := c
		cc.verifyProbe = !j.s.config.simulated && (input.file != nil || len(script) > 256 || strings.Contains(script, "\n"))
		startStep := func() {
			if test != nil && test.Steps[i].Started == nil {
				started := epoch()
				test.Steps[i].Started = &started
			}
		}
		if cc.turns && input.file == nil && !issued {
			// A partial receiver line also needs recovery protection.
			// Wait for a quiet shell and a verified writer first.
			// File-backed commands already hold it from stage-input.
			cc.beforeFirst = func(ctx context.Context) error {
				if issued {
					return nil
				}
				startStep()
				if err := protect(); err != nil {
					return err
				}
				return c.guard(ctx)
			}
		}
		if cc.verifyProbe || cc.turns {
			if err := j.stage("verifying-command"); err != nil {
				return err
			}
			checking = true
		}
		var window serialCommandWindow
		waiting := false
		answer, e := cc.run(script, timeout, false, func() error {
			startStep()
			if err := protect(); err != nil {
				return err
			}
			if err := j.stage("sending-probe"); err != nil {
				return err
			}
			checking = false
			window = serialCommandWindow{sentAt: epoch(), start: a.bytes.Load()}
			return nil
		}, func() error {
			if err := j.stage("waiting-probe-response"); err != nil {
				return err
			}
			waiting = true
			return nil
		})
		if e != nil {
			if errors.Is(e, errProbeMismatch) {
				// The shell answered this check. It is safe to remove only
				// the verified input, never to send the execute line.
				checking = false
				return problem(502, stationtask.SerialCommandMismatch)
			}
			if errors.Is(e, context.DeadlineExceeded) && !a.stopping.Load() {
				if checking {
					return problem(504, stationtask.SerialCheckTimeout)
				}
				if waiting {
					receipt["wait_rx_bytes"] = a.commandTimeout(window)
					return problem(504, "串口未收到板端退出回执，请从原串口核对")
				}
			}
			return e
		}
		var ok bool
		data, code, ok = stationshell.Exit(answer, nonce)
		if !ok {
			return problem(502, "missing serial exit receipt")
		}
		if test == nil {
			break
		}
		failure = finishSerialStep(&test.Steps[i], data, code)
		if failure != nil || i+1 == len(test.Steps) {
			break
		}
	}
	receipt["state"], receipt["finished_at"], receipt["exit_code"] = "exited", epoch(), code
	if hidden {
		data = ""
	}
	receipt["end_off"], receipt["stdout"], receipt["stdout_truncated_bytes"] = a.stream.cursor(), data[:min(4096, len(data))], max(0, len(data)-4096)
	if !hidden && j.commandLog != nil {
		j.commandLog.stdout.completeSerial(data)
		j.commandLog.seal(j, receipt)
	}
	result["cleanup_confirmed"] = true
	observed = true
	if e := j.change("update", result, "observed"); e != nil {
		return e
	}
	if failure != nil {
		return failure
	}
	return j.change("complete", result, "")
}
