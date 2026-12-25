//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/netip"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
)

func parseLogin(m object, user, password string) (*credentials, error) {
	u, ok := m[user].(string)
	pass, has := m[password].(string)
	c := credentials{u, pass, true}
	if !ok || !has || !validAccount(c) || utf8.RuneCountInString(c.user) > 128 || utf8.RuneCountInString(pass) > 4096 || strings.ContainsFunc(u, func(v rune) bool { return !unicode.IsPrint(v) }) {
		return nil, problem(400, "SSH 作业登录参数无效")
	}
	return &c, nil
}

// Only prefer the freshly verified addresses for this exact board and
// attachment. The board may have received a different DHCP lease.
type verifiedSSHLink struct {
	board *board
	ips   []string
}

func (v view) sshInfo() object {
	if v.a != nil {
		if live := v.a.verifiedSSH.Load(); live != nil && live.board == v.b && v.b != nil {
			info := object{}
			maps.Copy(info, v.b.info)
			info["ips"], info["sshd"] = live.ips, "active"
			return info
		}
	}
	return v.b.info
}

func sshAddress(info object) string {
	rows, _ := info["ips"].([]any)
	if lines, ok := info["ips"].([]string); ok {
		for _, line := range lines {
			rows = append(rows, line)
		}
	}
	for _, row := range rows {
		line, _ := row.(string)
		nic, ip, ok := strings.Cut(line, " ")
		if !ok || nic == "docker0" || strings.HasPrefix(ip, "172.17.") {
			continue
		}
		address, _, _ := strings.Cut(ip, "/")
		a, e := netip.ParseAddr(address)
		if e == nil && !a.IsLoopback() && !a.IsMulticast() && !a.IsUnspecified() && a.Zone() == "" {
			return a.String()
		}
	}
	return ""
}
func needsLogin(v view, p profile, family string) bool {
	if p.ssh != (credentials{"root", "bianbu", false}) {
		return false
	}
	if family == "buildroot" {
		if v.b == nil || v.a == nil {
			return true
		}
		ts, _ := v.b.info["ts"].(float64)
		return !strings.EqualFold(strings.Trim(text(v.b.info, "os_id"), "\"'"), family) || v.b.info["sshd"] != "active" || ts < v.a.started
	}
	return family == "debian"
}

func (s *Station) boardLogin(ctx context.Context, v view, custom *credentials) (stationadb.SSHOptions, error) {
	var cfg stationadb.SSHOptions
	if v.b == nil || !v.live() {
		return cfg, problem(409, "请先识别本板")
	}
	cfg.Address, cfg.Port = sshAddress(v.sshInfo()), 22
	if cfg.Address == "" {
		return cfg, problem(409, "本板暂无可用的 SSH 地址")
	}
	cfg, e := s.savedBoardLogin(ctx, v.serial(), cfg.Address)
	if e != nil || cfg.LoginSource != "" {
		return cfg, e
	}
	// TitanX may populate a job account even when none was selected. Use
	// the same local profile as the terminal and case-cli before considering it.
	p, family, e := s.loginProfile(ctx, v, s.localProfile(v.serial(), v.a.port.Key))
	if e != nil {
		return cfg, e
	}
	switch {
	case !needsLogin(v, p, family):
		cfg.User, cfg.Password, cfg.LoginSource = p.ssh.user, p.ssh.password, "profile"
	case custom != nil:
		cfg.User, cfg.Password, cfg.LoginSource = custom.user, custom.password, "job"
	default:
		return cfg, problem(409, "请先在本板的 SSH 设置保存登录信息")
	}
	return cfg, nil
}

// Only credentials explicitly saved for this board. In particular, an
// interactive desktop discovery never attempts a profile or job password.
func (s *Station) savedBoardLogin(ctx context.Context, serial, address string) (stationadb.SSHOptions, error) {
	cfg := stationadb.SSHOptions{Address: address, Port: 22}
	key, err := s.readBoardKey(serial)
	if err != nil {
		return cfg, err
	}
	if key != nil && key.Pins != "" {
		return key.login(address), nil
	}
	saved, err := s.registry.BoardLogin(ctx, serial)
	if err == nil && saved != nil {
		cfg.User, cfg.Password, cfg.LoginSource = saved.User, saved.Password, "saved"
	}
	return cfg, err
}

func (s *Station) sshMetadata(ctx context.Context, v view) (object, error) {
	var display stationtask.DisplayLogin
	if v.serial() != "" {
		var err error
		display, err = s.registry.DisplayLoginFor(ctx, v.serial())
		if err != nil {
			return nil, err
		}
	}
	return s.sshMetadataFrom(v, display), nil
}

