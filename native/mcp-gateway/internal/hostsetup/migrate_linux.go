// Package hostsetup contains the noninteractive Debian installation steps.
// It has no background service and never contacts a device.
package hostsetup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	configFile   = "/etc/decklab/decklab.env"
	dataRoot     = "/data/decklab-data"
	previousData = "/data/seriald-data"
)

var paths = map[string][2]string{
	"BASE":       {previousData, dataRoot},
	"STATIC":     {"/usr/lib/seriald", "/usr/lib/decklab"},
	"SOCKET":     {"/run/seriald/collector.sock", "/run/decklab/collector.sock"},
	"RESCUE_BIN": {"/usr/libexec/seriald/rescue.sh", "/usr/libexec/decklab/rescue.sh"},
}

var assignment = regexp.MustCompile(`^([\t ]*)(?:SERIALD_|DECKLAB_)([A-Z0-9_]+)=(.*)$`)

func literal(value string) string { return strings.Trim(strings.TrimSpace(value), "'\"") }
func lines(raw string) []string {
	if raw == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(raw, "\r\n", "\n"), "\n"), "\n")
}

// The service wrappers prefer DECKLAB_BASE even when a legacy assignment
// follows it. Choose the last assignment for that name, just like systemd.
func baseIndex(config []string) int {
	legacy := -1
	for i := len(config) - 1; i >= 0; i-- {
		line := strings.TrimLeft(config[i], " \t")
		if strings.HasPrefix(line, "DECKLAB_BASE=") {
			return i
		}
		if legacy < 0 && strings.HasPrefix(line, "SERIALD_BASE=") {
			legacy = i
		}
	}
	return legacy
}

func configuredBase(raw, base string) string {
	config := lines(strings.TrimPrefix(raw, "\uFEFF"))
	if i := baseIndex(config); i >= 0 {
		_, value, _ := strings.Cut(config[i], "=")
		base = literal(value)
	}
	return filepath.Clean(base)
}

func convertedConfig(raw string, adopt bool) string {
	config := lines(strings.TrimPrefix(raw, "\uFEFF"))
	base := baseIndex(config)
	result := make([]string, 0, len(config)+1)
	for i, line := range config {
		m := assignment.FindStringSubmatch(line)
		if m == nil {
			result = append(result, line)
			continue
		}
		name, value := m[2], m[3]
		if name == "BASE" && i != base {
			continue
		}
		if pair, ok := paths[name]; ok && literal(value) == pair[0] && (adopt || name != "BASE") {
			value = pair[1]
		}
		result = append(result, m[1]+"DECKLAB_"+name+"="+value)
	}
	if base < 0 {
		path := previousData
		if adopt {
			path = dataRoot
		}
		result = append(result, "DECKLAB_BASE="+path)
	}
	return strings.Join(result, "\n") + "\n"
}

func moveData(legacy, target string) (bool, error) {
	old, err := os.Lstat(legacy)
	if errors.Is(err, os.ErrNotExist) {
		info, e := os.Stat(target)
		if errors.Is(e, os.ErrNotExist) {
			return false, nil
		}
		return e == nil && info.IsDir(), e
	}
	if err != nil {
		return false, err
	}
	if old.Mode()&os.ModeSymlink != 0 {
		dest, e := filepath.EvalSymlinks(legacy)
		if e != nil {
			if errors.Is(e, os.ErrNotExist) {
				link, _ := os.Readlink(legacy)
				if !filepath.IsAbs(link) {
					link = filepath.Join(filepath.Dir(legacy), link)
				}
				if filepath.Clean(link) != target {
					return false, nil
				}
			}
			return false, errors.New("legacy data directory is missing")
		}
		return dest == target, nil
	}
	if !old.IsDir() {
		return false, errors.New("legacy data path is not a directory")
	}
	if _, e := os.Lstat(target); !errors.Is(e, os.ErrNotExist) {
		return false, errors.New("both data roots exist; choose the active registry before upgrading")
	}
	parent, e := os.Stat(filepath.Dir(legacy))
	if e != nil {
		return false, e
	}
	if parent.Sys().(*syscall.Stat_t).Dev != old.Sys().(*syscall.Stat_t).Dev || os.SameFile(parent, old) {
		return false, nil
	}
	// A bind mount must not be renamed even when it shares the same device.
	if e = unix.Renameat2(unix.AT_FDCWD, legacy, unix.AT_FDCWD, target, unix.RENAME_NOREPLACE); e != nil {
		if errors.Is(e, unix.EBUSY) {
			return false, nil
		}
		return false, e
	}
	if e = os.Symlink(target, legacy); e != nil {
		if rollback := unix.Renameat2(unix.AT_FDCWD, target, unix.AT_FDCWD, legacy, unix.RENAME_NOREPLACE); rollback != nil {
			return false, errors.Join(e, rollback)
		}
		return false, e
	}
	return true, nil
}

