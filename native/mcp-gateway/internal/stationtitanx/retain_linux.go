package stationtitanx

import (
	"context"
	"crypto/md5" // Only for comparison with dpkg's installed md5sums.
	"crypto/sha256"
	"decklab/mcp-gateway/internal/strictjson"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const packaged = "usr/libexec/decklab/titanx"
const retained = "var/lib/decklab-titanx-runtime"

func owned(path string, dir bool) bool {
	info, e := os.Lstat(path)
	if e != nil || info.IsDir() != dir || !dir && !info.Mode().IsRegular() {
		return false
	}
	stat := info.Sys().(*syscall.Stat_t)
	return int(stat.Uid) == os.Geteuid() && info.Mode().Perm()&0002 == 0 && (info.Mode().Perm()&0020 == 0 || int(stat.Gid) == os.Getegid())
}
func checksums(inventory, pkg string) (object, bool, error) {
	if _, e := os.Lstat(inventory); !os.IsNotExist(e) {
		if !owned(filepath.Dir(inventory), true) || !owned(inventory, false) {
			return nil, false, invalidBundle
		}
		data, e := strictjson.Decode(readRegular(inventory, 65536))
		if e != nil || len(obj(data)) != 2 {
			return nil, false, invalidBundle
		}
		return obj(data), false, nil
	}
	if pkg == "" || strings.HasPrefix(pkg, "-") {
		return nil, false, invalidBundle
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, e := exec.CommandContext(ctx, "/usr/bin/dpkg-query", "--control-show", pkg, "md5sums").Output()
	if e != nil {
		return nil, false, invalidBundle
	}
	sums := object{}
	for _, line := range strings.Split(string(out), "\n") {
		parts := strings.Fields(line)
		if len(parts) == 2 && strings.HasPrefix(parts[1], packaged+"/") {
			sums[strings.TrimPrefix(parts[1], packaged+"/")] = parts[0]
		}
	}
	return sums, true, nil
}
func verifyFile(path string, dst io.Writer, legacy bool, want string) (string, error) {
	if !owned(path, false) {
		return "", invalidBundle
	}
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	hash := sha256.New()
	check := hash
	if legacy {
		check = md5.New()
		dst = io.MultiWriter(check, dst)
	}
	if n, e := io.Copy(io.MultiWriter(hash, dst), io.LimitReader(f, maxArchive+1)); e != nil || n == 0 || n > maxArchive || fmt.Sprintf("%x", check.Sum(nil)) != want {
		return "", invalidBundle
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// RetainLinux verifies both binaries against the old package before exposing
// either one. Never overwrite a different previously retained installation.
func RetainLinux(root, pkg string) error {
	source, target := filepath.Join(root, packaged), filepath.Join(root, retained)
	if !owned(source, true) || !owned(filepath.Dir(source), true) || !owned(filepath.Dir(target), true) {
		return invalidBundle
	}
	sums, legacy, e := checksums(filepath.Join(root, "usr/share/doc/decklab/titanx-components.json"), pkg)
	if e != nil {
		return e
	}
	_, e = os.Lstat(target)
	exists := !os.IsNotExist(e)
	if exists && !owned(target, true) {
		return invalidBundle
	}
	stage, e := os.MkdirTemp(filepath.Dir(target), ".decklab-titanx-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	for _, name := range []string{"edge", "case-cli"} {
		file, e := os.OpenFile(filepath.Join(stage, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		digest, e := verifyFile(filepath.Join(source, name), file, legacy, str(sums[name]))
		if e == nil {
			e = file.Chmod(0755)
		}
		if e == nil {
			e = file.Sync()
		}
		if closed := file.Close(); e != nil || closed != nil {
			return invalidBundle
		}
		path := filepath.Join(stage, name)
		if exists {
			path = filepath.Join(target, name)
		}
		if _, e = verifyFile(path, io.Discard, false, digest); e != nil {
			return e
		}
	}
	if exists {
		return nil
	}
	if e = os.Chmod(stage, 0755); e != nil {
		return e
	}
	return os.Rename(stage, target)
}
