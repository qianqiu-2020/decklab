//go:build decklab_registry_slice

package stationadmin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"decklab/mcp-gateway/internal/hostsetup"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationsettings"
	"golang.org/x/term"
)

var errPasswordSettings = errors.New("无法读取工位设置，请核对启动目录及配置文件权限")
var errPasswordOwner = errors.New("请使用运行 DeckLab 的系统账户重置密码。Ubuntu 请使用 sudo -u decklab")
var errPasswordBusy = errors.New("工位 Web 服务或其他维护操作正在运行，请先正常停止再重试")

// The installed wrappers pass only options. Never read a secret from a flag,
// pipe, or redirected file, or mix prompts with the JSON receipt on stdout.
func terminalPassword(ctx context.Context, prompt string) ([]byte, error) {
	fd := int(os.Stdin.Fd())
	original, err := term.GetState(fd)
	if err != nil {
		return nil, errors.New("请在本机交互式终端输入新密码，不支持管道或文件重定向")
	}
	fmt.Fprint(os.Stderr, prompt)
	defer fmt.Fprintln(os.Stderr)
	type input struct {
		value []byte
		err   error
	}
	done := make(chan input, 1)
	go func() {
		value, err := term.ReadPassword(fd)
		done <- input{value, err}
	}()
	select {
	case <-ctx.Done():
		// A terminal read may still be blocked when Ctrl+C arrives.
		_ = term.Restore(fd, original)
		return nil, ctx.Err()
	case result := <-done:
		return result.value, result.err
	}
}

type passwordPrompt func(context.Context, string) ([]byte, error)

// Web settings always live in the launch directory. The Windows supervisor
// lock follows the runtime BASE, which can point at a different directory.
func lockPasswordReset(base string, settings *stationconfig.Snapshot) (*stationowner.Lock, error) {
	if runtime.GOOS != "windows" {
		return stationowner.AcquireWeb(base)
	}
	if configured, ok := stationconfig.ObjectAt(settings.Saved, "environment")["BASE"].(string); ok {
		base = configured
	}
	if info, err := os.Stat(base); !filepath.IsAbs(base) || err != nil || !info.IsDir() {
		return nil, errPasswordSettings
	}
	return stationowner.Acquire(filepath.Join(base, ".station"))
}

func (c command) resetPassword(ctx context.Context, prompt passwordPrompt) (object, error) {
	var err error
	var defaults map[string]string
	if c.base == "" {
		c.base, err = launchBase()
		if err != nil {
			return nil, errPasswordSettings
		}
		defaults, err = hostsetup.PasswordDefaults(c.base)
		if err != nil {
			return nil, errPasswordSettings
		}
		if configured := defaults["BASE"]; configured != "" {
			c.base = configured
		}
	}
	return c.replacePassword(ctx, prompt, defaults)
}

func (c command) replacePassword(ctx context.Context, prompt passwordPrompt, defaults map[string]string) (object, error) {
	base, err := filepath.Abs(c.base)
	if err != nil {
		return nil, errPasswordSettings
	}
	path := stationconfig.Path(base)
	ownerPath := path
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		ownerPath = base
	}
	if !stationowner.OwnsSettings(ownerPath) {
		if runtime.GOOS == "darwin" {
			return nil, errors.New("请核对 --base 启动目录，并使用运行 DeckLab 的原 macOS 账户重置密码")
		}
		return nil, errPasswordOwner
	}
	current, err := stationconfig.Load(path)
	if err != nil {
		return nil, errPasswordSettings
	}
	// Saved fields, including explicitly empty values, take precedence over
	// launch defaults. Never copy a service credential into the environment.
	old := current.Get("AUTH_TOKEN")
	saved := stationconfig.ObjectAt(current.Saved, "environment")
	if _, ok := saved["AUTH_TOKEN"]; !ok && old == "" {
		old = defaults["AUTH_TOKEN"]
	}
	if old == "" {
		return nil, errors.New("未找到已设置的管理员密码，请核对 --base 启动目录。新工位请在本机完成首次设置")
	}
	if !c.apply {
		return object{"applied": false, "message": "请先停止工位 Web 服务，再使用 reset-password --apply 在本机终端重置管理员密码。"}, nil
	}
	lock, err := lockPasswordReset(base, current)
	if errors.Is(err, stationowner.ErrBusy) {
		return nil, errPasswordBusy
	}
	if err != nil {
		return nil, errPasswordSettings
	}
	defer lock.Close()

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	first, err := prompt(ctx, "新管理员密码（12–256 个字符，输入不显示）：")
	defer clear(first)
	if err != nil {
		return nil, err
	}
	if !stationsettings.ValidAdminPassword(string(first)) {
		return nil, errors.New("新密码须为 12–256 个字符，不能全为空白或包含控制字符")
	}
	second, err := prompt(ctx, "再次输入新管理员密码：")
	defer clear(second)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(first, second) {
		return nil, errors.New("两次输入的密码不一致，未更改密码")
	}
	if string(first) == old {
		return nil, errors.New("请使用与当前密码不同的新密码")
	}
	agents := stationconfig.ObjectAt(current.Documents, "agent_tokens")
	if _, ok := saved["AGENT_TOKENS_FILE"]; !ok && agents == nil && defaults["AGENT_TOKENS_FILE"] != "" {
		// Validate service-only token files without persisting their paths.
		view := stationconfig.Clone(current.Saved)
		stationconfig.ObjectAt(view, "environment")["AGENT_TOKENS_FILE"] = defaults["AGENT_TOKENS_FILE"]
		proposed, err := stationconfig.Proposed(view)
		if err != nil {
			return nil, errPasswordSettings
		}
		agents = stationconfig.ObjectAt(proposed.Documents, "agent_tokens")
	}
	if _, err = stationsettings.AgentTokens(agents, string(first)); err != nil {
		return nil, errors.New("请检查 Agent 令牌配置，新密码不能与令牌相同")
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	// Never hold the settings lock during interactive input. Reject an edit
	// made while prompting, including changes to external documents.
	tx, err := stationconfig.Begin(path, current.Revision)
	if err != nil {
		return nil, errors.New("配置已更改或被占用，请核对后重试")
	}
	defer tx.Close()
	record := stationconfig.Clone(tx.Saved)
	stationconfig.ObjectAt(record, "environment")["AUTH_TOKEN"] = string(first)
	if err = tx.Commit(record, ctx.Err); err != nil {
		return nil, errors.New("未能保存新密码，请检查配置与文件权限")
	}
	return object{"applied": true, "message": "已重置管理员密码。请启动 DeckLab，用新密码重新登录。"}, nil
}
