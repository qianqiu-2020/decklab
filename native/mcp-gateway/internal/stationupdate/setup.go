package stationupdate

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
)

// Setup stops the Web process that downloaded it. Only the replacement host
// inherits this receipt digest. An old status file alone never permits removal.
const setupReceipt = "DECKLAB_SETUP_RECEIPT"

var setupDirectory = regexp.MustCompile("^decklab-update-[0-9]{1,10}$")

func (s *Service) setupKey(temp string, setup object) string {
	data, _ := json.Marshal([]any{s.Root, s.Base, temp, setup})
	return digest(data)
}

func setupDownload(dir string, item artifact) object {
	return object{"directory": filepath.Base(dir), "name": item.Name, "sha256": item.SHA256}
}

func (s *Service) prepareSetup(cmd *exec.Cmd, r request, item artifact) error {
	dir := filepath.Dir(cmd.Path)
	setup := setupDownload(dir, item)
	if e := s.recordDownload(r, "installing", nil, setup); e != nil {
		return e
	}
	// Inherit DECKLAB_BASE from Installation.Apply. It anchors web-settings.json
	// and may differ from the effective data directory stored in s.Base.
	cmd.Env = append(os.Environ(), setupReceipt+"="+s.setupKey(filepath.Dir(dir), setup))
	return nil
}

func (s *Service) pendingSetup(key string) object {
	if !digestPattern.MatchString(key) || line(filepath.Join(s.Root, "package-version.txt")) != s.Version {
		return nil
	}
	installed := installationRecord(s.Root)
	if installed["version"] != s.Version || installed["web_runtime"] != "go-v1" {
		return nil
	}
	profile := get(installed, "profile")
	if profile != "station" && profile != "complete" {
		return nil
	}
	if profile == "complete" {
		profile = ""
	}
	m := readObject(s.statusPath, 4096)
	setup := child(m, "setup")
	kind, name := get(m, "component"), get(setup, "name")
	if m["state"] != "installing" || m["version"] != s.Version || s.setupKey(filepath.Clean(os.TempDir()), setup) != key ||
		!setupDirectory.MatchString(get(setup, "directory")) || !digestPattern.MatchString(get(setup, "sha256")) ||
		name != filename("windows", profile, s.Version) ||
		kind != "" && (kind != "desktop" || !s.Installed("desktop")) {
		return nil
	}
	return setup
}

func removeSetup(temp string, setup object) error {
	subdir := get(setup, "directory")
	dir := filepath.Join(temp, subdir)
	name := get(setup, "name")
	path := filepath.Join(dir, name)
	if !setupDirectory.MatchString(subdir) || filepath.Base(name) != name ||
		!filepath.IsAbs(temp) || trusted(temp, true, os.Getuid()) != nil ||
		trusted(dir, true, os.Getuid()) != nil || trusted(path, false, os.Getuid()) != nil {
		return errInstallation
	}
	parent, e := os.OpenRoot(temp)
	if e != nil {
		return e
	}
	defer parent.Close()
	root, e := parent.OpenRoot(subdir)
	if e != nil {
		return e
	}
	before, e := root.Stat(".")
	if e == nil {
		e = removeDownload(root, name, get(setup, "sha256"))
	}
	root.Close()
	if e != nil {
		return e
	}
	after, e := parent.Lstat(subdir)
	if e != nil || !after.IsDir() || !os.SameFile(before, after) {
		return errInstallation
	}
	return parent.Remove(subdir)
}

func removeDownload(root *os.Root, name, expected string) error {
	files, e := fs.ReadDir(root.FS(), ".")
	if e != nil || len(files) != 1 || files[0].Name() != name {
		return errInstallation
	}
	f, e := root.Open(name)
	if e != nil {
		return e
	}
	before, e := f.Stat()
	if e != nil {
		f.Close()
		return e
	}
	hash, e := openFileHash(f, 512<<20)
	f.Close()
	if e != nil {
		return e
	}
	after, e := root.Lstat(name)
	if hash != expected || e != nil || !os.SameFile(before, after) {
		return errInstallation
	}
	return root.Remove(name)
}
