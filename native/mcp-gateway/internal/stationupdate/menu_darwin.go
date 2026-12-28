package stationupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/stationrelease"
	"golang.org/x/sys/unix"
)

const (
	macMenuProgram = "Contents/MacOS/DeckLabMenu"
	macMenuLimit   = 32 << 20
)

// Keep this list identical to build_macos_dmg.zip_menu. Never extract a
// path supplied by a ZIP entry or copy an arbitrary installed application.
var macMenuNames = []string{
	"Contents/Info.plist", macMenuProgram, "Contents/_CodeSignature/CodeResources",
	"Contents/Resources/DeckLab.icns", "Contents/Resources/en.lproj/InfoPlist.strings",
	"Contents/Resources/zh-Hans.lproj/InfoPlist.strings",
}

type macMenuFiles map[string][]byte

func macMenuMode(name string) fs.FileMode {
	if name == macMenuProgram {
		return 0755
	}
	return 0644
}

// The ad-hoc signature is an integrity check, not an update authority.
// Pin every file, including resources, to the bytes checked at staging.
func (files macMenuFiles) hashes() []string {
	hashes := make([]string, len(macMenuNames))
	for i, name := range macMenuNames {
		hashes[i] = digest(files[name])
	}
	return hashes
}

func (files macMenuFiles) hash() string {
	return digest([]byte(strings.Join(files.hashes(), "")))
}

