//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationdesktop"
)

func desktopAutoOwner(r request) bool {
	return r.owner && r.actor == "web" && r.member == nil && r.share == "" && r.connection == "" && !r.reservedDesktop()
}

func desktopAutoAvailable(r request, v view, c object) bool {
	return desktopAutoOwner(r) && v.live() && v.b != nil && !v.byPort() && v.a.controller == nil && c["provider"] != "helper"
}

// A conflicting or unverified USB identity must never trigger a write on
// another channel. Explicit access restrictions are handled separately,
// retaining the verified boot ID for the UART check.
func desktopADBUnavailable(err error) bool {
	return errors.Is(err, stationadb.ErrOffline) || errors.Is(err, stationadb.ErrUnauthorized) ||
		errors.Is(err, stationadb.ErrUSBPermission) || errors.Is(err, stationadb.ErrListing)
}

// Keep public connection evidence only, scoped to this desktop. A stage
// refresh may recheck the same SSH endpoint, never type on the console.
type desktopSerialLink struct {
	device stationadb.Device
	pins   string
	hosts  []string
}

var errDesktopSerialEnding = errors.New("尚未确认串口行尾。请在空闲的 Linux 命令提示符处按一次回车，看到新提示符后重试")
var errDesktopSerialBusy = errors.New("串口正在使用中，请等输入或传输结束，回到空闲命令提示符后再试")
var errDesktopSerialPending = errors.New("串口可能有未提交的输入，请先在终端确认已回到空闲命令提示符")

func (d *desktopSession) serialConfig(r request, v view) (object, string, object, error) {
	s, a := d.s, v.a
	ctx, cancel := context.WithTimeout(r.ctx, 25*time.Second)
	defer cancel()
	r.ctx = ctx
	if err := s.serialAllowed(ctx, r, v, true); err != nil {
		return nil, "", nil, err
	}
	if p := a.profile.Load(); p != nil && p.probe != "linux" {
		return nil, "", object{"code": "desktop-serial-not-ready"}, problem(409, "串口自动识别需要「内置 Linux 探测」。请检查「设备 → 探测设置」，也可连接 USB ADB 或手动设置桌面")
	}
	// Use the same single reader, idle Linux prompt, writer and turn-taking
	// protocol as board usage. Never log in, send a test newline or change
	// the target. No desktop information or private key crosses the UART.
	j := job{s: s, r: r, ctx: ctx, target: v, kind: "desktop-identify"}
	started := false
	script := "(\n" + sshKeyProbe + "\n) 2>/dev/null | sed 's/^/SD_DESKTOP_/'"
	raw, err := j.idleCommand(script, func() error {
		if a.status() != nil || a.capturePaused() || a.transfer.Load() != nil || time.Since(a.lastTerminalInput) < time.Second {
			return errDesktopSerialBusy
		}
		// Audit fragments belong to individual tabs. A different tab can
		// have submitted or cancelled the line at the physical terminal.
		if len(a.commands) != 0 {
			a.dispatch.Lock()
			clear := a.display.submission.atPrompt
			a.dispatch.Unlock()
			if !clear {
				return errDesktopSerialPending
			}
		}
		if err := s.serialAllowed(ctx, r, v, true); err != nil {
			return err
		}
		started = true
		return nil
	})
	if err != nil {
		switch err {
		case errDesktopSerialEnding, errDesktopSerialPending, errDesktopSerialBusy:
			return nil, "", object{"code": "desktop-serial-not-ready"}, problem(409, err.Error())
		}
		if !started {
			return nil, "", object{"code": "desktop-serial-not-ready"}, problem(409, "USB ADB 无法读取桌面入口。请在串口登录 Linux，等命令提示符空闲后重试")
		}
		return nil, "", object{"code": "desktop-serial-unconfirmed"}, problem(409, "未确认串口识别结果，请检查终端和接线后再试")
	}
	var reply strings.Builder
	for line := range strings.SplitSeq(raw, "\n") {
		if value, ok := strings.CutPrefix(line, "SD_DESKTOP_"); ok {
			reply.WriteString(value)
			reply.WriteByte('\n')
		}
	}
	public := reply.String()
	board, err := stationadb.ParseIdentity(public)
	if err != nil || board.Serial != v.serial() || d.usbBoot != "" && board.BootID != d.usbBoot || !s.current(v) || ctx.Err() != nil {
		return nil, "", object{"code": "desktop-identity-changed"}, problem(409, "串口返回的板号或启动编号无法确认，请重新识别板卡")
	}
	link := &desktopSerialLink{device: board, pins: stationadb.HostKeyPins(public), hosts: stationdesktop.Hosts(object{"ips": sshKeyAddresses(public)})}
	if len(link.hosts) == 0 {
		return nil, "", object{"code": "desktop-network-required"}, problem(409, "已通过串口确认板卡。请接入网络并取得 IPv4 地址，或连接 USB ADB")
	}
	if link.pins == "" {
		return nil, "", object{"code": "desktop-ssh-required", "serial_hosts": link.hosts}, problem(409, "未读到本板的 SSH 主机公钥，请检查 SSH 服务或手动设置桌面")
	}
	c, stage, err := link.login(r, s, v, false)
	if err != nil {
		info, failure := link.failure(err)
		return nil, stage, info, failure
	}
	d.serialLink = link
	d.log("desktop-serial", "串口核对板号和启动编号 · SSH 核对桌面入口 · "+stage)
	if c == nil && stage != "lxqt-not-installed" {
		msg := "已确认板卡，未找到可用的 GNOME 远程登录入口。请检查 SSH 账号权限或手动设置桌面"
		if strings.HasPrefix(stage, "lxqt-") {
			msg = "已识别 Bianbu 桌面。请检查 Wayland 和 WayVNC 是否就绪，或手动设置桌面"
		}
		return nil, stage, object{"code": "desktop-auto-unavailable", "serial_hosts": link.hosts, "login_stage": stage}, problem(409, msg)
	}
	return c, stage, nil, nil
}

