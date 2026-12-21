package stationadb

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUsageProbe(t *testing.T) {
	root := t.TempDir()
	const boot = "abcdabcd-0000-0000-0000-000000000001"
	for path, value := range map[string]string{
		"/sys/class/dmi/id/product_serial": "BOARD-1\n",
		"/proc/sys/kernel/random/boot_id":  boot + "\n",
		"/sys/class/tty/console/active":    "ttyS0\n",
		"/proc/device-tree/model":          "test model\n",
		"/proc/stat":                       "cpu  75 0 0 25 0 0 0 0\ncpu0 38 0 0 12 0 0 0 0\ncpu1 37 0 0 13 0 0 0 0\n",
		"/proc/cpuinfo":                    "processor: 0\nuarch: spacemit,x100\nprocessor: 1\nmodel name: spacemit A100\n",
		"/proc/meminfo":                    "MemTotal: 4096 kB\nMemAvailable: 1024 kB\n",
		"/etc/ssh/ssh_host_test_key.pub":   "ssh-ed25519 synthetic\n",
	} {
		name := filepath.Join(root, path)
		if e := os.MkdirAll(filepath.Dir(name), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(name, []byte(value), 0600); e != nil {
			t.Fatal(e)
		}
	}
	for name, values := range map[string][]string{
		"eth0":     {"device/uevent=", "type=1", "flags=0x1003", "carrier=1", "speed=1000"},
		"enP1p2s0": {"device/uevent=", "type=1", "flags=0x1003", "carrier=0", "speed=100"},
		"end0":     {"device/uevent=", "type=1", "flags=0x1002"},
		"lan2":     {"device/uevent=", "type=1", "flags=0x1003"},
		"eth3":     {"type=1", "carrier=1"},
		"eth4":     {"device/uevent=", "wireless/status=", "type=1", "carrier=1"},
		"eth5":     {"device/uevent=", "phy80211/uevent=", "type=1"},
		"eth6":     {"device/uevent=", "type=32"},
		"usb0":     {"device/uevent=", "type=1"},
		"wlan0":    {"device/uevent=", "type=1"},
	} {
		for _, pair := range values {
			k, v, _ := strings.Cut(pair, "=")
			path := filepath.Join(root, "sys/class/net", name, k)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(v+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	run := func(ctx context.Context, args ...string) (string, error) {
		if len(args) != 4 || args[0] != "-t" || args[1] != "3" || args[2] != "shell" {
			t.Fatal("unexpected transport")
		}
		script := strings.NewReplacer("/proc/", shellQuote(root)+"/proc/", "/sys/", shellQuote(root)+"/sys/", "/etc/", shellQuote(root)+"/etc/").Replace(args[3])
		script = "df() { echo root 1000 234 766 23% /; }\nsleep() { :; }\n" + script
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		cmd.Dir = root
		out, e := cmd.Output()
		return string(out), e
	}
	probe := usageProbe(run)
	d, raw, e := probe(t.Context(), "3", []string{"demo'a", "BOARD-1"})
	if e != nil || d.Serial != "BOARD-1" || d.BootID != boot {
		t.Fatal(d, e)
	}
	for _, field := range []string{"lan_count=4\n", "lan=eth0 0x1003 1 1000\n", "lan=enP1p2s0 0x1003 0 -\n", "lan=end0 0x1002 - -\n", "lan=lan2 0x1003 - -\n", "cpu_before=100 25 2", "cpu_after=100 25 2", "cpu_models=X100:1 A100:1", "cpu_type_1=A100", "disk=1000 234", "mem=4096 1024", "host_key_1=ssh-ed25519 synthetic"} {
		if !strings.Contains(raw, field) {
			t.Fatal("missing", field)
		}
	}
	_, raw, e = probe(t.Context(), "3", []string{"OTHER", "*"})
	if e != nil || strings.Contains(raw, "lan=") || strings.Contains(raw, "cpu_before") || strings.Contains(raw, "host_key_") {
		t.Fatal("counter guard failed", e)
	}
	if _, _, e = probe(t.Context(), "invalid", []string{"BOARD-1"}); e == nil {
		t.Fatal("invalid transport id accepted")
	}
}
