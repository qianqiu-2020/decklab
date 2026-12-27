//go:build decklab_registry_slice

package stationcore

import (
	"errors"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
)

func isTerminalJob(kind string) bool { return kind == "ssh-connect" || kind == "adb-connect" }
func (j *job) terminalStage(name, endpoint string) error {
	if j.ctx.Err() != nil {
		return j.ctx.Err()
	}
	step := object{"phase": name, "at_ms": time.Now().UnixMilli()}
	if endpoint != "" {
		step["endpoint"] = endpoint
	}
	j.stages = append(j.stages, step)
	if len(j.stages) > 16 {
		j.stages = j.stages[len(j.stages)-16:]
	}
	done := 0
	if name == "session-ready" {
		done = 1
	}
	return j.progress(object{"phase": name, "done": done, "total": 1, "stages": j.stages})
}

type terminalJob struct {
	title                          string
	login                          *credentials
	explicitUser, explicitPassword bool
	previous, boot                 string
	fail                           object
}

func (j *job) terminalJob() error {
	r, v := j.r, j.target
	if !v.live() || v.serial() != text(r.data, "serial") {
		return problem(409, "终端会话需要已识别且在线的原板卡")
	}
	t := &terminalJob{title: text(r.data, "title")}
	if r.member != nil {
		t.title = "SSH · " + text(r.member, "name")
	}
	if utf8.RuneCountInString(t.title) > 2048 {
		t.title = string([]rune(t.title)[:2048])
	}
	if j.kind == "ssh-connect" {
		if v.byPort() {
			return portModeIdentityError()
		}
		if !r.only("ssh_user", "ssh_password", "title", "new_session") {
			return problem(400, "invalid SSH connection parameters")
		}
		if v.b == nil {
			if !r.owner {
				return problem(403, "识别串口需要主访问身份")
			}
			j.admission.Identify = &stationtask.IdentifyAttachment{Path: v.a.port.Key, Device: v.a.port.Device}
		}
		t.explicitUser = r.data["ssh_user"] != nil
		t.explicitPassword = r.data["ssh_password"] != nil
		if t.explicitUser || t.explicitPassword {
			login := object{"user": "root", "password": ""}
			if t.explicitUser {
				login["user"] = r.data["ssh_user"]
			}
			if t.explicitPassword {
				login["password"] = r.data["ssh_password"]
			}
			var e error
			t.login, e = parseLogin(login, "user", "password")
			if e != nil {
				return e
			}
		}
	} else {
		if !r.only("recover_from", "title") {
			return problem(400, "invalid ADB connection parameters")
		}
		if v.b == nil {
			return problem(409, "终端会话需要已识别且在线的原板卡")
		}
		t.previous = text(r.data, "recover_from")
		if t.previous != "" {
			if e := t.checkRecovery(j); e != nil {
				return e
			}
		}
	}
	j.run = t.run
	return nil
}
func (j *job) terminalCheck() error {
	if e := j.ctx.Err(); e != nil {
		return e
	}
	if j.s.degrading() {
		return stationtask.ErrRegistryLost
	}
	if !j.target.live() || !j.s.current(j.target) {
		return problem(409, "device connection changed")
	}
	return j.s.grants.CheckActor(j.ctx, j.r.actor, j.r.generation)
}
func (t *terminalJob) run(j *job) (err error) {
	if e := j.stage("checking-session-target"); e != nil {
		return e
	}
	if e := j.change("issue", nil, ""); e != nil {
		return e
	}
	t.fail = object{"cleanup_confirmed": true}
	var h *shell
	var created bool
	defer func() {
		if err == nil || j.s.registry.Lost() {
			return
		}
		if created && h != nil {
			h.stop()
			<-h.done
			if h.closeErr != nil {
				delete(t.fail, "cleanup_confirmed")
			}
		}
		if len(t.fail) > 0 {
			if e := j.change("update", t.fail, ""); e != nil {
				err = e
			}
		}
	}()
	if err = j.terminalCheck(); err != nil {
		return err
	}
	result := object{"ok": true}
	if j.kind == "ssh-connect" {
		h, created, err = t.ssh(j, result)
	} else {
		h, err = t.adb(j, result)
		created = h != nil
	}
	if err != nil {
		return err
	}
	if err = j.terminalCheck(); err != nil {
		return err
	}
	if err = j.stage("session-ready"); err != nil {
		return err
	}
	result["sid"], result["ip"], result["serial"], result["device_key"] = h.sid, h.address, j.target.serial(), j.target.key()
	return j.change("complete", result, "")
}

