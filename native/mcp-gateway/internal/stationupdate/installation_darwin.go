package stationupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationrelease"
	"golang.org/x/sys/unix"
)

const macLabel = "io.decklab.station"

var (
	errMacConflict = errors.New("安装目录、回退副本或登录项已变化。已保留原文件，请检查安装状态")
	errMacRunning  = errors.New("当前账号已有工位运行。请回到原启动终端按 Control-C 停止前台工位，或等待后台启动完成")
	errMacSession  = errors.New("请先用当前账号登录 Mac 图形桌面，再启动后台工位。只有 SSH 会话时，可在解压目录运行 ./decklab start。已登录桌面仍无法启动时，请检查系统设置里的登录项")
	errMacPending  = errors.New("上次切换尚未确认。请先运行以下命令查看状态。\n" + macInstalledCommand + " service status")
	errMacRollback = errors.New("新版本未能启动，已恢复原程序。请核对工位运行状态")
	macSlot        = regexp.MustCompile(`^[.]decklab-[0-9]+$`)
)

type macStation struct {
	apps, root, base, dir, plist, domain string
	security                             macSecurity
	listen                               func(string, string) (net.Listener, error)
	launch                               func(context.Context, ...string) error
	verify                               func(context.Context, macBundle) error
}

func macPaths(home, base string) *macStation {
	apps := filepath.Join(home, "Applications")
	return &macStation{
		apps: apps, root: filepath.Join(apps, "DeckLab Station"), base: base, dir: filepath.Join(base, ".macos"),
		plist:    filepath.Join(home, "Library", "LaunchAgents", macLabel+".plist"),
		domain:   "gui/" + strconv.Itoa(os.Geteuid()),
		security: macSecurityCommand,
		listen:   net.Listen,
		launch: func(ctx context.Context, args ...string) error {
			ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			return exec.CommandContext(ctx, "/bin/launchctl", args...).Run()
		},
		verify: func(ctx context.Context, b macBundle) error {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			// Confirm that macOS can actually run this binary and that it
			// supports our startup contract before asking a station to stop.
			out, err := exec.CommandContext(ctx, filepath.Join(b.dir, "decklab"), "service", "verify").Output()
			if cause := ctx.Err(); cause != nil {
				if errors.Is(cause, context.DeadlineExceeded) {
					return fmt.Errorf("安装包运行验证超时，请稍后重试（%w）", cause)
				}
				return fmt.Errorf("安装包运行验证已取消（%w）", cause)
			}
			if err != nil || string(out) != b.hash+"\n" {
				return errArchive
			}
			return nil
		},
	}
}

// Only manage fixed, user-owned locations. A portable ZIP may live on a
// different volume. Stage and swap inside ~/Applications, never in that ZIP.
func (m *macStation) prepare() error {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		return errors.New("请使用当前 Mac 登录账号运行，不要使用 sudo")
	}
	home := filepath.Dir(m.apps)
	if !filepath.IsAbs(home) || m.base != filepath.Join(home, "Library", "Application Support", "DeckLab") {
		return errMacConflict
	}
	for _, dir := range []string{home, m.apps, filepath.Join(home, "Library"), filepath.Dir(m.plist), filepath.Dir(m.base), m.base, m.dir} {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if trusted(dir, true, os.Getuid()) != nil {
			return errMacConflict
		}
	}
	return nil
}

