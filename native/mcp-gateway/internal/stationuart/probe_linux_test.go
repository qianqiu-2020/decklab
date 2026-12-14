package stationuart

import (
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationshell"
)

// Exercise the actual built-in script against a private filesystem tree.
// Neither the host's identity files nor its services are queried.
func TestLinuxProbeScript(t *testing.T) {
	dir := t.TempDir()
	put := func(path, data string) {
		t.Helper()
		p := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	const marker = "boot-00000000-0000-4000-8000-000000000001"
	put("proc/device-tree/serial-number", "test-device\x00")
	put("proc/device-tree/model", "Sample\x00")
	put("proc/device-tree/chosen/u-boot,version", "example\x00")
	put("sys/devices/soc0/serial_number", "000000000000000b\n")
	put("sys/devices/soc0/family", "spacemit socs\n")
	put("sys/devices/soc0/soc_id", "K1-6370\n")
	put("boot/seriald-id", marker+"\n")
	put("etc/os-release", "ID=example\n")
	// BusyBox can select built-in applets before searching PATH.
	const mocks = `hostname(){ echo sample; }
ip(){ echo '1: eth0 inet 192.0.2.1/24'; }
pidof(){ [ "$1" = dropbear ]; }
timeout(){ [ "$1" = 5 ] && shift && "$@"; }
`
	put("bin/systemctl", "#!/bin/sh\n[ \"$*\" = 'is-active --quiet ssh sshd' ]\n")
	for _, tool := range []string{"head", "tr", "od", "sed", "awk"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skip("missing", tool)
		}
		if err = os.Symlink(path, filepath.Join(dir, "bin", tool)); err != nil {
			t.Fatal(err)
		}
	}
	const nv = "sys/bus/nvmem/devices/0/"
	put(nv+"of_node/compatible", "fixture,24c02\x00")
	raw, err := hex.DecodeString(testTLV("board-eeprom"))
	if err != nil {
		t.Fatal(err)
	}
	put(nv+"nvmem", string(raw))
	script := strings.NewReplacer("/sys/", "./sys/", "/proc/", "./proc/", "/boot/", "./boot/", "/etc/", "./etc/", "/usr/lib/", "./usr/lib/").Replace(stationshell.Probe)
	for _, stage := range []string{"onie", "cell", "fallback"} {
		wantSerial, wantMarker := "board-eeprom", marker
		if stage == "cell" {
			put(nv+"cells/serial-number@0", "board-cell\n")
			if err := os.Symlink("seriald-id", filepath.Join(dir, "boot/decklab-id")); err != nil {
				t.Fatal(err)
			}
		}
		if stage != "onie" {
			wantSerial, wantMarker = "board-cell", ""
		}
		if stage == "fallback" {
			if err := os.Remove(filepath.Join(dir, "bin/systemctl")); err != nil {
				t.Fatal(err)
			}
		}
		for _, shell := range []string{"dash", "bash", "busybox"} {
			t.Run(stage+"/"+shell, func(t *testing.T) {
				path, err := exec.LookPath(shell)
				if err != nil {
					t.Skip("missing", shell)
				}
				var args []string
				if shell == "busybox" {
					args = []string{"sh"}
				}
				c := exec.Command(path, args...)
				c.Dir, c.Env = dir, []string{"PATH=" + filepath.Join(dir, "bin")}
				c.Stdin = strings.NewReader(mocks + "p=untouched\n" + script + "\n[ \"$p\" = untouched ]\n")
				out, err := c.CombinedOutput()
				if err != nil {
					t.Fatal(err, string(out))
				}
				info, e, err := ParseProbe(string(out), false)
				if err != nil || e.Reported != "test-device" || e.EEPROM != wantSerial || e.Marker != wantMarker ||
					e.SoC != "000000000000000B" || !e.BootloaderProof || info["model"] != "Sample" ||
					info["hostname"] != "sample" || info["os_id"] != "example" || info["sshd"] != "active" ||
					!reflect.DeepEqual(info["ips"], []string{"eth0 192.0.2.1/24"}) {
					t.Fatal("invalid identity or metadata", err, info)
				}
			})
		}
	}
}
