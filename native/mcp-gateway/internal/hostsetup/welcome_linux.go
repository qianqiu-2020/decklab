package hostsetup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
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
	public, e := origin(c.origin)
	if e != nil {
		return false, e
	}
	fmt.Fprintln(out, "decklab: web and agent access:")
	if public != "" {
		fmt.Fprintln(out, "  public: "+public+"/")
		return false, nil
	}
	local := c.wildcard() || c.bind == "localhost" || c.bind == "127.0.0.1"
	if local {
		fmt.Fprintf(out, "  local: http://127.0.0.1:%d/\n", c.port)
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

func managed(root string) bool {
	raw, _, err := readFile(filepath.Join(root, "release-edition.txt"), 128, true)
	if err != nil || strings.TrimSpace(string(raw)) != "internal" {
		return false
	}
	address, provided := os.LookupEnv("DECKLAB_FLEET_CENTER_URL")
	if !provided {
		data, _, e := readFile(filepath.Join(root, "fleet-center.json"), 256<<10, true)
		var doc struct {
			URL string `json:"url"`
		}
		if e != nil || json.Unmarshal(data, &doc) != nil {
			return false
		}
		address = doc.URL
	}
	v, e := origin(address)
	return e == nil && v != ""
}

func property(kind, id, name string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, e := exec.CommandContext(ctx, "/usr/bin/loginctl", "show-"+kind, id, "-p", name, "--value").Output()
	if e != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

func openSetup(username string, port int) bool {
	user, e := account("passwd", username)
	if e != nil || user == nil || user[0] != username {
		return false
	}
	uid, e := strconv.ParseUint(user[2], 10, 32)
	if e != nil || uid == 0 {
		return false
	}
	display := property("user", user[2], "Display")
	if display == "" || strings.HasPrefix(display, "-") {
		return false
	}
	kind := property("session", display, "Type")
	if (kind != "wayland" && kind != "x11") || property("session", display, "Active") != "yes" {
		return false
	}
	runtime := "/run/user/" + user[2]
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "/usr/sbin/runuser", "--user", username, "--", "env", "XDG_RUNTIME_DIR="+runtime,
		"DBUS_SESSION_BUS_ADDRESS=unix:path="+runtime+"/bus", "systemd-run", "--user", "--quiet", "--collect",
		"--", "xdg-open", fmt.Sprintf("http://127.0.0.1:%d/", port)).Run() == nil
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
	if user != "" && local && managed("/usr/lib/decklab") && !openSetup(user, c.port) {
		fmt.Fprintln(out, "decklab: open the local address above to finish setup")
	}
	return e
}