func (m *macStation) agent() []byte {
	var exe bytes.Buffer
	_ = xml.EscapeText(&exe, []byte(filepath.Join(m.root, "decklab")))
	return fmt.Appendf(nil, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array><string>%s</string><string>service</string><string>run</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>ExitTimeOut</key><integer>30</integer>
</dict>
</plist>
`, macLabel, exe.String())
}

func (m *macStation) checkAgent() error {
	raw, err := read(m.plist, 8192)
	if err != nil || trusted(m.plist, false, os.Getuid()) != nil || !bytes.Equal(raw, m.agent()) {
		return errMacConflict
	}
	return nil
}

// A journal identifies the installed tree, one previous version, and an
// optional staged replacement by manifest digest. No caller supplies a path
// to delete. Updates exchange a candidate and backup at RENAME_SWAP. For
// first install and uninstall there is just one tree, moved between Pending
// and Current. Only an explicit retry of that operation can finish the move.
type macCopy struct {
	Slot    string `json:"slot,omitempty"`
	Hash    string `json:"sha256,omitempty"`
	Version string `json:"version,omitempty"`
}
type macState struct {
	Current        macCopy `json:"current"`
	Previous       macCopy `json:"previous"`
	Pending        macCopy `json:"pending"`
	Starting       bool    `json:"starting,omitempty"`
	Operation      string  `json:"pending_operation,omitempty"`
	Menu           string  `json:"menu_sha256,omitempty"`
	MenuExecutable string  `json:"menu_executable_sha256,omitempty"`
	PreviousMenu   string  `json:"previous_menu_sha256,omitempty"`
	PendingMenu    string  `json:"pending_menu_sha256,omitempty"`
}

func (b macBundle) ref() macCopy {
	return macCopy{filepath.Base(b.dir), b.hash, b.version}
}

func (m *macStation) statePath() string { return filepath.Join(m.dir, "installation.json") }

func (m *macStation) load() (macState, error) {
	var state macState
	raw, err := read(m.statePath(), 2048)
	if errors.Is(err, os.ErrNotExist) {
		for _, p := range []string{m.root, m.plist} {
			if _, e := os.Lstat(p); !errors.Is(e, os.ErrNotExist) {
				return state, errMacConflict
			}
		}
		return state, nil
	}
	if err != nil || decode(raw) == nil || json.Unmarshal(raw, &state) != nil || state.Current.Slot != filepath.Base(m.root) {
		return macState{}, errMacConflict
	}
	for i, c := range []macCopy{state.Current, state.Previous, state.Pending} {
		if i != 0 && c == (macCopy{}) {
			continue
		}
		if i != 0 && !macSlot.MatchString(c.Slot) || !digestPattern.MatchString(c.Hash) || !stationrelease.ValidVersion(c.Version) {
			return macState{}, errMacConflict
		}
	}
	for _, hash := range []string{state.Menu, state.MenuExecutable, state.PendingMenu, state.PreviousMenu} {
		if hash != "" && !digestPattern.MatchString(hash) {
			return macState{}, errMacConflict
		}
	}
	if state.Menu != "" && trusted(m.statePath(), false, os.Getuid()) != nil ||
		(state.Menu == "") != (state.MenuExecutable == "") ||
		state.PendingMenu != "" && state.Pending.Slot == state.Previous.Slot && (state.Pending != state.Previous || state.PendingMenu != state.PreviousMenu) ||
		state.PreviousMenu != "" && (state.Previous.Hash == "" || state.Menu == "") ||
		state.PendingMenu != "" && (state.Pending.Hash == "" || state.Menu == "" || state.Operation != "") {
		return macState{}, errMacConflict
	}
	// A normal swap always switches to a different manifest. A missing
	// operation tag must not turn a local move into a swap on launch.
	if state.Operation == "" && state.Pending.Hash == state.Current.Hash {
		return macState{}, errMacConflict
	}
	if state.Operation != "" {
		if state.Starting || trusted(m.statePath(), false, os.Getuid()) != nil {
			return macState{}, errMacConflict
		}
		switch state.Operation {
		case "leave-center":
			if state.Pending.Hash != "" {
				return macState{}, errMacConflict
			}
		case "install", "uninstall":
			if state.Operation == "install" && state.Previous.Hash != "" ||
				state.Pending.Hash != state.Current.Hash || state.Pending.Version != state.Current.Version ||
				state.Pending.Slot == state.Previous.Slot {
				return macState{}, errMacConflict
			}
		default:
			return macState{}, errMacConflict
		}
	}
	return state, nil
}

func (m *macStation) save(state macState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return stationowner.ReplacePrivate(m.statePath(), raw, nil)
}

func (m *macStation) inspect(c macCopy) (macBundle, error) {
	if c.Slot != filepath.Base(m.root) && !macSlot.MatchString(c.Slot) {
		return macBundle{}, errMacConflict
	}
	b, err := macDirectory(filepath.Join(m.apps, c.Slot), "")
	if err != nil || b.ref() != c {
		return macBundle{}, errMacConflict
	}
	return b, nil
}

func (m *macStation) discard(c macCopy) error {
	b, err := m.inspect(c)
	if err != nil {
		return err
	}
	return os.RemoveAll(b.dir)
}

func (m *macStation) stage(ctx context.Context, source, sha string, withMenu bool, install func(macBundle) (bool, error)) error {
	if err := m.clearStage(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(m.apps, ".decklab-")
	if err != nil {
		return err
	}
	dst := macStage{dir: dir, marker: m.stagePath()}
	keep := false
	defer func() {
		if errors.Is(err, errMacImageCleanup) {
			// A volume can still be present. Retain the private journal for
			// recovery and never recursively remove a live mount point.
			return
		}
		if !keep {
			_ = os.RemoveAll(dir)
			if dst.menuID != 0 {
				fi, _ := os.Lstat(dir + ".menu")
				if macStageID(fi) == dst.menuID {
					_ = os.RemoveAll(dir + ".menu")
				}
			}
		}
		_ = os.Remove(dst.marker)
	}()
	if err := dst.record(""); err != nil {
		return err
	}
	var b macBundle
	if sha == "" {
		b, err = dst.directory(source)
	} else {
		if strings.EqualFold(filepath.Ext(source), ".dmg") {
			if _, e := os.Lstat(m.menuPath()); !errors.Is(e, os.ErrNotExist) {
				dst.menu = macMenuFiles{}
			}
		}
		b, err = dst.archive(ctx, source, sha)
	}
	if err != nil {
		return err
	}
	if err = m.verify(ctx, b); err != nil {
		return err
	}
	if withMenu {
		parent := filepath.Dir(source)
		if sha != "" || filepath.Base(source) != "DeckLab" || trusted(parent, true, os.Getuid()) != nil {
			return errMacConflict
		}
		dst.menu, err = macReadMenu(ctx, filepath.Join(parent, "DeckLab.app"), b.version, "")
		if err != nil {
			return err
		}
	}
	if dst.menu != nil {
		b.menu = dst.menu.hash()
		if err = dst.writeMenu(ctx, b); err != nil {
			return err
		}
	}
	keep, err = install(b)
	return err
}

// Publish only after admission has closed and the old services have exited.
// The old directory stays intact, even if power is lost between the journal
// write, the swap and the replacement's ready callback.
func (m *macStation) swap(state macState, next macBundle) (bool, error) {
	if state.Pending.Hash != "" {
		return false, errMacPending
	}
	state.Pending = next.ref()
	if err := m.save(state); err != nil {
		return false, err
	}
	if err := unix.RenamexNp(next.dir, m.root, unix.RENAME_SWAP); err != nil {
		state.Pending = macCopy{}
		state.PendingMenu = ""
		return false, errors.Join(err, m.save(state))
	}
	return true, nil
}

func (m *macStation) finish(state macState) error {
	if state.Pending.Hash == "" {
		return nil
	}
	retire, retireMenu := state.Previous, state.PreviousMenu
	if state.PendingMenu != "" {
		exe, err := m.exchangeMenu(state, false)
		if err != nil {
			return err
		}
		state.PreviousMenu, state.Menu, state.MenuExecutable = state.Menu, state.PendingMenu, exe
		state.PendingMenu = ""
	} else {
		state.PreviousMenu, state.Menu, state.MenuExecutable = "", "", ""
	}
	state.Previous = state.Current
	state.Previous.Slot = state.Pending.Slot
	state.Current = state.Pending
	state.Current.Slot = filepath.Base(m.root)
	state.Pending, state.Starting = macCopy{}, false
	if err := m.save(state); err != nil {
		return err
	}
	if retire.Slot != state.Previous.Slot || state.PreviousMenu == "" {
		_ = m.discardMenu(retire, retireMenu)
	}
	if retire.Hash != "" && retire.Slot != state.Previous.Slot {
		// Leave any changed copy in place, including files added by the user.
		_ = m.discard(retire)
	}
	return nil
}

func (m *macStation) restore(state macState) error {
	old := state.Current
	old.Slot = state.Pending.Slot
	prev, err := m.inspect(old)
	if err != nil {
		return err
	}
	if err = unix.RenamexNp(prev.dir, m.root, unix.RENAME_SWAP); err != nil {
		return err
	}
	return m.abort(state)
}

func (m *macStation) abort(state macState) error {
	candidate, menu := state.Pending, state.PendingMenu
	if menu != "" {
		if _, err := m.exchangeMenu(state, true); err != nil {
			return err
		}
	}
	state.Pending, state.Starting, state.PendingMenu = macCopy{}, false, ""
	if err := m.save(state); err != nil {
		return err
	}
	if candidate != state.Previous {
		_ = m.discardMenu(candidate, menu)
		_ = m.discard(candidate)
	}
	return errMacRollback
}

// The only possible layouts, in install order, are the staging slot alone,
// the installed tree alone, then the tree and its exact login item.
// Removal runs in reverse. Never pick between two copies or adopt edits.
func (m *macStation) localFiles(state macState) (atRoot, agent bool, err error) {
	ref := state.Current
	atRoot = true
	if state.Pending.Hash != "" {
		_, rootErr := os.Lstat(m.root)
		_, slotErr := os.Lstat(filepath.Join(m.apps, state.Pending.Slot))
		switch {
		case rootErr == nil && errors.Is(slotErr, os.ErrNotExist):
		case slotErr == nil && errors.Is(rootErr, os.ErrNotExist):
			ref = state.Pending
			atRoot = false
		default:
			return false, false, errMacConflict
		}
	}
	for _, c := range []macCopy{ref, state.Previous} {
		if c.Hash != "" {
			if b, err := m.inspect(c); err != nil || trusted(b.dir, true, os.Getuid()) != nil {
				return false, false, errMacConflict
			}
		}
	}
	if state.PreviousMenu != "" {
		if _, err := macReadMenu(context.Background(), m.menuSlot(state.Previous), state.Previous.Version, state.PreviousMenu); err != nil {
			return false, false, err
		}
	}
	if _, e := os.Lstat(m.plist); state.Pending.Hash != "" && errors.Is(e, os.ErrNotExist) {
		return atRoot, false, nil
	}
	if !atRoot || m.checkAgent() != nil {
		return false, false, errMacConflict
	}
	return true, true, nil
}

// Never leave a half-written login item at the public name, or replace a
// login item installed manually during staging.
func (m *macStation) publishAgent() error {
	f, err := os.CreateTemp(filepath.Dir(m.plist), ".decklab-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(m.agent())
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return unix.RenamexNp(f.Name(), m.plist, unix.RENAME_EXCL)
}

func (m *macStation) removeFiles(state macState) error {
	if err := m.clearStage(); err != nil {
		return err
	}
	atRoot, agent, err := m.localFiles(state)
	if err != nil {
		return err
	}
	if state.Operation != "uninstall" {
		dir, err := os.MkdirTemp(m.apps, ".decklab-")
		if err != nil {
			return err
		}
		if err = os.Remove(dir); err != nil {
			return err
		}
		state.Operation = "uninstall"
		state.Pending = state.Current
		state.Pending.Slot = filepath.Base(dir)
		if err = m.save(state); err != nil {
			return err
		}
	}
	if agent {
		if err = os.Remove(m.plist); err != nil {
			return err
		}
	}
	if atRoot {
		if err = unix.RenamexNp(m.root, filepath.Join(m.apps, state.Pending.Slot), unix.RENAME_EXCL); err != nil {
			return err
		}
	}
	svc := New(m.root, m.base, "")
	svc.prunePrepared(nil)
	_ = m.discardDownload()
	_ = os.Remove(svc.statusPath)
	// Neither public path now exists. Never leave a journal pointing
	// into a partially removed tree if cleanup itself is interrupted.
	if err = os.Remove(m.statePath()); err != nil {
		return err
	}
	if state.Previous.Hash != "" {
		err = errors.Join(m.discardMenu(state.Previous, state.PreviousMenu), m.discard(state.Previous))
	}
	return errors.Join(err, m.discard(state.Pending))
}
