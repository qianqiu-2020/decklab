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
	"path/filepath"
	"strings"

	"decklab/mcp-gateway/internal/desktopentry"
	"decklab/mcp-gateway/internal/stationadmin"
	"decklab/mcp-gateway/internal/stationrelease"
)

const macCheckDeparture = "上次退出中心未确认，请先核对原登记。要保留工位，请打开 ~/Applications/DeckLab Station/Start-DeckLab.command 或从原完整包运行 ./decklab service start。只卸载本机程序时，请打开 Uninstall-DeckLab.command"

const macInstalledCommand = `"$HOME/Applications/DeckLab Station/decklab"`

const macHelp = `安装请打开同渠道 DMG 中的 Install DeckLab。管理已安装的工位时，请先进入 ~/Applications/DeckLab Station 目录。
./decklab install [--open] [--confirm]
./decklab service start [--open] | stop | status | verify
./decklab service check-https [--install-missing]
./decklab update [VERSION | --prepare VERSION | --archive FILE --sha256 DIGEST]
./decklab update --hermes-image FILE --sha256 DIGEST
./decklab rollback --confirm | --to PREVIOUS_MANIFEST_SHA256
./decklab uninstall --confirm | --yes [--leave-center]

安装到当前账号并在登录 Mac 图形桌面时启动。只有 SSH 会话时，请在解压目录前台运行 ./decklab start。
停止后可手动启动，下次登录桌面时也会启动。
卸载保留工位数据和原登记。仅在需要退出自动登记时选择 --leave-center。
离线更新请先从原渠道取得 DMG 和 SHA-256。--archive 也支持旧版 ZIP。
使用 DMG 更新时也会更新已安装的菜单栏应用。有配套备份时，回退会一起恢复菜单栏应用。设置、数据库和日志保持现状。`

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
		options := args[1:]
		if len(options) > 0 && options[0] == "--open" { // Start-DeckLab.command
			options = options[1:]
		}
		if len(options) == 1 && (options[0] == "--help" || options[0] == "-h") {
			return false, nil
		}
		if root != m.root {
			installed, e := os.Lstat(m.root)
			actual, err := os.Stat(root)
			if e != nil || !installed.IsDir() || err != nil || !os.SameFile(installed, actual) {
				return false, nil
			}
			root = m.root
		}
		// A foreground process with a custom base would hold none of the
		// locks protecting this program directory from replacement or removal.
		if len(options) != 0 {
			return true, errors.New("安装目录中请使用 ./decklab start --open 启动后台工位。要指定 --base 或 --port，请从独立解压目录前台启动")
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
		if open && exec.CommandContext(ctx, "/usr/bin/open", desktopentry.URL(addr)).Run() != nil {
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
	result := object{"installed": state.Current.Hash != "" && state.Operation != "install", "running": false}
	if state.Operation != "" {
		result["pending_operation"] = state.Operation
	}
	if state.Current.Hash != "" {
		result["login_item"] = m.checkAgent() == nil
		result["version"] = state.Current.Version
		result["manifest_sha256"] = state.Current.Hash
		if status := m.caStatus(state.Current.Hash); status != "" {
			result["https_root_ca"] = status
		}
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
			return "", false, errors.New("预览包仅支持前台运行。需要后台安装时，请打开 Apple 芯片版 DMG 中的 Install DeckLab")
		case "macos-complete":
			switch record["titanx_worker"] {
			case true:
				edition = "内部完整包（含团队用例和 TitanX 配套工具）\n"
				if _, err := os.Lstat(filepath.Join(root, macCAFile)); err == nil {
					edition += "将检查组织的 HTTPS 根证书，缺少时会请求加入当前用户的登录钥匙串。\n"
				}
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
		return "", false, errors.New("未安装后台工位。请先打开 DMG 中的 Install DeckLab")
	}
	var source macBundle
	if state.Operation != "" {
		start := command == "service start" || command == "service start --open"
		remove := command == "uninstall --yes" || command == "uninstall --confirm" || command == "uninstall --resume"
		switch {
		case state.Operation == "install" && args[0] != "install":
			return "", false, errors.New("上次安装未完成。请重新打开原 DMG 中的 Install DeckLab 继续安装")
		case state.Operation == "uninstall" && !remove:
			return "", false, errors.New("上次卸载未完成。请打开原 DMG 中的 Install DeckLab 继续卸载，仅继续本机清理，不会再次请求退出中心")
		case state.Operation == "leave-center" && !start && !remove:
			return "", false, errors.New(macCheckDeparture)
		}
		source, err = macDirectory(root, "")
		if err != nil || source.hash != state.Current.Hash || source.version != state.Current.Version {
			return "", false, errMacConflict
		}
		if held, e := m.running(); e != nil || held {
			return "", false, errMacRunning
		}
		if state.Operation == "leave-center" {
			fmt.Fprintln(out, macCheckDeparture)
			if start {
				if _, _, err = m.localFiles(state); err != nil {
					return
				}
				err = m.cutover(ctx, state, nil, nil, func() error {
					state.Operation = ""
					return m.save(state)
				})
				if err != nil {
					return
				}
			}
		}
	} else if state.Pending.Hash != "" && !(args[0] == "service" && len(args) > 1 && args[1] == "start") {
		return "", false, errMacPending
	}
	var installing string
	stage := func(src, sha string) error {
		return m.stage(ctx, src, sha, command == "install --with-menu", func(next macBundle) (bool, error) {
			if command == "install --with-menu" && next.hash == state.Current.Hash {
				return false, errMacConflict
			}
			installing = next.hash
			var keep bool
			keep, addr, err = m.apply(ctx, state, next, nil, sha == "")
			return keep, err
		})
	}
	switch command {
	case "install", "install --open", "install --confirm", "install --open --confirm", "install --with-menu":
		if command == "install --with-menu" && (len(args) != 2 || state.Current.Hash == "" || state.Operation != "") {
			return "", false, errMacConflict
		}
		if state.Operation == "install" {
			// Reuse the verified staging slot; a second full copy may not fit.
			installing = source.hash
			if err = m.verify(ctx, source); err == nil {
				_, addr, err = m.apply(ctx, state, source, nil, false)
			}
		} else {
			err = stage(root, "")
		}
		// A new install or an explicit repair has no pending swap. Upgrades
		// belong to the new login item even if an older gateway launched it.
		if err == nil && addr != "" && (state.Current.Hash == "" || installing == state.Current.Hash) {
			switch m.checkInstalledCA(ctx, installing) {
			case "unconfirmed", "untrusted":
				fmt.Fprintln(out, "未确认组织 HTTPS 根证书。可先使用本机地址，稍后从 DeckLab 菜单栏选择「重试 HTTPS 证书…」。")
			}
		}
		open = len(args) > 1 && args[1] == "--open"
	case "service check-https", "service check-https --install-missing":
		if root != m.root || len(args) != len(strings.Fields(command)) {
			return "", false, errMacConflict
		}
		result, pin := m.inspectCA(ctx, state.Current.Hash, len(args) == 3)
		err = json.NewEncoder(out).Encode(object{"manifest_sha256": state.Current.Hash, "state": result, "repair_sha256": pin})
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
	case "uninstall --resume":
		// Only resume the matching removal journal verified above. If another
		// window already finished, never start a new uninstall in its place.
		if len(args) != 2 || state.Operation != "uninstall" {
			return "", false, errMacConflict
		}
		err = m.uninstall(ctx, state, false, false, input, out)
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
				if !confirmMac(ctx, input, out, fmt.Sprintf("将工位程序由 %s 回退至 %s。有配套备份时一并恢复已安装的菜单栏应用。配置、数据库和日志保持现状。", from, to)) {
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
			_, addr, err = m.apply(ctx, state, prev, nil, false)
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
	if _, _, err := m.localFiles(state); err != nil {
		return err
	}
	var leave func() (bool, error)
	if state.Operation != "" {
		if confirm && !confirmMac(ctx, input, out, "继续上次卸载，仅移除本机程序、登录项和回退副本。保留工位数据，不会再次请求退出中心。") {
			return ctx.Err()
		}
	} else if confirm || release {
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
			// Persist the local intent before the one external request. An
			// interruption here must never turn into another center request.
			leaving := state
			leaving.Operation = "leave-center"
			if err := m.save(leaving); err != nil {
				return err
			}
			released, err := leave()
			if err != nil {
				return errors.Join(fmt.Errorf("未确认退出中心，已保留程序和数据。请核对原登记。%w", err), m.save(state))
			}
			if released {
				fmt.Fprintln(out, "已退出中心并释放域名。")
			} else {
				fmt.Fprintln(out, "已退出中心，域名尚未确认即时释放。无需重复退出。")
			}
		}
		return m.removeFiles(state)
	})
	if err == nil {
		fmt.Fprintln(out, "已卸载。数据仍在 ~/Library/Application Support/DeckLab。")
	}
	return err
}