func (s *Station) sshMetadataFrom(v view, display stationtask.DisplayLogin) object {
	port := ""
	if v.a != nil {
		port = v.a.port.Key
	} else if v.b != nil {
		port = v.b.record.LastPath
	}
	p, family := s.resolveLoginProfile(v, s.localProfile(v.serial(), port), display.FlashOS.Family, display.FlashOS.Updated)
	m := object{"user": p.ssh.user, "saved": false}
	if v.live() && v.b != nil && !v.byPort() {
		m["key_auto_restore"] = true
	}
	if family != "" {
		m["os_family"] = family
	}
	if v.serial() != "" {
		key, err := s.readBoardKey(v.serial())
		if err != nil {
			m["key_status"] = "error"
		} else if key != nil {
			m["key_user"], m["key_fingerprint"] = key.User, key.fingerprint()
			m["key_auto_restore"] = !key.DisableRestore
			if last := key.Restore; last != nil {
				// A previous process may have stopped before saving the final
				// receipt. Do not leave a permanent spinner or issue another edit.
				if last.Status == "waiting" || last.Status == "restoring" {
					s.jobs.mu.Lock()
					running := s.jobs.active[last.TaskID] != nil
					s.jobs.mu.Unlock()
					if !running {
						last.Status, last.Message = "unconfirmed", "恢复任务已中断，请核对原刷机任务和免密登录结果"
					}
				}
				m["key_restore"] = last
			}
			if key.Pins != "" {
				m["key_status"], m["saved"], m["user"] = "ready", true, key.User
				return m
			}
			m["key_status"] = "pending"
		}
		if display.Login.Saved {
			m["saved"] = true
			m["user"] = display.Login.User
			return m
		}
	}
	if needsLogin(v, p, family) {
		m["needs_credentials"], m["user"] = true, ""
	}
	return m
}

func (j *job) serialKeys() (string, error) {
	a := j.target.a
	if !a.write.TryLock() {
		return "", problem(423, "serial input busy")
	}
	defer a.write.Unlock()
	defer a.begin(j.ctx, j.stop, j.kind, j.r.actor, 15*time.Second)()
	term, e := j.console()
	if e != nil {
		return "", e
	}
	if e = term.ensure(); e != nil {
		return "", e
	}
	return term.run(stationadb.HostKeyProbe, 15*time.Second, false, nil, nil)
}

func (c *remoteCommand) hostKeys(j *job) (string, error) {
	raw := ""
	if c.uart {
		var e error
		raw, e = j.serialKeys()
		if e != nil {
			return "", e
		}
	} else {
		ctx, cancel := context.WithTimeout(j.ctx, 10*time.Second)
		defer cancel()
		channel, e := j.s.config.ADB.Prepare(ctx, c.device)
		if e != nil {
			return "", problem(409, "无法通过已绑定的 USB 连接核对 SSH 主机公钥")
		}
		defer channel.Close()
		var out commandOutput
		code, e := channel.Run(ctx, stationadb.HostKeyProbe, nil, &out, io.Discard)
		if e != nil || code != 0 || out.size > int64(len(out.head)) {
			return "", problem(409, "未读到与本板身份匹配的 SSH 主机公钥")
		}
		raw = string(out.head)
	}
	if !c.acceptSSHIdentity(j.target.serial(), raw) {
		return "", problem(409, "未读到与本板身份匹配的 SSH 主机公钥")
	}
	return raw, nil
}

// ADB discovery already fixed the USB device and its boot ID. On UART
// the identity probe establishes the boot to guard subsequent commands.
func (c *remoteCommand) acceptSSHIdentity(serial, raw string) bool {
	identity, err := stationadb.ParseIdentity(raw)
	if err != nil || identity.Serial != serial || !c.uart && identity.BootID != c.device.BootID {
		return false
	}
	if c.uart {
		c.device = identity
	}
	return true
}

func (c *remoteCommand) openSSH(j *job) (stationadb.Channel, error) {
	if sshAddress(j.target.sshInfo()) == "" {
		j.transportUnavailable = true
	}
	cfg, e := j.s.boardLogin(j.ctx, j.target, c.login)
	c.login = nil
	if e != nil {
		return nil, e
	}
	keys := c.serialPublic
	if !c.uart {
		keys, e = c.hostKeys(j)
		if e != nil {
			return nil, e
		}
	}
	if e = c.current(j); e != nil {
		return nil, e
	}
	if e = j.s.grants.CheckActor(j.ctx, j.r.actor, j.r.generation); e != nil {
		return nil, e
	}
	c.loginSource = cfg.LoginSource
	var ch stationadb.Channel
	if a := j.admission; a.CommandSession && a.Proof != nil && j.target.a != nil {
		scope := stationadb.SSHScope{Actor: a.Actor, Client: a.ClientID, Connection: a.ConnectionID, Lease: a.Proof.ID,
			Generation: a.Proof.Generation, Authorization: j.r.generation, Device: c.device, UART: c.uart}
		ch, e = j.target.a.commandSSH.Open(j.ctx, scope, j.leaseExpires, cfg, keys, j.s.config.OpenSSH)
	} else {
		ch, e = j.s.config.OpenSSH(j.ctx, cfg, keys)
	}
	if e != nil {
		j.transportUnavailable = errors.Is(e, stationadb.ErrSSHConnect)
		if cfg.LoginSource == "key" && (errors.Is(e, stationadb.ErrSSHLogin) || errors.Is(e, stationadb.ErrSSHHost)) {
			c.authFailed = errors.Is(e, stationadb.ErrSSHLogin)
			return nil, problem(409, stationtask.SSHKeyLoginDenied)
		}
		if errors.Is(e, stationadb.ErrSSHLogin) {
			c.authFailed = true
			if cfg.User == "root" {
				return nil, problem(409, stationtask.SSHRootLoginDenied)
			}
			if cfg.LoginSource == "saved" {
				return nil, problem(409, "板卡拒绝了 DeckLab 已保存的 SSH 账号，请在本板的 SSH 设置中重新连接并保存")
			}
			return nil, problem(409, "板卡拒绝了本次 SSH 登录，请检查账号及 sshd 的登录策略")
		}
		return nil, problem(409, "无法建立经主机公钥验证的 SSH 连接")
	}
	return ch, nil
}
