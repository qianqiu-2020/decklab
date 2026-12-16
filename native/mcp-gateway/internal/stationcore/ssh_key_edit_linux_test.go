//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"golang.org/x/crypto/ssh"
)

// Run the actual shell fragment against an isolated fake passwd entry.
// The fixture account is never selected outside the two stub utilities.
func TestBoardKeyFileEdit(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, data string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{
		"id": `case "$1" in -un) echo lab_fixture ;; -u) echo ` + fmt.Sprint(os.Getuid()) + ` ;; *) exit 1 ;; esac`,
		"getent": `[ "$1:$2" = passwd:lab_fixture ] || exit 1
printf 'lab_fixture:x:1000:1000::%s:/bin/sh\n' "$HOME"`,
	} {
		write(filepath.Join(bin, name), "#!/bin/sh\n"+body+"\n", 0700)
	}
	write(filepath.Join(home, "boot"), sampleBoot+"\n", 0600)
	key := newBoardKey("BOARD-1", "lab_fixture")
	device := stationadb.Device{Serial: key.Serial, BootID: sampleBoot}
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.signer().PublicKey())))
	file := filepath.Join(home, ".ssh", "authorized_keys")
	uart := false
	run := func(action, serial string, rc int) {
		t.Helper()
		op := sshKeySetup{action: action, link: remoteCommand{device: device, uart: uart}}
		raw := op.script(key, "test-marker")
		raw = strings.Replace(raw, device.IdentityScript(), "serial="+serial+"\n", 1)
		raw = strings.ReplaceAll(raw, "/proc/sys/kernel/random/boot_id", `"$HOME/boot"`)
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", raw)
		cmd.Dir, cmd.Env = home, []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + home}
		out, err := cmd.CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != fmt.Sprintf("test-marker:%d", rc) {
			t.Fatalf("%s: expected %d, got %s (%v)", action, rc, out, err)
		}
	}
	check := func(path, want string) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(raw, []byte(want)) {
			t.Fatal("unexpected contents", filepath.Base(path), err)
		}
	}
	run("install", "OTHER", 10)
	run("remove", key.Serial, 0)
	if _, err := os.Lstat(filepath.Dir(file)); !os.IsNotExist(err) {
		t.Fatal("created a directory when no key should be written")
	}
	run("install", key.Serial, 0)
	line := "restrict,pty " + pub + " decklab\n"
	check(file, line)
	for name, perm := range map[string]os.FileMode{file: 0600, filepath.Dir(file): 0700} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != perm {
			t.Fatal("insecure mode", err)
		}
	}
	other := "# keep unrelated entries\n" + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(newBoardKey("other", "user").signer().PublicKey())))
	write(file, other, 0600)
	run("install", key.Serial, 0)
	uart = true
	run("install", key.Serial, 0)
	check(file, other+"\n"+line)
	run("remove", key.Serial, 0)
	run("remove", key.Serial, 0)
	check(file, other+"\n")
	// An unrelated editor can replace the file after our initial read.
	editor := filepath.Join(bin, "mktemp")
	write(editor, "#!/bin/sh\nprintf '# new entry\\n' >>authorized_keys\nexec /usr/bin/mktemp \"$@\"\n", 0700)
	run("install", key.Serial, 15)
	check(file, other+"\n# new entry\n")
	if err := os.Remove(editor); err != nil {
		t.Fatal(err)
	}
	run("install", key.Serial, 0)
	run("remove", key.Serial, 0)
	check(file, other+"\n# new entry\n")
	modified := "no-pty " + pub + " kept-by-owner\n"
	write(file, modified, 0600)
	run("install", key.Serial, 14)
	run("remove", key.Serial, 14)
	check(file, modified)
	dst := filepath.Join(home, "elsewhere")
	if os.Rename(file, dst) != nil || os.Symlink(dst, file) != nil {
		t.Fatal("fixture symlink")
	}
	run("install", key.Serial, 15)
	run("remove", key.Serial, 15)
	check(dst, modified)
}
