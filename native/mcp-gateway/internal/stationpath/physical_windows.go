package stationpath

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"
)

func ordinaryName(name string) bool {
	if name == "" || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || strings.ContainsAny(name, "\\/:*?\"<>|") {
		return false
	}
	for _, r := range name {
		if r < ' ' {
			return false
		}
	}
	return true
}

// Only a drive or a conventional UNC share can be the root. Check syntax
// before accessing the filesystem, especially for device namespaces.
func physicalRoot(path string) string {
	if !utf8.ValidString(path) {
		return ""
	}
	volume := filepath.VolumeName(path)
	if len(volume) == 2 && volume[1] == ':' && len(path) > 2 && path[2] == '\\' {
		if c := volume[0]; 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' {
			return path[:3]
		}
	}
	unc, ok := strings.CutPrefix(volume, "\\\\")
	host, share, found := strings.Cut(unc, "\\")
	if !ok || !found || !ordinaryName(host) || !ordinaryName(share) ||
		strings.EqualFold(share, "pipe") || strings.EqualFold(share, "mailslot") {
		return ""
	}
	return volume
}

func reparsePoint(info os.FileInfo) bool {
	attr, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || attr.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// Regular checks one Lstat result without opening an ephemeral file.
func Regular(info os.FileInfo) bool {
	return info.Mode().IsRegular() && !reparsePoint(info)
}

func physicalPath(path string) bool {
	root := physicalRoot(path)
	if root == "" {
		return false
	}
	relative := strings.TrimPrefix(path[len(root):], "\\")
	if relative != "" {
		if !filepath.IsLocal(relative) {
			return false
		}
		for name := range strings.SplitSeq(relative, "\\") {
			if !ordinaryName(name) {
				return false
			}
		}
	}
	// EvalSymlinks expands short names and changes case even without a
	// link. Check each component before descending so a junction cannot
	// hide behind an otherwise ordinary final file.
	for {
		info, err := os.Lstat(root)
		if err != nil {
			return false
		}
		if reparsePoint(info) {
			return false
		}
		if relative == "" {
			return info.IsDir() || info.Mode().IsRegular()
		}
		if !info.IsDir() {
			return false
		}
		name, rest, _ := strings.Cut(relative, "\\")
		root, relative = filepath.Join(root, name), rest
	}
}
