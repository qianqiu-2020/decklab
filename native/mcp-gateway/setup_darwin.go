//go:build decklab_registry_slice

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"

	"decklab/mcp-gateway/internal/desktopentry"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationram"
	"decklab/mcp-gateway/internal/stationupdate"
)

// Keep crash observations with this user's station, never in a shared
// temporary directory or in a location from an inherited service environment.
func collectorCheckpoint(base string) string {
	if !filepath.IsAbs(base) || os.MkdirAll(base, 0700) != nil {
		return ""
	}
	fi, err := os.Lstat(base)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0022 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return ""
	}
	return filepath.Join(base, "collector-observed.json")
}

const macUsage = `DeckLab · Apple 芯片 Mac（详见同目录 README.md）
在解压目录运行，按 Control-C 停止。预览包仅支持前台运行。
  ./decklab demo --port 0            体验模拟设备
  ./decklab start --open             临时启动前台工位并打开网页
  ./decklabctl --help                查看工位操作命令

后台安装（仅完整包）。请先等任务结束并停止前台工位。
  ./decklab install --open --confirm 从解压目录安装，登录 Mac 图形桌面后自动启动

已安装时，请进入 ~/Applications/DeckLab Station 目录。
  ./decklab service start --open     打开后台工位
  ./decklab service status           查看运行状态`

func init() {
	platformCommand = func(args []string, out io.Writer) (bool, error) {
		if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
			_, err := fmt.Fprintln(out, macUsage)
			return true, err
		}
		switch args[0] {
		case "station-child":
			if len(args) != 2 {
				return true, errMacWorker
			}
			os.Exit(macWorkerMain(args[1]))
			return true, nil
		case "prepare-ramboot":
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			return true, stationram.Run(ctx, args[1:], out)
		case "start", "install", "uninstall", "service", "update", "rollback":
			exe, err := os.Executable()
			if err != nil {
				return true, err
			}
			base, err := stationpath.UserData()
			if err != nil {
				return true, err
			}
			syscall.Umask(0077)
			root := filepath.Dir(exe)
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			handled, err := stationupdate.MacCommand(ctx, root, base, args, out, func(work context.Context, ready func(string, string)) error {
				return serveMacStation(work, root, base, nil, true, ready)
			})
			if handled {
				return true, err
			}
		}
		if args[0] != "start" {
			return false, nil
		}
		err := startMac(args[1:], out)
		if errors.Is(err, stationowner.ErrBusy) {
			return true, errors.New(`工位目录正在使用，请勿重复启动。
前台运行时，请打开原终端显示的网址。
使用后台工位时，请在访达中前往 ~/Applications/DeckLab Station，双击其中的 Start-DeckLab.command。`)
		}
		return true, err
	}
}

func startMac(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("start", flag.ContinueOnError)
	base := flags.String("base", os.Getenv("DECKLAB_BASE"), "station data directory (default ~/Library/Application Support/DeckLab)")
	open := flags.Bool("open", false, "open the local workbench in the default browser")
	port := flags.Int("port", 8898, "Web port (0 selects a free port unless a port was saved in Settings)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *port < 0 || *port > 65535 {
		return errors.New("invalid start options")
	}
	if *base == "" {
		dir, err := stationpath.UserData()
		if err != nil {
			return err
		}
		*base = dir
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	var webArgs []string
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "port" {
			webArgs = append(webArgs, "--port", f.Value.String())
		}
	})
	syscall.Umask(0077)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return serveMacStation(ctx, filepath.Dir(exe), *base, webArgs, false, func(url, _ string) {
		fmt.Fprintf(out, "DeckLab: %s  (Ctrl+C to stop)\n", url)
		if *open {
			*open = false
			if err := exec.CommandContext(ctx, "/usr/bin/open", desktopentry.URL(url)).Run(); err != nil {
				fmt.Fprintln(os.Stderr, "Open the above address in your browser.")
			}
		}
	})
}