// Never write a settings file in place. Preserve the original owner and mode,
// and do not replace a file that another process updated while it was read.
func replace(path string, data []byte, prior os.FileInfo) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".decklab-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if prior != nil {
		attrs := prior.Sys().(*syscall.Stat_t)
		if err = f.Chown(int(attrs.Uid), int(attrs.Gid)); err != nil {
			return err
		}
		if err = f.Chmod(prior.Mode().Perm()); err != nil {
			return err
		}
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if prior != nil {
		now, e := os.Lstat(path)
		if e != nil || !os.SameFile(prior, now) || prior.Size() != now.Size() || !prior.ModTime().Equal(now.ModTime()) {
			return errors.New("settings changed during migration")
		}
	}
	return os.Rename(f.Name(), path)
}

func readFile(path string, limit int64, noFollow bool) ([]byte, os.FileInfo, error) {
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if noFollow {
		flags |= syscall.O_NOFOLLOW
	}
	f, e := os.OpenFile(path, flags, 0)
	if e != nil {
		return nil, nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return nil, nil, e
	}
	if !st.Mode().IsRegular() {
		return nil, nil, errors.New("expected regular configuration file")
	}
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil {
		return nil, nil, e
	}
	if int64(len(data)) > limit || !utf8.Valid(data) {
		return nil, st, errors.New("invalid or oversized configuration file")
	}
	return data, st, nil
}

func migrateSettings(base string, adopt bool) error {
	file := filepath.Join(base, "web-settings.json")
	data, st, err := readFile(file, 2<<20, true)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) || st != nil && st.Size() > 2<<20 {
		return nil
	}
	if err != nil {
		return err
	}
	var document map[string]json.RawMessage
	if json.Unmarshal(data, &document) != nil || document == nil {
		return errors.New("invalid saved settings")
	}
	raw, ok := document["environment"]
	if !ok {
		return nil
	}
	var values map[string]json.RawMessage
	if json.Unmarshal(raw, &values) != nil || values == nil {
		return errors.New("invalid saved environment")
	}
	changed := false
	for k, pair := range paths {
		var v string
		if json.Unmarshal(values[k], &v) == nil && v == pair[0] && (k != "BASE" || adopt) {
			values[k], _ = json.Marshal(pair[1])
			changed = true
		}
	}
	if !changed {
		return nil
	}
	document["environment"], err = json.Marshal(values)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err = enc.Encode(document); err != nil {
		return err
	}
	return replace(file, buf.Bytes(), st)
}

// Use NSS lookups also in the static (CGO-disabled) Linux package.
func account(db, key string) ([]string, error) {
	b, e := exec.Command("/usr/bin/getent", db, key).Output()
	if e != nil {
		var code *exec.ExitError
		if errors.As(e, &code) && code.ExitCode() == 2 {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot query %s", db)
	}
	fields := strings.Split(strings.TrimSpace(string(b)), ":")
	if len(fields) < 4 {
		return nil, errors.New("invalid account record")
	}
	return fields, nil
}

func migrateAccount() error {
	old, e := account("passwd", "seriald")
	if e != nil || old == nil {
		return e
	}
	now, e := account("passwd", "decklab")
	if e != nil {
		return e
	}
	if now != nil {
		if now[2] != old[2] {
			return errors.New("legacy and new service accounts have different IDs")
		}
		return nil
	}
	group, e := account("group", old[3])
	if e != nil || group == nil {
		return errors.New("legacy service group missing")
	}
	if group[0] == "seriald" {
		if e = exec.Command("/usr/sbin/groupmod", "--new-name", "decklab", "seriald").Run(); e != nil {
			return e
		}
	}
	return exec.Command("/usr/sbin/usermod", "--login", "decklab", "seriald").Run()
}

func migrate(old, new, legacy, target string, accounts func() error) error {
	marker := filepath.Join(filepath.Dir(new), ".migration-complete")
	if _, e := os.Lstat(marker); e == nil {
		config, _, err := readFile(new, 2<<20, true)
		if err != nil {
			return err
		}
		dest, err := filepath.EvalSymlinks(legacy)
		return migrateSettings(configuredBase(string(config), target), err == nil && dest == target)
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	config, _, err := readFile(old, 2<<20, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	base := configuredBase(string(config), legacy)
	adopted := false
	if base == legacy {
		adopted, err = moveData(legacy, target)
		if err != nil {
			return err
		}
	}
	if err = accounts(); err != nil {
		return err
	}
	if adopted {
		base = target
	}
	if err = migrateSettings(base, adopted); err != nil {
		return err
	}
	if err = replace(new, []byte(convertedConfig(string(config), adopted)), nil); err != nil {
		return err
	}
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}

func Migrate() error {
	if os.Geteuid() != 0 {
		return errors.New("Debian installation requires root")
	}
	return migrate("/etc/seriald/seriald.env", configFile, previousData, dataRoot, migrateAccount)
}
