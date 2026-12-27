package stationupdate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"strings"

	"decklab/mcp-gateway/internal/stationrelease"
)

const macHelp = `decklab install [--open] [--confirm]
decklab service start [--open] | stop | status | verify
decklab update [VERSION | --prepare VERSION | --archive FILE --sha256 DIGEST]
decklab update --hermes-image FILE --sha256 DIGEST
decklab rollback --confirm | --to PREVIOUS_MANIFEST_SHA256
decklab uninstall --confirm | --yes

安装到当前账号并在登录时启动。停止后可手动启动，下次登录时也会启动。
卸载保留工位数据。离线更新请先从原渠道取得 ZIP 和 SHA-256。
回退只替换工位程序，不回滚设置、数据库或日志。`

// MacCommand handles only installation commands. Running a portable ZIP
// remains foreground-only until the user explicitly chooses Install.
func MacCommand(ctx context.Context, root, base string, args []string, out io.Writer, serve macServe) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return true, err
	}
	m := macPaths(home, base)
	switch args[0] {
	case "start":
		if root != m.root || len(args) > 1 && (len(args) != 2 || args[1] != "--open") {
			return false, nil
		}
		args = append([]string{"service"}, args...)
	case "service", "install", "rollback", "uninstall", "update":
	default:
		return false, nil
	}
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		fmt.Fprintln(out, macHelp)
		return true, nil
	}
	switch strings.Join(args, " ") {
	case "service verify":
		b, err := macDirectory(root, "")
		if err == nil {
			fmt.Fprintln(out, b.hash)
		}
		return true, err
	case "service status":
		return true, m.status(out)
	case "service run":
		if root != m.root || os.Getppid() != 1 {
			return true, errMacSession
		}
		if err = m.prepare(); err == nil {
			err = m.run(ctx, serve)
		}
		return true, err
	}
	addr, open, err := m.command(ctx, root, args, os.Stdin, out)
	if addr != "" && err == nil {
		fmt.Fprintln(out, "DeckLab:", addr)
		if open && exec.CommandContext(ctx, "/usr/bin/open", addr).Run() != nil {
			fmt.Fprintln(out, "请在浏览器打开上方地址。")
		}
	}
	return true, err
}

func (m *macStation) status(out io.Writer) error {
	state, err := m.load()
	if err != nil {
		return err
	}
	result := object{"installed": state.Current.Hash != "", "running": false}
	if state.Current.Hash != "" {
		result["login_item"] = m.checkAgent() == nil
		result["version"] = state.Current.Version
		result["manifest_sha256"] = state.Current.Hash
		if state.Previous.Hash != "" {
			result["previous_version"], result["previous_manifest_sha256"] = state.Previous.Version, state.Previous.Hash
		}
		if state.Pending.Hash != "" {
			result["pending_version"] = state.Pending.Version
		}
		if instance, err := m.live(state.Current.Hash); err != nil {
			result["running"] = nil
		} else if instance != nil {
			result["running"], result["url"] = true, instance["url"]
		}
		maps.Copy(result, New(m.root, m.base, "").Receipt(true))
	}
	return json.NewEncoder(out).Encode(result)
}

func confirmMac(input io.Reader, out io.Writer, text string) bool {
	fmt.Fprintln(out, text)
	fmt.Fprint(out, "继续？[y/N] ")
	line, err := bufio.NewReader(io.LimitReader(input, 256)).ReadString('\n')
	return err == nil && strings.EqualFold(strings.TrimSpace(line), "y")
}

