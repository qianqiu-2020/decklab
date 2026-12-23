//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"
)

func taskDocument(data object) object {
	doc := maps.Clone(data)
	for _, k := range []string{"request_id", "actor", "client_id", "key", "to_key"} {
		delete(doc, k)
	}
	return doc
}
func markerRequestID(serial, connection string) string {
	hash := sha256.Sum256([]byte(serial))
	return fmt.Sprintf("boot-marker-%s-%x", connection, hash[:8])
}
func newMarker() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("boot-%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
func (j *job) identify() error {
	r, v := j.r, j.target
	if v.byPort() {
		return portModeIdentityError()
	}
	if v.a.controllerReady() {
		return problem(409, "串口控制器不作为开发板识别")
	}
	if !v.live() || text(r.data, "serial") != v.serial() {
		return problem(409, "select the original online serial connection")
	}
	if r.data["login_os"] != nil {
		p := v.a.profile.Load()
		if p == nil || p.probe != "linux" {
			return problem(409, "本次选择登录系统需要内置 Linux 探测")
		}
	}
	a := &stationtask.IdentifyAttachment{Path: v.a.port.Key, Device: v.a.port.Device}
	if val, present := r.data["init_boot_marker"]; present {
		enabled, ok := val.(bool)
		if !ok {
			return problem(400, "init_boot_marker must be a boolean")
		}
		if enabled {
			if !r.only("init_boot_marker") {
				return problem(400, "invalid boot marker request")
			}
			p, e := j.s.readProfile(r.ctx, v)
			if e != nil {
				return e
			}
			if p.probe != "linux" {
				return problem(409, "only a Linux probe may request a boot marker")
			}
			a.BootMarker = v.serial()
			if a.BootMarker == "" {
				a.BootMarker = newMarker()
			} else if stationshell.Marker(a.BootMarker) == "" || text(v.b.info, "serial_source") != "boot-marker" {
				return problem(409, "board already identified")
			}
		}
	}
	if raw, exists := r.data["association"]; exists {
		m, ok := raw.(object)
		if !ok || len(m) != 3 || text(m, "nonce") == "" || text(m, "serial") == "" || strings.TrimSpace(text(m, "reason")) == "" || a.BootMarker != "" || v.b != nil {
			return problem(400, "invalid identity association confirmation")
		}
		j.admission.Association = &stationtask.IdentityAssociation{Nonce: text(m, "nonce"), Serial: text(m, "serial"), Reason: text(m, "reason")}
	}
	j.admission.Identify = a
	j.admission.IdentifyMaintainer = !r.owner
	j.run = (*job).runIdentify
	return nil
}

func portModeIdentityError() error {
	return problem(409, "接口模式不读取或绑定板号。需要识别时请先切回板卡模式。")
}
func (j *job) runIdentify() error {
	if e := j.stage("checking-probe-settings"); e != nil {
		return e
	}
	p, err := j.s.readProfile(j.ctx, j.target)
	if err != nil {
		return err
	}
	if p.probe == "manual" {
		return problem(409, stationtask.ProbeDisabled)
	}
	if j.r.data["login_os"] != nil && p.probe != "linux" {
		return problem(409, "profile changed")
	}
	// Keep the read and its identity commit together. A waiting caller
	// must revalidate the attachment after the probe has finished.
	finish := j.target.a.consoleTurns.tryMaintenance()
	if finish == nil {
		return problem(423, "console in use")
	}
	defer finish()
	marker := j.admission.Identify.BootMarker
	if marker == "" {
		if err = j.change("issue", nil, ""); err != nil {
			return err
		}
	} else if p.probe != "linux" {
		return problem(409, "profile changed")
	}
	if err = j.stage("acquiring-console"); err != nil {
		return err
	}
	info, evidence, err := j.readIdentity(p, marker)
	if err != nil {
		return err
	}
	if err = j.stage("applying-probe-result"); err != nil {
		return err
	}
	var result object
	if info["identified"] == false {
		if j.target.b != nil || j.admission.Association != nil {
			if j.target.b != nil {
				if err = j.change("mismatch", nil, ""); err != nil {
					return err
				}
			}
			return problem(409, "probe did not verify the registered board")
		}
		j.target.a.metadata.Store(&info)
		result = object{"identified": false}
	} else if err = j.bind(info, evidence); err != nil {
		return err
	}
	if err = j.stage("probe-finished"); err != nil {
		return err
	}
	return j.change("complete", result, "")
}

var errProbeMismatch = problem(502, "serial probe delivery mismatch")

// Assemble data on a slow UART, then check the shell variable against the
// original framed bytes. A terminal echo cannot authorize the execute line.
func (c console) stageProbe(script, nonce string) error {
	// A 9600 baud console needs several seconds in each direction.
	ctx, stop := context.WithTimeout(c.ctx, 30*time.Second)
	defer stop()
	c.ctx = ctx
	capture := c.a.captureFrame(nonce)
	defer c.a.finishFrame(capture)
	c.capture = capture.w
	want := stationshell.ProbePayload(script, nonce)
	prefix := "__decklab_command="
	for left := want; left != ""; {
		n := min(len(left), 144)
		part := left[:n]
		left = left[n:]
		if err := c.write(prefix + "'" + part + "'" + c.a.newline); err != nil {
			return err
		}
		prefix = "__decklab_command=${__decklab_command}"
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	start := c.raw().cursor()
	if err := c.write(`printf '\n%s%s:%s\n' '__SD_CHECK_' '` + nonce + `__' "$__decklab_command"` + c.a.newline); err != nil {
		return err
	}
	prefixBytes := []byte("\n__SD_CHECK_" + nonce + "__:")
	var match bool
	_, err := c.wait(start, 20*time.Second, func(data []byte) bool {
		_, data, found := bytes.Cut(data, prefixBytes)
		if !found {
			return false
		}
		line, _, done := bytes.Cut(data, []byte("\n"))
		match = done && string(bytes.TrimSuffix(line, []byte("\r"))) == want
		return done
	})
	if err != nil {
		return err
	}
	if !match {
		return errProbeMismatch
	}
	return nil
}

func (j *job) readIdentity(p profile, marker string) (object, stationuart.IdentityEvidence, error) {
	none := stationuart.IdentityEvidence{}
	a := j.target.a
	if !a.write.TryLock() {
		return nil, none, problem(423, "console in use")
	}
	defer a.write.Unlock()
	defer a.begin(j.ctx, j.stop, j.kind, j.r.actor, 30*time.Second)()
	// A settings update also holds the writer. Compare the published
	// profile here instead of repeating the directory read before byte one.
	if active := a.profile.Load(); active == nil || active.probe != p.probe || active.command != p.command {
		return nil, none, problem(409, "profile changed")
	}
	c := j.consoleForProfile(p)
	if err := j.stage("checking-shell"); err != nil {
		return nil, none, err
	}
	if err := c.ensure(); err != nil {
		return nil, none, err
	}
	script := stationshell.Probe
	if p.probe == "custom" {
		script = "sh -c " + stationshell.Quote(p.command) + `; __sd_probe_status=$?; printf '\n__SD_PROBE_EXIT=%s\n' "$__sd_probe_status"; unset __sd_probe_status`
	}
	if marker != "" {
		init := stationshell.BootMarkerExisting
		if j.target.b == nil {
			var ok bool
			if init, ok = stationshell.CreateMarker(marker); !ok {
				return nil, none, problem(400, "invalid boot marker")
			}
		}
		script = init + " && { " + script + "; }"
	}
	// The simulated terminal decodes whole frames without a real shell.
	c.verifyProbe = !j.s.config.simulated
	// On first connection there may be no model or boot banner. An
	// interactive Linux prompt with bracketed paste enabled is enough
	// to select a conservative transport, never to infer board identity.
	if c.verifyProbe && p.probe == "linux" && j.target.b == nil {
		tail := a.stream.read(c.ctx, 0, "tail", 2048, 0).Data
		line := tail[bytes.LastIndexAny(tail, "\r\n")+1:]
		if bytes.Contains(line, []byte("\x1b[?2004h")) {
			c.turns = true
		}
	}
	// Identification protects the port from the first staging write, even
	// if the prepared boot marker never reaches its execute line.
	if err := j.stage("sending-probe"); err != nil {
		return nil, none, err
	}
	if marker != "" {
		if err := j.change("issue", nil, ""); err != nil {
			return nil, none, err
		}
	}
	raw, err := c.run(script, 30*time.Second, false, nil, func() error { return j.stage("waiting-probe-response") })
	if err != nil {
		return nil, none, err
	}
	if err = j.stage("reading-probe-result"); err != nil {
		return nil, none, err
	}
	if marker != "" {
		if reason, ok := strings.CutPrefix(strings.TrimSpace(raw), "BOOT_MARKER_ERROR="); ok {
			switch reason {
			case "not-a-regular-file", "registered-marker-missing", "invalid-existing-marker":
				if e := j.change("boot-marker-refused", object{"reason": reason}, ""); e != nil {
					return nil, none, e
				}
			}
			return nil, none, problem(409, "boot marker not confirmed")
		}
	}
	info, ev, err := stationuart.ParseProbe(raw, p.probe == "custom")
	if err != nil {
		return nil, none, err
	}
	if marker != "" {
		status, receipt := "", ""
		for _, line := range strings.Split(raw, "\n") {
			if val, ok := strings.CutPrefix(line, "BOOT_MARKER_STATUS="); ok {
				if status != "" || val == "" {
					return nil, none, problem(409, "duplicate marker status")
				}
				status = val
			}
			if val, ok := strings.CutPrefix(line, "BOOT_MARKER_RECEIPT="); ok {
				if receipt != "" || val == "" {
					return nil, none, problem(409, "duplicate marker receipt")
				}
				receipt = val
			}
		}
		if receipt == "" || receipt != ev.Marker || status != "retained" && (status != "created" || receipt != marker) {
			return nil, none, problem(409, "boot marker not confirmed")
		}
		if err = j.change("boot-marker-observed", object{"marker": receipt, "status": status}, ""); err != nil {
			return nil, none, err
		}
	}
	info["ts"] = epoch()
	return info, ev, nil
}

func (s *Station) legacyIdentify(r request) (int, object, error) {
	if !r.owner {
		return 403, nil, problem(403, "primary access required")
	}
	if text(r.data, "key") == "" || r.data["kind"] != nil {
		return 400, nil, problem(400, "select an original serial connection")
	}
	marker := r.data["init_boot_marker"] == true
	if _, ok := r.data["request_id"]; !ok && !marker {
		v, e := r.target(s)
		if e != nil {
			return 404, nil, e
		}
		r.data["serial"], r.data["connection_id"] = v.serial(), v.connection()
	} else {
		if text(r.data, "connection_id") == "" {
			return 400, nil, problem(400, "include the original connection with an identification request")
		}
		if _, ok := r.data["serial"]; !ok {
			if !marker {
				return 400, nil, problem(400, "missing original serial")
			}
			r.data["serial"] = ""
		}
	}
	r.data["kind"] = "identify"
	return s.submitAndWait(r, 34*time.Second)
}

// Both the synchronous API and MCP use the original submitted task. A lost
// reply can only cause a lookup by its ID, never another terminal or command.
func (s *Station) submitAndWait(r request, timeout time.Duration) (int, object, error) {
	kind := text(r.data, "kind")
	marker := r.data["init_boot_marker"] == true
	data, e := s.submit(r)
	ref := object{"request_id": r.data["request_id"]}
	unknown := func() (int, object, error) {
		code := kind + "-outcome-unknown"
		if marker {
			code = "boot-marker-outcome-unknown"
		}
		ref["code"] = code
		return 503, ref, problem(503, "query the original task for the outcome")
	}
	if e != nil {
		var failure *stationtask.QueueFailure
		if errors.As(e, &failure) && failure.Status != 503 {
			return 0, data, e
		}
		return unknown()
	}
	row, _ := data["task"].(*stationtask.TaskReceipt)
	if row == nil {
		return unknown()
	}
	id := row.ID
	if id == "" {
		return unknown()
	}
	ref["task_id"] = id
	ctx, cancel := context.WithTimeout(r.ctx, timeout)
	defer cancel()
	r.ctx = ctx
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for row.State == "queued" || row.State == "running" {
		select {
		case <-ctx.Done():
			return unknown()
		case <-tick.C:
		}
		data, e = s.readJob(r, id)
		if e != nil {
			return unknown()
		}
		row, _ = data["task"].(*stationtask.TaskReceipt)
		if row == nil {
			return unknown()
		}
	}
	if kind == "identify" && (string(row.Outcome) == `"issued"` || string(row.Outcome) == `"unknown"`) {
		return unknown()
	}
	var payload object
	if len(row.Result) > 0 && json.Unmarshal(row.Result, &payload) != nil {
		return unknown()
	}
	if kind == "serial-rescue" {
		if _, ok := payload["ok"]; !ok {
			state := "not-issued"
			if string(row.Outcome) == `"unknown"` {
				state = "unknown"
			}
			payload = rebindResult(state, "请查看原任务并核对串口状态", false)
		}
		delete(payload, "status")
		return 200, payload, nil
	}
	if !marker {
		ref["device_key"] = r.data["key"]
	}
	if row.State == "completed" {
		maps.Copy(ref, payload)
		if kind == "ssh-connect" {
			ref["persistent"] = r.actor != "web"
		}
		return 200, ref, nil
	}
	if refusal, ok := payload["boot_marker_refusal"].(object); ok {
		return 502, ref, problem(502, "/boot 标记初始化失败: "+text(refusal, "reason"))
	}
	for _, key := range []string{"code", "identity_confirmation", "ssh_user", "sshd"} {
		if val, ok := payload[key]; ok {
			ref[key] = val
		}
	}
	return 502, ref, problem(502, row.Error)
}
