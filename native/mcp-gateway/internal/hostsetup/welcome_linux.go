package hostsetup

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
)

func localAddresses() []netip.Addr {
	hosts, _ := hostnetwork.Addresses()
	if len(hosts) == 0 {
		if host, e := os.Hostname(); e == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			hosts, _ = net.DefaultResolver.LookupHost(ctx, host)
		}
	}
	var result []netip.Addr
	for _, host := range hosts {
		a, e := netip.ParseAddr(host)
		if e == nil && a.IsGlobalUnicast() && a.Zone() == "" {
			result = append(result, a)
		}
	}
	slices.SortFunc(result, netip.Addr.Compare)
	return slices.Compact(result)
}

func showAddresses(out io.Writer, c webConfig, addresses func() []netip.Addr) (bool, error) {
	// Only direct loopback requests can create the first password. Advertising
	// LAN or managed origins here would send a new administrator to a dead end.
	if c.token == "" {
		url, err := c.setupURL()
		if err != nil {
			fmt.Fprintln(out, "decklab:", err)
			return false, nil
		}
		fmt.Fprintln(out, browserText("decklab: 请在这台电脑上打开应用菜单中的 DeckLab，或运行 decklab-open 设置管理员密码。",
			"decklab: open DeckLab from the applications menu or run decklab-open on this computer to set your administrator password."))
		fmt.Fprintln(out, "  local: "+url+"setup")
		return true, nil
	}
	public, e := origin(c.origin)
	if e != nil {
		return false, e
	}
	fmt.Fprintln(out, "decklab: web and agent access:")
	if public != "" {
		fmt.Fprintln(out, "  public: "+public+"/")
		return false, nil
	}
	local := browserHost(c.bind) != ""
	if local {
		fmt.Fprintln(out, "  local: "+c.address()+"/")
	}
	if c.wildcard() {
		hosts := addresses()
		for _, a := range hosts {
			fmt.Fprintf(out, "  LAN:   http://%s:%d/\n", urlHost(a.String()), c.port)
		}
		if len(hosts) == 0 {
			fmt.Fprintln(out, "  LAN:   no shareable address detected; check network configuration")
		}
	} else if !local {
		fmt.Fprintln(out, "  bind:  "+c.address()+"/")
	}
	return local, nil
}

// Match the installing user with their active, local graphical session. A
// user manager can outlive the desktop or belong to a remote login.
func desktopSession(user, uid, session, display, wayland, properties string) bool {
	n, err := strconv.ParseUint(uid, 10, 32)
	if err != nil || n == 0 || user == "" || strings.HasPrefix(user, "-") {
		return false
	}
	props := map[string]string{}
	for _, line := range strings.Split(properties, "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			props[key] = value
		}
	}
	if props["User"] != uid || props["Name"] != user || props["Remote"] != "no" || props["Active"] != "yes" ||
		session != "" && props["Id"] != session || display != "" && !strings.HasPrefix(display, ":") {
		return false
	}
	switch props["Type"] {
	case "wayland":
		return wayland != "" || display != ""
	case "x11":
		return display != "" && strings.TrimSuffix(props["Display"], ".0") == strings.TrimSuffix(display, ".0")
	}
	return false
}

func desktopCommand(ctx context.Context, username, uid string, tray bool) *exec.Cmd {
	runtime := "/run/user/" + uid
	args := []string{"--user", username, "--", "/usr/bin/env", "XDG_RUNTIME_DIR=" + runtime,
		"DBUS_SESSION_BUS_ADDRESS=unix:path=" + runtime + "/bus", "/usr/bin/systemd-run", "--user", "--quiet", "--collect"}
	if tray {
		args = append(args, "--property=PartOf=graphical-session.target", "--", "/usr/bin/decklab-tray")
	} else {
		args = append(args, "--", "/usr/bin/decklab-open", "--setup-only")
	}
	cmd := exec.CommandContext(ctx, "/usr/sbin/runuser", args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	return cmd
}

func openSetup(username string) bool {
	uid := os.Getenv("SUDO_UID")
	if username != os.Getenv("SUDO_USER") || uid == "" || strings.HasPrefix(uid, "-") {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := exec.CommandContext(ctx, "/usr/bin/loginctl", "show-user", uid, "-p", "Display", "--value").Output()
	session := strings.TrimSpace(string(id))
	if err != nil || session == "" || strings.HasPrefix(session, "-") {
		return false
	}
	properties, err := exec.CommandContext(ctx, "/usr/bin/loginctl", "show-session", session,
		"-p", "Id", "-p", "User", "-p", "Name", "-p", "Active", "-p", "Remote", "-p", "Type", "-p", "Display").Output()
	if err != nil || !desktopSession(username, uid, os.Getenv("XDG_SESSION_ID"), os.Getenv("DISPLAY"), os.Getenv("WAYLAND_DISPLAY"), string(properties)) {
		return false
	}
	if err := desktopCommand(ctx, username, uid, false).Run(); err != nil {
		return false
	}
	// Only the same interactive first install which can open setup may
	// start the optional tray immediately. XDG handles subsequent logins.
	if _, err := os.Stat("/usr/bin/gjs"); err == nil {
		_ = desktopCommand(ctx, username, uid, true).Run()
	}
	return true
}

func Welcome(out io.Writer) error {
	env, e := ReadEnvironment(configFile)
	if e != nil {
		return errConfig
	}
	c, e := env.web("0.0.0.0")
	if e != nil {
		return errConfig
	}
	local, e := showAddresses(out, c, localAddresses)
	user := os.Getenv("DECKLAB_SETUP_DESKTOP_USER")
	if user != "" && local && c.token == "" && !openSetup(user) {
		fmt.Fprintln(out, browserText("decklab: 请在本机浏览器打开上面的地址完成设置。", "decklab: open the local address above to finish setup."))
	}
	return e
}
