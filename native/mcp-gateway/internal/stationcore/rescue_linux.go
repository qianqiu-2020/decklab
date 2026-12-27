//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
	"golang.org/x/sys/unix"
)

func (s *Station) platformRescue() rescueHelper {
	return rescueHelper{snapshot: rescueSnapshot, run: s.guardedRebind}
}

func rescueSnapshot(dir string, p stationuart.Port) *stationtask.RescueAttachment {
	if !strings.HasPrefix(p.Device, "/dev/tty") || !stationuart.Attached(dir, p) {
		return nil
	}
	link := filepath.Join("/sys/class/tty", filepath.Base(p.Device), "device")
	original, e := filepath.EvalSymlinks(link)
	if e != nil {
		return nil
	}
	for ancestor := original; filepath.Dir(ancestor) != ancestor; ancestor = filepath.Dir(ancestor) {
		port := filepath.Base(ancestor)
		if !stationusb.ValidPath(port) {
			continue
		}
		path := filepath.Join(stationusb.LinuxRoot, port)
		if resolved, e := filepath.EvalSymlinks(path); e != nil || resolved != ancestor {
			return nil
		}
		var before, after unix.Stat_t
		if unix.Stat(path, &before) != nil {
			return nil
		}
		raw, e := os.ReadFile(filepath.Join(path, "devnum"))
		if e != nil {
			return nil
		}
		num, e := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 32)
		if e != nil || num == 0 || unix.Stat(path, &after) != nil || before.Dev != after.Dev || before.Ino != after.Ino {
			return nil
		}
		if relation, e := filepath.EvalSymlinks(link); e != nil || relation != original || !stationuart.Attached(dir, p) {
			return nil
		}
		id := p.Identity
		tty := fmt.Sprintf("%d:%d:%x:%x", id[0], id[1], unix.Major(id[2]), unix.Minor(id[2]))
		return stationtask.NewRescueAttachment(p.Key, p.Device, port, tty, fmt.Sprintf("%d:%d:%d", before.Dev, before.Ino, num))
	}
	return nil
}

const packagedRescue = "/usr/libexec/decklab/rescue.sh"

// An editable settings file can select a known helper but cannot authorize a
// new executable. Only the service's startup environment can do that.
func (s *Station) rescuePath() string {
	admin, set := os.LookupEnv("DECKLAB_RESCUE_BIN")
	if !set {
		admin = packagedRescue
	}
	if admin == "" {
		return ""
	}
	if cfg := s.config.Settings; cfg != nil && cfg.Saved("RESCUE_BIN") {
		path := cfg.Environment()["RESCUE_BIN"]
		if path != admin && path != packagedRescue && path != "/usr/local/sbin/decklab-rescue.sh" {
			return ""
		}
		return path
	}
	return admin
}

// Reject symlinks and replaceable ancestors as well as writable helpers.
func protectedRescue(path string, lstat func(string, *unix.Stat_t) error) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return false
	}
	current := "/"
	for _, part := range strings.Split(path, "/") {
		current = filepath.Join(current, part)
		var st unix.Stat_t
		if lstat(current, &st) != nil || st.Uid != 0 || st.Mode&0022 != 0 {
			return false
		}
		if current == path {
			return st.Mode&unix.S_IFMT == unix.S_IFREG && st.Mode&0111 != 0
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return false
		}
	}
	return false
}

func (s *Station) guardedRebind(ctx context.Context, t *stationtask.RescueAttachment) object {
	helper := s.rescuePath()
	if !protectedRescue(helper, unix.Lstat) {
		return rebindResult("not-issued", "工位未安装受保护的串口恢复辅助程序", true)
	}
	args := []string{helper, t.USBPort, "rebind", t.Device, t.TTYIdentity, t.USBIdentity}
	sudo := os.Geteuid() != 0
	if sudo {
		args = append([]string{"/usr/bin/sudo", "-n"}, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	cmd.WaitDelay = time.Second
	out, e := cmd.Output()
	if e == nil && strings.TrimSuffix(string(out), "\n") == "unbind: ok\nbind: ok" {
		return rebindResult("rebound", "USB 软拔插步骤已完成", false)
	}
	var exit *exec.ExitError
	if errors.As(e, &exit) {
		if exit.ExitCode() == 4 {
			return rebindResult("not-issued", "原串口或 USB 设备已变化，未执行重连", false)
		}
		detail := string(exit.Stderr)
		if exit.ExitCode() == 2 || sudo && exit.ExitCode() == 1 && len(out) == 0 && strings.HasPrefix(detail, "sudo:") && (strings.Contains(detail, "a password is required") || strings.Contains(detail, "not allowed to execute") || strings.Contains(detail, "is not in the sudoers file")) {
			return rebindResult("not-issued", "工位的串口恢复辅助程序或服务权限需要更新", true)
		}
	} else if errors.Is(e, os.ErrNotExist) || errors.Is(e, os.ErrPermission) {
		return rebindResult("not-issued", "无法启动串口恢复辅助程序", true)
	}
	return rebindResult("unknown", "USB 软拔插结果未确认，请核对原 USB 设备", false)
}