func (m *macStation) command(ctx context.Context, root string, args []string, input io.Reader, out io.Writer) (addr string, open bool, err error) {
	if err = m.prepare(); err != nil {
		return
	}
	lock, err := m.lock()
	if err != nil {
		return
	}
	defer lock.Close()
	state, err := m.load()
	if err != nil {
		return
	}
	if state.Current.Hash == "" && args[0] != "install" {
		return "", false, errors.New("未安装后台工位。请先从完整包打开 Install-DeckLab.command")
	}
	if state.Pending.Hash != "" && !(args[0] == "service" && len(args) > 1 && args[1] == "start") {
		return "", false, errMacPending
	}
	stage := func(src, sha string) error {
		return m.stage(ctx, src, sha, func(next macBundle) (bool, error) {
			var keep bool
			keep, addr, err = m.apply(ctx, state, next, nil)
			return keep, err
		})
	}
	switch strings.Join(args, " ") {
	case "install", "install --open", "install --confirm", "install --open --confirm":
		if args[len(args)-1] == "--confirm" && !confirmMac(input, out, "安装或更新 ~/Applications/DeckLab Station。工位将在当前账号登录时自动启动，保留已有数据。") {
			return "", false, nil
		}
		err = stage(root, "")
		open = len(args) > 1 && args[1] == "--open"
	case "service start", "service start --open":
		hash := state.Current.Hash
		if state.Pending.Hash != "" {
			hash = state.Pending.Hash
		}
		addr, err = m.start(ctx, hash)
		open = len(args) == 3
	case "service stop":
		err = m.cutover(ctx, state, nil, func() error { return nil })
		if err == nil {
			fmt.Fprintln(out, "DeckLab 已停止。下次登录或手动启动时恢复。")
		}
	case "uninstall --yes", "uninstall --confirm":
		if args[1] == "--confirm" && !confirmMac(input, out, "移除 DeckLab 后台工位、登录项和程序回退副本。保留账号、配置、镜像与日志。") {
			return "", false, nil
		}
		err = m.uninstall(ctx, state)
		if err == nil {
			fmt.Fprintln(out, "已卸载。数据仍在 ~/Library/Application Support/DeckLab。")
		}
	case "update":
		check, err := New(m.root, m.base, "").Check(ctx, false)
		if err != nil {
			return "", false, err
		}
		return "", false, json.NewEncoder(out).Encode(check)
	default:
		switch {
		case args[0] == "rollback" && (len(args) == 2 && args[1] == "--confirm" || len(args) == 3 && args[1] == "--to"):
			if state.Previous.Hash == "" {
				return "", false, errors.New("没有可回退的上一个安装包")
			}
			if args[1] == "--to" && args[2] != state.Previous.Hash {
				return "", false, errMacConflict
			}
			if args[1] == "--confirm" && !confirmMac(input, out, fmt.Sprintf("将工位程序由 %s 回退至 %s。配置、数据库和日志保持现状。", state.Current.Version, state.Previous.Version)) {
				return "", false, nil
			}
			prev, err := m.inspect(state.Previous)
			if err == nil {
				err = m.verify(ctx, prev)
			}
			if err != nil {
				return "", false, err
			}
			_, addr, err = m.apply(ctx, state, prev, nil)
			return addr, false, err
		case args[0] == "update" && len(args) == 5 && args[1] == "--hermes-image" && args[3] == "--sha256":
			svc := New(m.root, m.base, "")
			if svc.setupErr != nil && svc.setupErr != errOfflineMac {
				return "", false, svc.setupErr
			}
			err = svc.cli(ctx, args[1:], out)
		case args[0] == "update" && len(args) == 5 && args[1] == "--archive" && args[3] == "--sha256" && digestPattern.MatchString(strings.ToLower(args[4])):
			err = stage(args[2], strings.ToLower(args[4]))
		case args[0] == "update" && (len(args) == 2 || len(args) == 3 && args[1] == "--prepare"):
			req := request{version: args[len(args)-1], prepare: len(args) == 3}
			svc := New(m.root, m.base, "")
			if !stationrelease.Newer(req.version, svc.Version) {
				return "", false, errVersion
			}
			if svc.setupErr != nil {
				return "", false, svc.setupErr
			}
			if err = svc.record(req, req.initial(), nil); err == nil {
				addr, err = m.online(ctx, svc, state, req, nil)
			}
			if req.prepare && err == nil {
				fmt.Fprintln(out, "已准备更新。工位空闲后可运行 decklab update", req.version)
			}
		default:
			err = errors.New(macHelp)
		}
	}
	return
}

func (m *macStation) uninstall(ctx context.Context, state macState) error {
	if m.checkAgent() != nil {
		return errMacConflict
	}
	for _, ref := range []macCopy{state.Current, state.Previous} {
		if ref.Hash != "" {
			if _, err := m.inspect(ref); err != nil {
				return err
			}
		}
	}
	return m.cutover(ctx, state, nil, func() error {
		if state.Previous.Hash != "" {
			if err := m.discard(state.Previous); err != nil {
				return err
			}
			state.Previous = macCopy{}
			if err := m.save(state); err != nil {
				return err
			}
		}
		if m.checkAgent() != nil {
			return errMacConflict
		}
		if err := m.discard(state.Current); err != nil {
			return err
		}
		if err := os.Remove(m.plist); err != nil {
			return err
		}
		svc := New(m.root, m.base, "")
		svc.prunePrepared(nil)
		_ = os.Remove(svc.statusPath)
		return os.Remove(m.statePath())
	})
}
