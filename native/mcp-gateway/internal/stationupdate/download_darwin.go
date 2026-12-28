package stationupdate

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationrelease"
)

var errMacDownload = errors.New("无法核实上次更新的临时文件。已保留原文件，请检查工位数据目录中的 .macos/download.active")
var macDownloadDir = regexp.MustCompile(`^download-[0-9]+$`)

// The exclusive operation lock covers both Web and CLI downloads. Remember
// only this operation's scratch space before writing package bytes. A later
// explicit update can reclaim it even if the downloader was killed.
func (m *macStation) beginDownload(version string) (string, error) {
	if !stationrelease.ValidVersion(version) {
		return "", errVersion
	}
	if err := m.discardDownload(); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(m.dir, "download-")
	if err != nil {
		return "", err
	}
	ref := filepath.Base(dir) + "\n" + version
	if err = stationowner.ReplacePrivate(filepath.Join(m.dir, "download.active"), []byte(ref), nil); err != nil {
		_ = os.Remove(dir)
		return "", err
	}
	return dir, nil
}

// Never sweep by prefix or recursively delete an interrupted directory.
// Prepared blobs and offline packages live outside this scratch space.
func (m *macStation) discardDownload() error {
	marker := filepath.Join(m.dir, "download.active")
	raw, err := stationowner.ReadPrivate(marker, 128)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	slot, version, ok := strings.Cut(string(raw), "\n")
	if err != nil || !ok || !macDownloadDir.MatchString(slot) || !stationrelease.ValidVersion(version) ||
		trusted(marker, false, os.Getuid()) != nil {
		return errMacDownload
	}
	dir := filepath.Join(m.dir, slot)
	if err = trusted(dir, true, os.Getuid()); errors.Is(err, os.ErrNotExist) {
		return os.Remove(marker)
	}
	if err != nil {
		return errMacDownload
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	name := filename("darwin", "", version)
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	names, err := d.Readdirnames(2)
	_ = d.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	// A pre-DMG release can have left its single, versioned ZIP here.
	if len(names) == 1 && names[0] == "decklab-"+version+"-macos-arm64-complete.zip" {
		name = names[0]
	}
	if len(names) > 1 || len(names) == 1 && names[0] != name {
		return errMacDownload
	}
	fi, err := root.Lstat(name)
	if err == nil {
		if !privateMacFile(fi, 512<<20) {
			return errMacDownload
		}
		if err = root.Remove(name); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = os.Remove(dir); err != nil {
		return err
	}
	return os.Remove(marker)
}

func privateMacFile(fi os.FileInfo, limit int64) bool {
	stat, ok := fi.Sys().(*syscall.Stat_t)
	return ok && fi.Mode().IsRegular() && fi.Mode().Perm()&0077 == 0 && fi.Size() <= limit && stat.Nlink == 1 && int(stat.Uid) == os.Getuid()
}