func (files macMenuFiles) unpack(raw []byte, expected string) error {
	if digest(raw) != expected {
		return errArchive
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(z.File) != len(macMenuNames) {
		return errArchive
	}
	left := uint64(macMenuLimit)
	for _, f := range z.File {
		name, ok := strings.CutPrefix(f.Name, "DeckLab.app/")
		if !ok || !slices.Contains(macMenuNames, name) || files[name] != nil || f.CreatorVersion>>8 != 3 ||
			f.ExternalAttrs>>16 != uint32(unix.S_IFREG|macMenuMode(name)) ||
			f.UncompressedSize64 == 0 || f.UncompressedSize64 > left {
			return errArchive
		}
		r, err := f.Open()
		if err != nil {
			return errArchive
		}
		data, err := io.ReadAll(io.LimitReader(r, int64(f.UncompressedSize64)+1))
		r.Close()
		if err != nil || uint64(len(data)) != f.UncompressedSize64 {
			return errArchive
		}
		files[name] = data
		left -= uint64(len(data))
	}
	return nil
}

func macMenuInventory(path string) (macMenuFiles, error) {
	return macMenuTree(path, nil)
}

// Accept incomplete files only for cleanup of an abandoned, inode-bound
// staging directory. Validate every completed file against the marker.
func macMenuTree(path string, partial []string) (macMenuFiles, error) {
	files := macMenuFiles{}
	writing := false
	left := int64(macMenuLimit)
	err := filepath.WalkDir(path, func(p string, entry fs.DirEntry, err error) error {
		if err != nil || trusted(p, entry.IsDir(), os.Getuid()) != nil {
			return errMacConflict
		}
		name, err := filepath.Rel(path, p)
		if err != nil {
			return errMacConflict
		}
		if entry.IsDir() {
			if name == "." || slices.ContainsFunc(macMenuNames, func(s string) bool { return strings.HasPrefix(s, name+"/") }) {
				return nil
			}
			return errMacConflict
		}
		st, err := entry.Info()
		if err != nil {
			return errMacConflict
		}
		if partial != nil && name == ".writing" && privateMacFile(st, macMenuLimit) {
			writing = true
			return nil
		}
		idx := slices.Index(macMenuNames, name)
		if idx < 0 || st.Sys().(*syscall.Stat_t).Nlink != 1 || st.Size() <= 0 || st.Size() > left ||
			st.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 ||
			(st.Mode()&0111 != 0) != (name == macMenuProgram) || name == macMenuProgram && st.Mode()&0100 == 0 {
			return errMacConflict
		}
		data, err := read(p, left)
		if err != nil || int64(len(data)) != st.Size() || partial != nil && digest(data) != partial[idx] {
			return errMacConflict
		}
		left -= st.Size()
		files[name] = data
		return nil
	})
	if err != nil || partial == nil && len(files) != len(macMenuNames) || writing && len(files) == len(macMenuNames) {
		return nil, errMacConflict
	}
	return files, nil
}

func macReadMenu(ctx context.Context, path, version, hash string) (macMenuFiles, error) {
	files, err := macMenuInventory(path)
	if err != nil || hash != "" && files.hash() != hash || len(files["Contents/Info.plist"]) > 64<<10 {
		return nil, errMacConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, err := macPlist(ctx, files["Contents/Info.plist"])
	if err != nil || info["CFBundleIdentifier"] != "io.decklab.menu" || info["CFBundleExecutable"] != "DeckLabMenu" ||
		info["CFBundlePackageType"] != "APPL" || info["LSUIElement"] != true ||
		info["CFBundleShortVersionString"] != version || info["CFBundleVersion"] != version ||
		!stationrelease.ValidVersion(version) || exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--strict", "--arch", "arm64", path).Run() != nil {
		return nil, errMacConflict
	}
	return files, nil
}

func (m *macStation) menuPath() string { return filepath.Join(m.apps, "DeckLab.app") }

// Use the same random slot as the station on the same volume. A hidden
// backup without the .app suffix does not register another login item.
func (m *macStation) menuSlot(ref macCopy) string { return filepath.Join(m.apps, ref.Slot+".menu") }

func (m *macStation) discardMenu(ref macCopy, hash string) error {
	if hash == "" {
		return nil
	}
	if !macSlot.MatchString(ref.Slot) {
		return errMacConflict
	}
	path := m.menuSlot(ref)
	if _, err := macReadMenu(context.Background(), path, ref.Version, hash); err != nil {
		return err
	}
	return os.RemoveAll(path)
}

func (dst *macStage) writeMenu(ctx context.Context, b macBundle) error {
	dir := dst.dir + ".menu"
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || macStageID(info) == 0 {
		return errMacConflict
	}
	dst.menuID = macStageID(info)
	if err := dst.record(b.hash); err != nil {
		_ = os.Remove(dir)
		return err
	}
	for _, name := range macMenuNames {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		writing := filepath.Join(dir, ".writing")
		f, err := os.OpenFile(writing, os.O_WRONLY|os.O_CREATE|os.O_EXCL, macMenuMode(name)&0700)
		if err != nil {
			return err
		}
		_, err = f.Write(dst.menu[name])
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		if err := unix.RenamexNp(writing, path, unix.RENAME_EXCL); err != nil {
			return err
		}
	}
	_, err = macReadMenu(ctx, dir, b.version, b.menu)
	return err
}

// Capture both identities while the old station is still available. A
// missing menu is an opt-out, including when rolling back a paired install.
func (m *macStation) planMenu(ctx context.Context, state *macState, next macBundle) error {
	target := next.menu
	if next.ref() == state.Previous {
		if _, err := os.Lstat(m.menuPath()); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		target = state.PreviousMenu
	}
	if target == "" {
		return nil
	}
	current, err := macReadMenu(ctx, m.menuPath(), state.Current.Version, state.Menu)
	if err != nil {
		return err
	}
	if _, err := macReadMenu(ctx, m.menuSlot(next.ref()), next.version, target); err != nil {
		return err
	}
	state.Menu, state.MenuExecutable = current.hash(), digest(current[macMenuProgram])
	state.PendingMenu = target
	return nil
}

// Run only at the Web + Agent readiness boundary. On recovery both
// orientations are possible: a crash after RENAME_SWAP and before the
// journal commit must reverse exactly the same pair, never an edited app.
func (m *macStation) exchangeMenu(state macState, restore bool) (string, error) {
	path, slot := m.menuPath(), m.menuSlot(state.Pending)
	from, to := state.Current.Version, state.Pending.Version
	now, then := state.Menu, state.PendingMenu
	if restore {
		if files, err := macMenuInventory(path); err == nil && files.hash() == now {
			return "", nil
		}
		// If the user removed or edited the installed menu while the new
		// station started, the intact candidate proves no swap took place.
		if files, err := macMenuInventory(slot); err == nil && files.hash() == then {
			return "", nil
		}
		from, to = to, from
		now, then = then, now
	}
	ctx := context.Background()
	next, err := macReadMenu(ctx, slot, to, then)
	if err != nil {
		return "", err
	}
	if _, err := macReadMenu(ctx, path, from, now); err != nil {
		return "", err
	}
	if err := unix.RenamexNp(slot, path, unix.RENAME_SWAP); err != nil {
		return "", err
	}
	return digest(next[macMenuProgram]), nil
}

// A pre-menu supervisor commits only the station. The issuing rollback
// command still owns the operation lock. Complete the pair only after a
// confirmed start and an exact match of both station copies on disk.
func (m *macStation) confirmMenuRollback(state macState, startErr error) error {
	disk, err := m.load()
	if err != nil || disk.Pending.Hash != "" || disk.Starting || disk.Operation != "" {
		return errors.Join(startErr, ErrUnconfirmed)
	}
	if startErr != nil {
		if disk.Menu == "" && disk.Current == state.Current && disk.Previous == state.Previous {
			state.PendingMenu = ""
			return errors.Join(startErr, m.save(state))
		}
		return startErr
	}
	current, previous := state.Previous, state.Current
	current.Slot, previous.Slot = previous.Slot, current.Slot
	if disk.Current != current || disk.Previous != previous {
		return ErrUnconfirmed
	}
	if disk.Menu == "" {
		state.Pending = state.Previous
		return m.finish(state)
	}
	if disk.Menu != state.PendingMenu || disk.PreviousMenu != state.Menu {
		return ErrUnconfirmed
	}
	return nil
}