func (j *job) refreshSSH(pending bool) (string, error) {
	if e := j.stage("reading-ssh-address-from-console"); e != nil {
		return "", e
	}
	p, e := j.s.readProfile(j.ctx, j.target)
	if e != nil {
		return "", e
	}
	if p.probe == "manual" {
		return "", problem(409, "manual console")
	}
	if e = j.stage("acquiring-console"); e != nil {
		return "", e
	}
	info, ev, e := j.readIdentity(p, "")
	if e != nil {
		return "", e
	}
	if e = j.stage("applying-probe-result"); e != nil {
		return "", e
	}
	if info["identified"] == false {
		return "", problem(409, "无法核实板卡身份")
	}
	if pending {
		if e = j.bind(info, ev); e != nil {
			return "", e
		}
		v, e := j.s.selectView("", "", j.target.connection())
		if e != nil || v.b == nil || v.a != j.target.a {
			return "", problem(409, "板卡身份已变化")
		}
		j.target = v
	} else {
		o, e := j.s.observations(j.ctx, ev)
		if e != nil {
			return "", e
		}
		selected := o.pick(ev, "")
		if selected.Serial == "" || selected.Serial != j.target.serial() || selected.Failure != "" {
			return "", problem(409, "原板卡身份未确认")
		}
	}
	return sshAddress(info), nil
}

func (t *terminalJob) ssh(j *job, result object) (*shell, bool, error) {
	s := j.s
	if e := j.stage("selecting-ssh-address"); e != nil {
		return nil, false, e
	}
	pending := j.target.b == nil
	address := ""
	verify := false
	if !pending {
		address = sshAddress(j.target.sshInfo())
		if t.login != nil && j.r.owner {
			known, e := s.registry.Terminal(j.ctx, stationtask.TerminalRequest{Action: "identified", Serial: j.target.serial(), ConnectionID: j.target.connection()})
			if e != nil {
				return nil, false, e
			}
			verify = known.Changed == nil || !*known.Changed
		}
	}
	if pending || address == "" || verify {
		var e error
		address, e = j.refreshSSH(pending)
		if e != nil || address == "" {
			if pending {
				t.fail["code"] = "ssh-target-not-identified"
			}
			if e != nil {
				return nil, false, e
			}
			return nil, false, problem(409, "本板暂无可用的 SSH 地址")
		}
	}
	if e := j.terminalStage("found-ssh-address", address); e != nil {
		return nil, false, e
	}
	v := j.target
	persistent := j.r.actor != "web"
	dedicated := j.r.data["new_session"] == true
	if persistent && !dedicated {
		for _, h := range v.a.shells.all() {
			if h.kind == "ssh" && !h.dedicated && h.actor == j.r.actor && h.v.serial() == v.serial() && h.alive() {
				if e := j.stage("reusing-ssh-session"); e != nil {
					return nil, false, e
				}
				if t.title != "" {
					h.control.Lock()
					h.title = t.title
					h.control.Unlock()
				}
				result["already_connected"] = true
				return h, false, nil
			}
		}
	}
	if !v.a.shells.reserve(s.config.TerminalLimit) {
		return nil, false, problem(423, "终端会话已达上限")
	}
	defer v.a.shells.release()
	if e := j.stage("reading-ssh-settings"); e != nil {
		return nil, false, e
	}
	var key *boardKey
	var saved *stationtask.BoardLogin
	var e error
	if t.login == nil {
		key, e = s.readBoardKey(v.serial())
		if e != nil {
			t.fail["code"], t.fail["ssh_user"] = "ssh-key-failed", ""
			return nil, false, e
		}
		if key != nil && key.Pins == "" {
			key = nil
		}
	}
	if key == nil {
		saved, e = s.registry.BoardLogin(j.ctx, v.serial())
		if e != nil {
			return nil, false, e
		}
	}
	var revision int64
	p := s.localProfile(v.serial(), v.a.port.Key)
	if saved != nil {
		revision = int64(saved.Revision)
		p.ssh = credentials{saved.User, saved.Password, true}
	} else if t.login == nil && key == nil {
		var family string
		p, family, e = s.loginProfile(j.ctx, v, p)
		if e != nil {
			return nil, false, e
		}
		if needsLogin(v, p, family) {
			t.fail["code"], t.fail["ssh_user"] = "ssh-credentials-required", ""
			if e = j.stage("ssh-credentials-needed"); e != nil {
				return nil, false, e
			}
			return nil, false, problem(409, "需要 SSH 登录信息")
		}
	}
	auth := "authenticating-ssh-default"
	if t.login != nil {
		auth = "authenticating-ssh-explicit"
		if t.explicitUser {
			p.ssh.user = t.login.user
		}
		if t.explicitPassword {
			p.ssh.password = t.login.password
		}
	} else if key != nil {
		auth = "authenticating-ssh-key"
	} else if saved != nil {
		auth = "authenticating-ssh-saved"
	}
	if e = j.terminalStage(auth, address); e != nil {
		return nil, false, e
	}
	if e = j.terminalCheck(); e != nil {
		return nil, false, e
	}
	options := stationadb.SSHOptions{Address: address, Port: 22, User: p.ssh.user, Password: p.ssh.password}
	if key != nil {
		options = key.login(address)
	}
	wire, e := s.config.SSHTerminal(j.ctx, options, 32, 120, func() error {
		if e := j.terminalCheck(); e != nil {
			return e
		}
		return j.terminalStage("opening-ssh-terminal", address)
	})
	if e != nil {
		if key != nil && (errors.Is(e, stationadb.ErrSSHLogin) || errors.Is(e, stationadb.ErrSSHHost)) {
			t.fail["code"], t.fail["ssh_user"] = "ssh-key-failed", key.User
		} else if errors.Is(e, stationadb.ErrSSHLogin) {
			t.fail["code"], t.fail["ssh_user"] = "ssh-authentication-failed", p.ssh.user
		}
		return nil, false, e
	}
	h := &shell{s: s, v: v, kind: "ssh", address: address, title: t.title, collaborator: j.r.member, actor: j.r.actor, generation: j.r.generation, persistent: persistent, dedicated: dedicated, wire: wire}
	if e = h.attach(j.ctx, j.r.client); e != nil {
		wire.Close()
		return nil, false, e
	}
	result["auto_configured"] = false
	if dedicated {
		result["already_connected"] = false
	}
	confirmed, note := false, ""
	if key != nil {
		// A successful key login must never overwrite the saved password.
		confirmed = true
	} else if saved != nil && t.login == nil {
		current, e := s.registry.Terminal(j.ctx, stationtask.TerminalRequest{Action: "login-metadata", Serial: v.serial()})
		confirmed = e == nil && current.Login != nil && current.Login.Saved && current.Login.Revision == revision
		if e != nil {
			note = "SSH 已连接，但服务端凭据存储不可用"
		} else if !confirmed {
			note = staleLogin
		}
	} else if j.r.owner && h.alive() && j.terminalCheck() == nil {
		q := stationtask.TerminalRequest{Action: "save-login", Serial: v.serial(), ConnectionID: v.connection(), User: p.ssh.user, Password: p.ssh.password, Revision: &revision}
		answer, e := s.registry.Terminal(j.ctx, q)
		confirmed = e == nil && answer.Changed != nil && *answer.Changed
		if e != nil {
			note = "SSH 已连接，但凭据保存失败，请检查服务端存储"
		} else if !confirmed {
			note = staleLogin
		}
	}
	result["ssh_credentials_saved"], result["ssh_credentials_note"] = confirmed, note
	return h, true, nil
}