var (
	errDesktopSSHRequired = errors.New("已通过串口确认板卡。请先在 SSH 设置配置免密登录或保存本板账号")
	errDesktopSSHSettings = errors.New("请检查本板 SSH 设置")
	errDesktopSSHHost     = errors.New("SSH 主机公钥未通过核对。更换系统后请重新验证本板 SSH 设置")
	errDesktopSSHAccess   = errors.New("已连接本板的 SSH，但当前账号无权读取桌面入口。请在 SSH 设置中选择有权限的账号，或手动设置桌面")
	errDesktopSSHSession  = errors.New("未能在同一次启动中核对桌面入口，请检查 SSH 账号权限和板卡状态")
)

// Discovery, the separate VNC stream, and a later login-stage check all
// cross the same SSH boundary. Keep unrelated lease/registry errors intact.
func (link *desktopSerialLink) failure(err error) (object, error) {
	code := "desktop-ssh-unavailable"
	switch err {
	case errDesktopSSHRequired:
		code = "desktop-ssh-required"
	case stationadb.ErrSSHLogin, stationadb.ErrSSHConnect, errDesktopSSHSettings, errDesktopSSHHost, errDesktopSSHAccess, errDesktopSSHSession:
	default:
		return nil, err
	}
	return object{"code": code, "serial_hosts": link.hosts}, problem(409, err.Error())
}

func (link *desktopSerialLink) check(r request, s *Station, v view) error {
	if !desktopAutoOwner(r) || !s.current(v) || v.serial() != link.device.Serial || r.ctx.Err() != nil {
		return problem(409, "板卡连接已变化，请重新打开桌面")
	}
	// The UART probe has ended. This link reuses only its SSH evidence.
	return s.remoteAccess(r.ctx, r, v, "desktop")
}

func (link *desktopSerialLink) connect(r request, s *Station, v view) (stationadb.Channel, error) {
	if err := link.check(r, s, v); err != nil {
		return nil, err
	}
	login, err := s.savedBoardLogin(r.ctx, v.serial(), link.hosts[0])
	if err != nil || s.config.OpenSSH == nil {
		return nil, errDesktopSSHSettings
	}
	if login.LoginSource == "" {
		return nil, errDesktopSSHRequired
	}
	// Only fall through on connection failures. No retry after a denied
	// login, mismatched host key, or unconfirmed command.
	for _, host := range link.hosts {
		if err := link.check(r, s, v); err != nil {
			return nil, err
		}
		login.Address = host
		channel, err := s.config.OpenSSH(r.ctx, login, link.pins)
		if errors.Is(err, stationadb.ErrSSHConnect) {
			continue
		}
		if err != nil {
			if errors.Is(err, stationadb.ErrSSHLogin) {
				return nil, stationadb.ErrSSHLogin
			}
			return nil, errDesktopSSHHost
		}
		if err := link.check(r, s, v); err != nil {
			channel.Close()
			return nil, err
		}
		link.hosts = []string{host}
		return channel, nil
	}
	return nil, stationadb.ErrSSHConnect
}

func (link *desktopSerialLink) login(r request, s *Station, v view, stageOnly bool) (object, string, error) {
	ctx, cancel := context.WithTimeout(r.ctx, 14*time.Second)
	defer cancel()
	r.ctx = ctx
	release, err := s.borrowTransport(ctx, v, "ssh")
	if err != nil {
		return nil, "", err
	}
	defer release()
	channel, err := link.connect(r, s, v)
	if err != nil {
		return nil, "", err
	}
	defer channel.Close()
	cfg, stage, err := stationdesktop.LoginOverSSH(ctx, channel, link.device, link.hosts[0], stageOnly)
	if errors.Is(err, stationdesktop.ErrDesktopSSHAccessLimited) {
		return nil, "", errDesktopSSHAccess
	}
	if err != nil {
		return nil, "", errDesktopSSHSession
	}
	if err := link.check(r, s, v); err != nil {
		return nil, "", err
	}
	return cfg, stage, nil
}
