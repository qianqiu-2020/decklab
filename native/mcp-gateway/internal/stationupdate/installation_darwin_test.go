//go:build arm64

package stationupdate

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationowner"
)

// Recreate each on-disk boundary directly. No real user or launchd job is
// involved, and no process timing assumptions are needed.
func interruptedMac(t *testing.T, op, layout string) (*macHarness, string, macState) {
	t.Helper()
	h := newMacHarness(t)
	if err := h.prepare(); err != nil {
		t.Fatal(err)
	}
	macFile(t, h.base, "saved", []byte("keep"), 0600)
	copyBundle := func(source, dest string) macCopy {
		if err := os.Mkdir(dest, 0700); err != nil {
			t.Fatal(err)
		}
		b, err := macDirectory(source, dest)
		if err != nil {
			t.Fatal(err)
		}
		return b.ref()
	}
	bundle := macFixture(t, "1.0.1", nil)
	const slot = ".decklab-123"
	target := h.root
	if layout == "slot" {
		target = filepath.Join(h.apps, slot)
	}
	ref := copyBundle(bundle, target)
	state := macState{Current: ref, Operation: op}
	state.Current.Slot = filepath.Base(h.root)
	if op != "leave-center" {
		state.Pending = ref
		state.Pending.Slot = slot
	}
	if op == "uninstall" {
		state.Previous = copyBundle(macFixture(t, "1.0.0", nil), filepath.Join(h.apps, ".decklab-456"))
	}
	if layout == "login" {
		if err := h.publishAgent(); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.save(state); err != nil {
		t.Fatal(err)
	}
	return h, bundle, state
}

func TestMacInterruptedLocalOperation(t *testing.T) {
	for _, op := range []string{"install", "uninstall"} {
		for _, layout := range []string{"slot", "root", "login"} {
			t.Run(op+"/"+layout, func(t *testing.T) {
				h, pkg, state := interruptedMac(t, op, layout)
				status := h.statusRow()
				if status["pending_operation"] != op || status["pending_manifest_sha256"] != state.Current.Hash || status["running"] != false || status["login_item"] != (layout == "login") {
					t.Fatal(status)
				}
				if err := h.run(t.Context(), nil); !errors.Is(err, errMacConflict) {
					t.Fatal("launchd completed an unconfirmed action", err)
				}
				if _, err := h.call(pkg, "", "service", "start"); err == nil {
					t.Fatal("manual start committed an unfinished action")
				}
				command := []string{op, "--confirm"}
				if _, err := h.call(pkg, "n\n", command...); err != nil {
					t.Fatal(err)
				}
				changed := macFixture(t, state.Current.Version, func(root string) { macFile(t, root, "index.html", []byte("other build"), 0600) })
				if _, err := h.call(changed, "y\n", command...); !errors.Is(err, errMacConflict) {
					t.Fatal("same version, different manifest", err)
				}
				if _, err := h.call(pkg, "", "uninstall", "--yes", "--leave-center"); err == nil {
					t.Fatal("repeated center request")
				}
				if after, err := h.load(); err != nil || after != state {
					t.Fatal("interrupted operation changed", err)
				}
				// A reboot can register the job before the explicit retry.
				// The intact login item allows booting out only this idle job.
				waiting := layout == "login"
				h.launch = func(ctx context.Context, args ...string) error {
					if waiting {
						switch strings.Join(args, " ") {
						case "print " + h.domain + "/" + macLabel:
							return nil
						case "bootout " + h.domain + " " + h.plist:
							waiting = false
							return nil
						}
					}
					return h.launchFake(ctx, args...)
				}
				if op == "install" {
					h.commandOK(true, pkg, "install", "--open", "--confirm")
					if row := h.expect("1.0.1", true); row["pending_operation"] != nil || row["pending_version"] != nil || h.starts != 1 {
						t.Fatal(row)
					}
					h.commandOK(false, h.root, "uninstall", "--yes")
				} else {
					h.commandOK(false, pkg, command...)
				}
				h.expect("", false)
				if waiting {
					t.Fatal("did not unregister the idle login item")
				}
				if line(filepath.Join(h.base, "saved")) != "keep" {
					t.Fatal("lost station data")
				}
				for _, dir := range []string{h.apps, filepath.Dir(h.plist)} {
					if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
						t.Fatal("residual component", files, err)
					}
				}
				h.commandOK(true, pkg, "install")
			})
		}
	}
}

