//go:build decklab_registry_slice && (linux || darwin)

// Package transferfixture lets tests run the target's Linux shell commands
// against private files on a Mac. No station process imports this package.
package transferfixture

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// LinuxTools uses the host's actual byte count, digest and link operations.
// BSD wc pads counts, and ln has no -T (never follow a destination directory).
func LinuxTools(t testing.TB) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		return
	}
	dir := t.TempDir()
	add := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	add("wc", `[ "$#" = 1 ] && [ "$1" = -c ] || exec /usr/bin/wc "$@"
n=$(/usr/bin/wc -c) || exit $?
printf '%s\n' "${n##* }"`)
	add("ln", `[ "$#" = 4 ] && [ "$1" = -Tn ] && [ "$2" = -- ] || exec /bin/ln "$@"
exec /bin/link "$3" "$4"`)
	if _, err := exec.LookPath("sha256sum"); err != nil {
		add("sha256sum", `exec /usr/bin/shasum -a 256 "$@"`)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}
