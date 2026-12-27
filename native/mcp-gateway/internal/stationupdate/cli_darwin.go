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

	"decklab/mcp-gateway/internal/stationadmin"
	"decklab/mcp-gateway/internal/stationrelease"
)

const macInstalledCommand = `"$HOME/Applications/DeckLab Station/decklab"`

const macHelp = `在解压目录安装。管理已安装的工位时，请先进入 ~/Applications/DeckLab Station 目录。
./decklab install [--open] [--confirm]
./decklab service start [--open] | stop | status | verify
./decklab update [VERSION | --prepare VERSION | --archive FILE --sha256 DIGEST]
./decklab update --hermes-image FILE --sha256 DIGEST
./decklab rollback --confirm | --to PREVIOUS_MANIFEST_SHA256
./decklab uninstall --confirm | --yes [--leave-center]

安装到当前账号并在登录 Mac 图形桌面时启动。只有 SSH 会话时，请在解压目录前台运行 ./decklab start。
停止后可手动启动，下次登录桌面时也会启动。
卸载保留工位数据和原登记。仅在需要退出自动登记时选择 --leave-center。
离线更新请先从原渠道取得 ZIP 和 SHA-256。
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
			result["pending_version"], result["pending_manifest_sha256"] = state.Pending.Version, state.Pending.Hash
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

func confirmMac(ctx context.Context, input io.Reader, out io.Writer, text string) bool {
	fmt.Fprintln(out, text)
	fmt.Fprint(out, "继续？[y/N] ")
	return macAnswer(ctx, input) == "y"
}

func macAnswer(ctx context.Context, input io.Reader) string {
	// Ctrl+C cancels the CLI context. A terminal waiting for a line can
	// otherwise leave the operation lock held until the next keystroke.
	answer := make(chan string, 1)
	go func() {
		line, err := bufio.NewReader(io.LimitReader(input, 256)).ReadString('\n')
		if err != nil {
			line = ""
		}
		answer <- strings.ToLower(strings.TrimSpace(line))
	}()
	select {
	case <-ctx.Done():
		return ""
	case choice := <-answer:
		if ctx.Err() != nil {
			return ""
		}
		return choice
	}
}

func (m *macStation) command(ctx context.Context, root string, args []string, input io.Reader, out io.Writer) (addr string, open bool, err error) {
	command := strings.Join(args, " ")
	if args[0] == "install" {
		// Describe the selected bundle before creating any directories. Staging
		// still verifies its manifest, components and channel after confirmation.
		record := installationRecord(root)
		var edition string
		switch record["profile"] {
		case "macos-preview", "macos-usb-preview":
			return "", false, errors.New("预览包仅支持前台运行。需要后台安装时，请另行解压 Apple 芯片完整包，打开其中的 Install-DeckLab.command")
		case "macos-complete":
			switch record["titanx_worker"] {
			case true:
				edition = "内部完整包（含团队用例和 TitanX 配套工具）\n"
			case false:
				edition = "社区完整包（不含团队用例和 TitanX 配套工具）\n"
			}
		}
		if (command == "install --open --confirm" || command == "install --confirm") &&
			!confirmMac(ctx, input, out, edition+"安装或更新 ~/Applications/DeckLab Station，当前账号登录 Mac 图形桌面时自动启动。仅沿用 ~/Library/Application Support/DeckLab 的数据和已保存设置。使用自定义目录时，请取消并按原命令前台启动。") {
			return "", false, ctx.Err()
		}
	}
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
		if command == "service stop" {
			return "", false, errors.New("未安装后台工位。要停止前台工位，请回到原启动终端按 Control-C")
		}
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
	switch command {
	case "install", "install --open", "install --confirm", "install --open --confirm":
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
		err = m.cutover(ctx, state, nil, nil, func() error { return nil })
		if err == nil {
			fmt.Fprintln(out, "DeckLab 已停止。下次登录或手动启动时恢复。")
		}
	case "uninstall --yes", "uninstall --confirm", "uninstall --yes --leave-center":
		if len(args) != strings.Count(command, " ")+1 {
			return "", false, errors.New(macHelp)
		}
		err = m.uninstall(ctx, state, args[1] == "--confirm", len(args) == 3, input, out)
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
			if args[1] == "--confirm" {
				from, to := state.Current.Version, state.Previous.Version
				if from == to {
					from += "（清单 " + state.Current.Hash[:12] + "）"
					to += "（清单 " + state.Previous.Hash[:12] + "）"
				}
				if !confirmMac(ctx, input, out, fmt.Sprintf("将工位程序由 %s 回退至 %s。配置、数据库和日志保持现状。", from, to)) {
					return "", false, ctx.Err()
				}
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
				fmt.Fprintf(out, "已准备更新。工位空闲后可运行以下命令。\n%s update %s\n", macInstalledCommand, req.version)
			}
		default:
			err = errors.New(macHelp)
		}
	}
	return
}

func (m *macStation) uninstall(ctx context.Context, state macState, confirm, release bool, input io.Reader, out io.Writer) error {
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
	var leave func() (bool, error)
	if confirm || release {
		name, apply := stationadmin.MacDeparture(ctx, m.base, m.root)
		if confirm {
			fmt.Fprintln(out, "移除 DeckLab 后台工位、登录项和程序回退副本。保留账号、配置、镜像与日志。")
			if apply != nil {
				fmt.Fprintf(out, "输入 y 卸载并保留登记，输入 leave 退出中心工位「%s」并卸载，回车取消。 ", name)
			} else {
				fmt.Fprint(out, "继续？[y/N] ")
			}
			choice := macAnswer(ctx, input)
			release = choice == "leave"
			if !release && choice != "y" {
				return ctx.Err()
			}
		}
		if release {
			if apply == nil {
				return errors.New("未核实本机自动登记，未卸载")
			}
			leave = apply
		}
	}
	err := m.cutover(ctx, state, nil, nil, func() error {
		if leave != nil {
			if m.checkAgent() != nil {
				return errMacConflict
			}
			if _, err := m.inspect(state.Current); err != nil {
				return err
			}
			released, err := leave()
			if err != nil {
				return fmt.Errorf("未确认退出中心，已保留程序和数据。请核对原登记。%w", err)
			}
			if released {
				fmt.Fprintln(out, "已退出中心并释放域名。")
			} else {
				fmt.Fprintln(out, "已退出中心，域名尚未确认即时释放。无需重复退出。")
			}
		}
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
	if err == nil {
		fmt.Fprintln(out, "已卸载。数据仍在 ~/Library/Application Support/DeckLab。")
	}
	return err
}
