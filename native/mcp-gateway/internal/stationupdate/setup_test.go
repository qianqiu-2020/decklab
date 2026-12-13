package stationupdate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func setupFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateSetupAnchorAndReceipt(t *testing.T) {
	for _, kind := range []string{"", "station"} {
		t.Run("package"+kind, func(t *testing.T) {
			temp, anchor, base, root := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
			if e := os.Chmod(temp, 0700); e != nil {
				t.Fatal(e)
			}
			for _, key := range []string{"TEMP", "TMP", "TMPDIR"} {
				t.Setenv(key, temp)
			}
			t.Setenv("DECKLAB_BASE", anchor)
			s := &Service{Root: root, Base: base, Platform: "windows", Version: "1.19.185", statusPath: filepath.Join(base, "windows-web-update.json")}
			target := "1.19.186"
			name := filename("windows", kind, target)
			data := "synthetic installer, never executed"
			dir, e := os.MkdirTemp(temp, "decklab-update-")
			if e != nil {
				t.Fatal(e)
			}
			path := filepath.Join(dir, name)
			setupFile(t, path, data)
			cmd := exec.Command(path)
			if e = s.prepareSetup(cmd, request{version: target}, artifact{Name: name, SHA256: digest([]byte(data))}); e != nil {
				t.Fatal(e)
			}
			var key, launch string
			for _, env := range cmd.Environ() {
				if value, ok := strings.CutPrefix(env, setupReceipt+"="); ok {
					key = value
				}
				if value, ok := strings.CutPrefix(env, "DECKLAB_BASE="); ok {
					launch = value
				}
			}
			if launch != anchor || key == "" || s.pendingSetup(key) != nil {
				t.Fatal("lost settings anchor or accepted installer before upgrade")
			}
			s.Version = target
			setupFile(t, filepath.Join(root, "package-version.txt"), target)
			if s.pendingSetup(key) != nil {
				t.Fatal("incomplete host accepted")
			}
			profile := "complete"
			if kind == "station" {
				profile = kind
			}
			if e = write(filepath.Join(root, "installation.json"), object{"version": target, "web_runtime": "go-v1", "profile": profile}); e != nil {
				t.Fatal(e)
			}
			setup := s.pendingSetup(key)
			if setup == nil || s.pendingSetup("") != nil || s.pendingSetup(digest(nil)) != nil {
				t.Fatal("cleanup must match this run's download")
			}
			public := child(s.Receipt(true), "update_install_status")
			if public["state"] != "installed" || public["setup"] != nil {
				t.Fatal("setup status missing or leaked local receipt")
			}
			extra := filepath.Join(dir, "unrelated.log")
			setupFile(t, extra, "preserve")
			if removeSetup(temp, setup) == nil || !regular(extra) || !regular(path) {
				t.Fatal("unexpected content must remain untouched")
			}
			if e = os.Remove(extra); e != nil {
				t.Fatal(e)
			}
			setupFile(t, path, "changed")
			if removeSetup(temp, setup) == nil || !regular(path) {
				t.Fatal("changed download was removed")
			}
			setupFile(t, path, data)
			if e = removeSetup(temp, setup); e != nil {
				t.Fatalf("%v (temp=%v dir=%v file=%v)", e, trusted(temp, true, os.Getuid()), trusted(dir, true, os.Getuid()), trusted(path, false, os.Getuid()))
			}
			if _, e = os.Lstat(dir); !os.IsNotExist(e) {
				t.Fatal("confirmed installer directory survived")
			}
		})
	}
}

func TestUpdateSetupRejectRedirection(t *testing.T) {
	temp, other := t.TempDir(), t.TempDir()
	if e := os.Chmod(temp, 0700); e != nil {
		t.Fatal(e)
	}
	name, dir := "setup.exe", "decklab-update-123"
	data := "do not delete"
	setup := object{"directory": dir, "name": name, "sha256": digest([]byte(data))}
	payload := filepath.Join(other, name)
	setupFile(t, payload, data)
	if e := os.Symlink(other, filepath.Join(temp, dir)); e != nil {
		t.Skip("symlink creation unavailable")
	}
	if removeSetup(temp, setup) == nil || !regular(payload) {
		t.Fatal("redirected directory must not be cleaned")
	}
	setup["directory"] = "../" + filepath.Base(other)
	if removeSetup(temp, setup) == nil || !regular(payload) {
		t.Fatal("invalid download name must not be cleaned")
	}
}

func TestUpdateWindowsWorkerRollback(t *testing.T) {
	root := t.TempDir()
	version := "1.19.186"
	setupFile(t, filepath.Join(root, "package-version.txt"), version)
	setupFile(t, filepath.Join(root, "_internal", "release-edition.txt"), "community")
	bundled := filepath.Join(root, "_internal", "desktop-runtime", "worker", desktopExe)
	setupFile(t, bundled, "bundled")
	if DesktopWorker(root, version) != bundled {
		t.Fatal("complete station did not find the native worker")
	}
	// Model 1.19.185 Setup retiring its own desktop-runtime subtree and
	// a subsequent station-only installation. No user files are removed.
	if e := os.Remove(bundled); e != nil {
		t.Fatal(e)
	}
	setupFile(t, filepath.Join(root, "_internal", "desktop-worker", desktopExe), "unowned")
	if DesktopWorker(root, version) != "" {
		t.Fatal("station used an unowned worker")
	}
	addon := filepath.Join(root, "desktop-component")
	worker := filepath.Join(addon, desktopPrefix, desktopExe)
	setupFile(t, worker, "addon")
	m := object{"schema": 1, "component": "desktop", "edition": "community", "platform": "windows-amd64", "version": version,
		"files": object{desktopPrefix + desktopExe: digest([]byte("addon"))}}
	if e := write(filepath.Join(addon, desktopManifest), m); e != nil {
		t.Fatal(e)
	}
	s := &Service{Root: root, Version: version, Platform: "windows", statusPath: filepath.Join(root, "status.json")}
	if e := s.record(request{version: version, kind: "desktop"}, "installing", nil); e != nil {
		t.Fatal(e)
	}
	if DesktopWorker(root, version) != worker || child(s.Receipt(false), "update_install_status")["state"] != "installed" {
		t.Fatal("current desktop installation not confirmed")
	}
	setupFile(t, worker, "changed")
	if DesktopWorker(root, version) != "" || child(s.Receipt(false), "update_install_status")["state"] != "installing" {
		t.Fatal("modified add-on was treated as installed")
	}
}