func TestMacInterruptedConflict(t *testing.T) {
	for _, change := range []string{"both", "neither", "previous", "extra", "login", "journal", "alias", "missing-operation", "busy", "lock"} {
		t.Run(change, func(t *testing.T) {
			h, pkg, s := interruptedMac(t, "uninstall", "root")
			target := filepath.Join(h.apps, s.Pending.Slot)
			var err error
			switch change {
			case "both":
				err = os.Mkdir(target, 0700)
			case "neither":
				err = os.Rename(h.root, target+"-moved")
			case "previous":
				macFile(t, filepath.Join(h.apps, s.Previous.Slot), "keep", []byte("changed"), 0600)
			case "extra":
				macFile(t, h.root, "keep", []byte("changed"), 0600)
			case "login":
				macFile(t, filepath.Dir(h.plist), filepath.Base(h.plist), []byte("user"), 0600)
			case "journal":
				s.Pending.Hash = strings.Repeat("9", 64)
				err = h.save(s)
			case "missing-operation":
				s.Operation = ""
				err = h.save(s)
			case "alias":
				s.Pending.Slot = s.Previous.Slot
				err = h.save(s)
			case "busy", "lock":
				path := h.operationPath()
				if change == "busy" {
					path = filepath.Join(h.dir, "running.lock")
				}
				lock, e := stationowner.AcquireFile(path)
				if e != nil {
					t.Fatal(e)
				}
				defer lock.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = h.call(pkg, "", "uninstall", "--yes"); err == nil {
				t.Fatal("accepted invalid state")
			}
			for _, p := range []string{h.statePath(), filepath.Join(h.apps, s.Previous.Slot)} {
				if _, err = os.Lstat(p); err != nil {
					t.Fatal("removed original", err)
				}
			}
		})
	}
}

func TestMacInterruptedLoginItem(t *testing.T) {
	h := newMacHarness(t)
	pkg := macFixture(t, "1.0.0", nil)
	listen := h.listen
	h.listen = func(network, address string) (net.Listener, error) {
		macFile(t, filepath.Dir(h.plist), filepath.Base(h.plist), []byte("user"), 0600)
		return listen(network, address)
	}
	if _, err := h.call(pkg, "", "install"); err == nil || line(h.plist) != "user" {
		t.Fatal("overwrote login item", err)
	}
	h.listen = listen
	if _, err := h.call(pkg, "", "install"); !errors.Is(err, errMacConflict) || line(h.plist) != "user" {
		t.Fatal("adopted changed login item", err)
	}
	if err := os.Remove(h.plist); err != nil {
		t.Fatal(err)
	}
	h.commandOK(true, pkg, "install")
	h.expect("1.0.0", true)
}

func TestMacInterruptedDeparture(t *testing.T) {
	for _, action := range []string{"keep", "remove"} {
		t.Run(action, func(t *testing.T) {
			h, pkg, state := interruptedMac(t, "leave-center", "login")
			if h.statusRow()["pending_operation"] != "leave-center" {
				t.Fatal("missing uncertainty")
			}
			if _, err := h.call(pkg, "", "uninstall", "--yes", "--leave-center"); err == nil || !strings.Contains(err.Error(), "未确认") {
				t.Fatal(err)
			}
			var msg strings.Builder
			if _, _, err := h.command(t.Context(), pkg, []string{"uninstall", "--confirm"}, strings.NewReader("leave\n"), &msg); err != nil || !strings.Contains(msg.String(), "service start") {
				t.Fatal(err, msg.String())
			}
			if after, e := h.load(); e != nil || after != state {
				t.Fatal("did not retain uncertainty", e)
			}
			if action == "keep" {
				lock, err := stationowner.AcquireWeb(h.base)
				if err != nil {
					t.Fatal(err)
				}
				_, err = h.call(pkg, "", "service", "start")
				lock.Close()
				if !errors.Is(err, errMacRunning) || h.statusRow()["pending_operation"] != "leave-center" {
					t.Fatal("lost interrupted departure while busy", err)
				}
				h.commandOK(true, h.root, "service", "start")
				if h.expect("1.0.1", true)["pending_operation"] != nil {
					t.Fatal("still pending")
				}
			} else {
				h.commandOK(false, pkg, "uninstall", "--confirm")
				h.expect("", false)
			}
		})
	}
}

func TestMacUnmarkedInstallConflict(t *testing.T) {
	h, pkg, _ := interruptedMac(t, "install", "root")
	if err := os.Remove(h.statePath()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.call(pkg, "", "install"); !errors.Is(err, errMacConflict) {
		t.Fatal("adopted unmarked directory", err)
	}
	if _, err := os.Stat(h.root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(h.plist); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published unmarked login item")
	}
}

func TestMacInstallerResumeUninstall(t *testing.T) {
	for _, layout := range []string{"slot", "root", "login"} {
		t.Run(layout, func(t *testing.T) {
			h, pkg, _ := interruptedMac(t, "uninstall", layout)
			different := macFixture(t, "1.0.1", func(root string) { macFile(t, root, "index.html", []byte("other"), 0600) })
			if _, err := h.call(different, "", "uninstall", "--resume"); !errors.Is(err, errMacConflict) {
				t.Fatal("accepted another installer", err)
			}
			h.commandOK(false, pkg, "uninstall", "--resume")
			h.expect("", false)
			h.commandOK(true, pkg, "install")
			if _, err := h.call(pkg, "", "uninstall", "--resume"); err == nil {
				t.Fatal("started a new uninstall")
			}
			h.expect("1.0.1", true)
			h.commandOK(false, h.root, "uninstall", "--yes")
		})
	}
}