const staleLogin = "SSH 已连接，但已保存配置或设备身份已变化，本次凭据未保存"

func (t *terminalJob) adb(j *job, result object) (*shell, error) {
	s, v := j.s, j.target
	if !v.a.shells.reserve(s.config.TerminalLimit) {
		return nil, problem(423, "终端会话已达上限")
	}
	defer v.a.shells.release()
	registered := s.adbPort(v.serial())
	d, e := s.findADB(j.ctx, v, false, j.terminalStage)
	// A disconnected transport may return before the owner requests recovery.
	// Match the boot from that diagnosis even when adbd needs no restart.
	if e == nil && t.boot != "" && d.BootID != t.boot {
		return nil, stationadb.ErrChanged
	}
	if errors.Is(e, stationadb.ErrOffline) && j.r.owner {
		if t.boot == "" {
			return nil, j.diagnoseADB()
		}
		d, e = t.recoverADB(j)
	}
	if e != nil {
		return nil, e
	}
	if e = j.terminalStage("opening-adb-terminal", d.Port); e != nil {
		return nil, e
	}
	check := func() error {
		if e := j.terminalCheck(); e != nil {
			return e
		}
		if s.adbPort(v.serial()) != registered || !s.config.ADB.Verify(d) {
			return stationadb.ErrChanged
		}
		return nil
	}
	if e = check(); e != nil {
		return nil, e
	}
	wire, e := s.config.ADBTerminal(j.ctx, d, 32, 120)
	if e != nil {
		return nil, e
	}
	if e = check(); e != nil {
		wire.Close()
		return nil, e
	}
	title := "USB ADB"
	if j.r.share != "" {
		title += " · 分享访客 " + j.r.share[len(j.r.share)-6:]
	}
	if j.r.member != nil {
		title += " · " + text(j.r.member, "name")
	}
	h := &shell{s: s, v: v, kind: "adb", address: d.Port, title: title, share: j.r.share, collaborator: j.r.member, actor: j.r.actor, generation: j.r.generation, wire: wire}
	if e = h.attach(j.ctx, j.r.client); e != nil {
		wire.Close()
		return nil, e
	}
	if t.previous != "" {
		result["recover_from"] = t.previous
	}
	return h, nil
}
