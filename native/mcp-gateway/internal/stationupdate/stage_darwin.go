package stationupdate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"decklab/mcp-gateway/internal/stationowner"
)

// A staged copy has an expected digest before the first file is written.
// Read-only verification never accepts a subset, including after a crash.
type macStage struct {
	dir, marker string
	menu        macMenuFiles
	menuID      uint64
}

// Keep a half-written file distinct from any file named by the package.
func macWriting(slot string) string { return slot + ".writing" }

func (m *macStation) stagePath() string { return filepath.Join(m.dir, "stage.active") }

// The staging directory is created by MkdirTemp. Keep its file ID too:
// a folder later created at the same path is not ours to remove.
func macStageID(fi os.FileInfo) uint64 {
	if fi == nil || !fi.IsDir() || fi.Mode().Perm() != 0700 {
		return 0
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return 0
	}
	return st.Ino
}

func (dst macStage) record(hash string) error {
	info, err := os.Lstat(dst.dir)
	if err != nil {
		return err
	}
	id := macStageID(info)
	if id == 0 {
		return errMacConflict
	}
	ref := fmt.Sprintf("%s\n%d\n%s", filepath.Base(dst.dir), id, hash)
	if dst.menuID != 0 {
		ref += fmt.Sprintf("\n%d\n%s", dst.menuID, strings.Join(dst.menu.hashes(), ":"))
	}
	return stationowner.ReplacePrivate(dst.marker, []byte(ref), nil)
}

// Under the operation lock, only reclaim the interrupted copy we recorded.
// A slot can subsequently have become a pending install or rollback copy.
// Changed files are left in place. Never enumerate the user's Applications.
func (m *macStation) clearStage() error {
	marker := m.stagePath()
	ref, err := stationowner.ReadPrivate(marker, 640)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	slot, rest, ok := strings.Cut(string(ref), "\n")
	file, hash, found := strings.Cut(rest, "\n")
	hash, extra, hasMenu := strings.Cut(hash, "\n")
	var menuID uint64
	var menuHashes []string
	if hasMenu {
		v, sum, _ := strings.Cut(extra, "\n")
		var parseErr error
		menuID, parseErr = strconv.ParseUint(v, 10, 64)
		menuHashes = strings.Split(sum, ":")
		if parseErr != nil || menuID == 0 || !digestPattern.MatchString(hash) || len(menuHashes) != len(macMenuNames) ||
			slices.ContainsFunc(menuHashes, func(s string) bool { return !digestPattern.MatchString(s) }) {
			return errMacConflict
		}
	}
	id, e := strconv.ParseUint(file, 10, 64)
	if err != nil || !ok || !found || e != nil || id == 0 || !macSlot.MatchString(slot) || hash != "" && hash != "dmg" && !digestPattern.MatchString(hash) || trusted(marker, false, os.Getuid()) != nil {
		return errMacConflict
	}
	state, err := m.load()
	if err != nil {
		return err
	}
	if slot == state.Previous.Slot || slot == state.Pending.Slot {
		return os.Remove(marker)
	}
	path := filepath.Join(m.apps, slot)
	if hasMenu {
		menu, _ := os.Lstat(path + ".menu")
		if macStageID(menu) == menuID {
			if _, check := macMenuTree(path+".menu", menuHashes); check == nil {
				if err := os.RemoveAll(path + ".menu"); err != nil {
					return err
				}
			}
		}
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	case macStageID(info) != id:
		// The original slot was replaced or is no longer private.
	case hash == "dmg":
		if err := (macStage{dir: path}).clearImage(); err != nil {
			return err
		}
		_ = os.Remove(path)
	case hash == "":
		// The archive check can be interrupted before it has a manifest.
		_ = os.Remove(path) // empty directory only
	default:
		root, err := os.OpenRoot(path)
		if err != nil {
			return err
		}
		raw, _, check := (macStage{}).contents(root.FS(), macWriting(slot))
		root.Close()
		current, _ := os.Lstat(path)
		if check == nil && digest(raw) == hash && macStageID(current) == id {
			if err = os.RemoveAll(path); err != nil {
				return err
			}
		}
	}
	return os.Remove(marker)
}
