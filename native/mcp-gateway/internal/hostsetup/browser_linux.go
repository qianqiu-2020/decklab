package hostsetup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/desktopentry"
)

const browserDir = "/run/decklab-web"

func browserHost(bind string) string {
	switch bind {
	case "localhost", "127.0.0.1", "0.0.0.0":
		return "127.0.0.1"
	case "::", "::1":
		return "::1"
	}
	return ""
}

// PublishBrowser is called by the packaged HTTP listener after startup.
// Avoid passing credentials to the GUI user, requiring access to the web
// settings, or assuming that the default port still belongs to DeckLab.
func PublishBrowser(bind string, port int) func() {
	if os.Getenv("RUNTIME_DIRECTORY") != browserDir || browserHost(bind) == "" {
		return func() {}
	}
	remove, err := publishBrowser(browserDir, bind, port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "DeckLab: local desktop launcher unavailable:", err)
		return func() {}
	}
	return remove
}

func publishBrowser(dir, bind string, port int) (remove func(), err error) {
	host := browserHost(bind)
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if host == "" || port < 1 || port > 65535 || !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errConfig
	}
	file, err := os.CreateTemp(dir, ".listener-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		if remove == nil {
			file.Close()
			os.Remove(file.Name())
		}
	}()
	if _, err = fmt.Fprintf(file, "%s:%d\n", urlHost(host), port); err != nil {
		return nil, err
	}
	if err = file.Chmod(0644); err != nil {
		return nil, err
	}
	// A stopped or crashed Web must leave no usable hint, including during
	// the interval before systemd cleans up the runtime directory.
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, err
	}
	written, err := file.Stat()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "listener")
	if err = os.Rename(file.Name(), path); err != nil {
		return nil, err
	}
	return func() {
		defer file.Close()
		if now, e := os.Lstat(path); e == nil && os.SameFile(written, now) {
			_ = os.Remove(path)
		}
	}, nil
}

func localListener(dir string) (string, os.FileInfo, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return "", nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return "", nil, errConfig
	}
	f, err := os.OpenFile(filepath.Join(dir, "listener"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	file, err := f.Stat()
	if err != nil || !file.Mode().IsRegular() || file.Mode().Perm()&0022 != 0 || file.Sys().(*syscall.Stat_t).Uid != info.Sys().(*syscall.Stat_t).Uid {
		return "", nil, errConfig
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		return "", nil, errUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(raw) > 32 {
		return "", nil, errConfig
	}
	addr, err := netip.ParseAddrPort(strings.TrimSuffix(string(raw), "\n"))
	if err != nil || addr.Port() == 0 || addr.String()+"\n" != string(raw) || !addr.Addr().IsLoopback() || browserHost(addr.Addr().String()) == "" {
		return "", nil, errConfig
	}
	return "http://" + addr.String() + "/", file, nil
}

// Check the station's normal unauthenticated response. A stale file, a
// redirect or an unrelated HTTP listener must never open a browser.
func browserTarget(ctx context.Context, dir string) (string, bool, error) {
	url, before, err := localListener(dir)
	if err != nil {
		return "", false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"api/access", nil)
	if err != nil {
		return "", false, errConfig
	}
	response, err := localClient().Do(req)
	if err != nil {
		return "", false, errUnavailable
	}
	defer response.Body.Close()
	var result struct {
		Code string `json:"code"`
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 2049))
	if err != nil || len(raw) > 2048 || json.Unmarshal(raw, &result) != nil {
		return "", false, errConfig
	}
	setup := response.StatusCode == http.StatusPreconditionRequired && result.Code == "setup-required"
	if !setup && !(response.StatusCode == http.StatusUnauthorized && result.Code == "unauthorized") {
		return "", false, errConfig
	}
	current, after, err := localListener(dir)
	if err != nil || current != url || !os.SameFile(before, after) {
		return "", false, errUnavailable
	}
	return url, setup, nil
}

func waitForBrowser(ctx context.Context, dir string, setupOnly bool) (string, error) {
	for {
		url, setup, err := browserTarget(ctx, dir)
		if err == nil {
			if setup {
				return url + "setup", nil
			}
			if setupOnly {
				return "", nil
			}
			return url, nil
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errUnavailable) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", errUnavailable
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func browserText(zh, en string) string {
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if lang := os.Getenv(name); lang != "" {
			if strings.HasPrefix(lang, "zh") {
				return zh
			}
			break
		}
	}
	return en
}

func launchBrowser(url string) error {
	if _, err := os.Stat("/usr/bin/xdg-open"); err == nil {
		return exec.Command("/usr/bin/xdg-open", url).Run()
	}
	return exec.Command("/usr/bin/gio", "open", url).Run()
}

func localDesktop(uid int) bool {
	if uid == 0 || os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" || os.Getenv("SSH_CLIENT") != "" {
		return false
	}
	return strings.HasPrefix(os.Getenv("DISPLAY"), ":") || os.Getenv("WAYLAND_DISPLAY") != ""
}

func openLocal(ctx context.Context, dir string, setupOnly bool, out io.Writer, launch func(string) error) error {
	url, err := waitForBrowser(ctx, dir, setupOnly)
	if err != nil {
		return errors.New(browserText("无法确认本机 DeckLab 网页地址。请用 systemctl status decklab 检查服务，并确认启用了本机监听。",
			"Cannot find the local DeckLab workbench. Check systemctl status decklab and the local listener settings."))
	}
	if url == "" {
		return nil
	}
	fmt.Fprintln(out, url)
	if launch != nil && launch(desktopentry.URL(url)) != nil {
		return errors.New(browserText("请在本机浏览器中打开 ", "Open this address in a browser on this computer: ") + url)
	}
	return nil
}

func Open(args []string, out io.Writer) error {
	var launch func(string) error
	if localDesktop(os.Geteuid()) {
		launch = launchBrowser
	}
	return openCommand(args, browserDir, out, launch)
}

func openCommand(args []string, dir string, out io.Writer, launch func(string) error) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(out, browserText("decklab-open 在浏览器中打开本机 DeckLab。使用 --print-url 或没有本机图形会话时只显示地址。",
			"decklab-open opens the local DeckLab workbench. With --print-url or without a local desktop it only prints the address."))
		return nil
	}
	setupOnly := len(args) == 1 && args[0] == "--setup-only"
	if len(args) == 1 && args[0] == "--print-url" {
		launch = nil
	} else if len(args) > 0 && !setupOnly {
		return errors.New("usage: decklab-open [--print-url]")
	}
	timeout := 3 * time.Second
	if setupOnly {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err := openLocal(ctx, dir, setupOnly, out, launch)
	if err != nil && launch != nil {
		notice, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = exec.CommandContext(notice, "/usr/bin/notify-send", "DeckLab", err.Error()).Run()
	}
	return err
}
