// Package stationtitanx integrates a standalone station with the optional
// TitanX Edge worker. DeckLab issues the local worker grants.
package stationtitanx

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationrelease"
	"decklab/mcp-gateway/internal/strictjson"
)

type object = map[string]any

const (
	manifest    = "component-manifest.json"
	edge        = "edge.exe"
	cli         = "shell/usr/libexec/decklab/titanx/case-cli"
	maxArchive  = 512 << 20
	maxManifest = 2 << 20
)

var (
	invalidBundle  = errors.New("TitanX 组件文件、执行架构或清单无效")
	missingStation = errors.New("TitanX 组件需要同版本的内部工位")
	badDigest      = errors.New("TitanX 组件 SHA-256 与发布记录不一致")
	installed      = errors.New("此工位已安装 TitanX 组件")
	reservedName   = regexp.MustCompile(`(?i)^(?:CON|PRN|AUX|NUL|CONIN\$|CONOUT\$|(?:COM|LPT)[0-9¹²³])$`)
	checksum       = regexp.MustCompile("^[a-f0-9]{64}$")
)

func str(v any) string { s, _ := v.(string); return s }
func obj(v any) object { m, _ := v.(object); return m }
func num(v any) int64 {
	n, ok := v.(json.Number)
	if ok {
		if i, e := n.Int64(); e == nil {
			return i
		}
	}
	return -1
}
func componentFiles(raw []byte, version string, earlier bool) object {
	doc, e := strictjson.Decode(raw)
	m := obj(doc)
	v := str(m["version"])
	if e != nil || len(m) != 6 || num(m["schema"]) != 1 || m["component"] != "titanx" || m["platform"] != "windows-amd64" || m["edition"] != "internal" || !stationrelease.ValidVersion(v) || !stationrelease.ValidVersion(version) {
		return nil
	}
	if v != version {
		if !earlier {
			return nil
		}
		target := strings.Split(version, ".")
		for i, s := range strings.Split(v, ".") {
			a, _ := strconv.Atoi(s)
			b, _ := strconv.Atoi(target[i])
			if a > b {
				return nil
			}
			if a < b {
				break
			}
		}
	}
	return obj(m["files"])
}
func safeName(name string) bool {
	if name != edge && name != cli && name != manifest && !strings.HasPrefix(name, "shell/usr/bin/") && !strings.HasPrefix(name, "shell/etc/") && !strings.HasPrefix(name, "shell/usr/share/licenses/") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		first, _, _ := strings.Cut(part, ".")
		if part == "" || strings.TrimRight(part, " .") != part || reservedName.MatchString(strings.TrimRight(first, " ")) || strings.ContainsAny(part, "<>:\"\\|?*") || strings.ContainsFunc(part, func(r rune) bool { return r < 32 }) {
			return false
		}
	}
	return true
}
func inspectPE(r io.Reader) bool {
	var b [64]byte
	if _, e := io.ReadFull(r, b[:]); e != nil || string(b[:2]) != "MZ" {
		return false
	}
	off := binary.LittleEndian.Uint32(b[60:])
	if off < 64 || off > 16<<20 {
		return false
	}
	if _, e := io.CopyN(io.Discard, r, int64(off)-64); e != nil {
		return false
	}
	_, e := io.ReadFull(r, b[:6])
	return e == nil && string(b[:6]) == "PE\x00\x00\x64\x86"
}
func copyComponent(z *zip.File, root *os.Root, expected string) error {
	input, e := z.Open()
	if e != nil {
		return invalidBundle
	}
	defer input.Close()
	name := filepath.FromSlash(z.Name)
	if e = root.MkdirAll(filepath.Dir(name), 0700); e != nil {
		return invalidBundle
	}
	output, e := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if e != nil {
		return invalidBundle
	}
	defer output.Close()
	hash := sha256.New()
	r := io.TeeReader(io.LimitReader(input, int64(z.UncompressedSize64)+1), io.MultiWriter(hash, output))
	if (z.Name == edge || z.Name == cli || z.Name == "shell/usr/bin/sh.exe") && !inspectPE(r) {
		return invalidBundle
	}
	if _, e = io.Copy(io.Discard, r); e != nil || output.Sync() != nil || fmt.Sprintf("%x", hash.Sum(nil)) != expected {
		return invalidBundle
	}
	return output.Close()
}
func extract(archive, stage, version, digest string) error {
	f, e := os.Open(archive)
	if e != nil {
		return invalidBundle
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxArchive {
		return invalidBundle
	}
	hash := sha256.New()
	if _, e = io.Copy(hash, io.LimitReader(f, maxArchive+1)); e != nil || fmt.Sprintf("%x", hash.Sum(nil)) != strings.ToLower(digest) {
		return badDigest
	}
	bundle, e := zip.NewReader(f, info.Size())
	if e != nil || len(bundle.File) < 2 || len(bundle.File) > 8192 {
		return invalidBundle
	}
	files := map[string]*zip.File{}
	seen := map[string]bool{}
	var total uint64
	for _, z := range bundle.File {
		key := strings.ToLower(z.Name)
		if z.UncompressedSize64 > maxArchive-total || seen[key] || !z.Mode().IsRegular() || !safeName(z.Name) {
			return invalidBundle
		}
		seen[key] = true
		total += z.UncompressedSize64
		files[z.Name] = z
	}
	for _, name := range []string{manifest, cli, edge, "shell/usr/bin/sh.exe", "shell/usr/bin/msys-2.0.dll", "shell/usr/bin/ln.exe", "shell/usr/bin/tar.exe", "shell/usr/bin/gzip.exe", "shell/usr/bin/mktemp.exe", "shell/usr/bin/base64.exe"} {
		if files[name] == nil {
			return invalidBundle
		}
	}
	if files[manifest].UncompressedSize64 > maxManifest {
		return invalidBundle
	}
	in, e := files[manifest].Open()
	if e != nil {
		return invalidBundle
	}
	raw, e := io.ReadAll(io.LimitReader(in, maxManifest+1))
	in.Close()
	if e != nil || len(raw) > maxManifest {
		return invalidBundle
	}
	checks := componentFiles(raw, version, false)
	delete(files, manifest)
	if len(checks) != len(files) {
		return invalidBundle
	}
	root, e := os.OpenRoot(stage)
	if e != nil {
		return invalidBundle
	}
	defer root.Close()
	for name, z := range files {
		digest := str(checks[name])
		if !checksum.MatchString(digest) || copyComponent(z, root, digest) != nil {
			return invalidBundle
		}
	}
	return root.WriteFile(manifest, raw, 0600)
}
func readRegular(path string, limit int64) []byte {
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil
	}
	file, e := os.Open(path)
	if e != nil {
		return nil
	}
	defer file.Close()
	if current, err := file.Stat(); err != nil || !os.SameFile(info, current) {
		return nil
	}
	raw, e := io.ReadAll(io.LimitReader(file, limit+1))
	if e != nil || int64(len(raw)) > limit {
		return nil
	}
	return raw
}
func installation(root string) object {
	raw := readRegular(filepath.Join(root, "installation.json"), 65536)
	doc, _ := strictjson.Decode(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
	return obj(doc)
}
func internalStation(root, version string, metadata object, allowComplete bool) bool {
	if metadata["profile"] != "station" && !(allowComplete && metadata["profile"] == "complete") || metadata["titanx_worker"] == true {
		return false
	}
	c, e := stationrelease.Open(filepath.Join(root, "_internal"), version)
	return e == nil && c.Internal() && strings.TrimSpace(string(readRegular(filepath.Join(root, "package-version.txt"), 128))) == version
}
func InstallWindows(archive, root, version, digest string) error {
	if !internalStation(root, version, installation(root), false) {
		return missingStation
	}
	if !checksum.MatchString(strings.ToLower(digest)) {
		return badDigest
	}
	target := filepath.Join(root, "titanx-component")
	for _, path := range []string{target, filepath.Join(root, "titanx", edge)} {
		if _, e := os.Lstat(path); !errors.Is(e, os.ErrNotExist) {
			return installed
		}
	}
	stage, e := os.MkdirTemp(root, ".decklab-titanx-*")
	if e != nil {
		return invalidBundle
	}
	defer os.RemoveAll(stage)
	if e = extract(archive, stage, version, digest); e != nil {
		return e
	}
	if os.Rename(stage, target) != nil {
		return invalidBundle
	}
	return nil
}
func WindowsWorker(root, version string) string {
	metadata := installation(root)
	bundled := metadata["titanx_worker"] == true
	if !bundled && !internalStation(root, version, metadata, true) {
		return ""
	}
	for _, folder := range []string{"titanx", "titanx-component"} {
		dir := filepath.Join(root, folder)
		if info, e := os.Lstat(dir); e != nil || !info.IsDir() {
			continue
		}
		path := filepath.Join(dir, edge)
		if info, e := os.Lstat(path); e != nil || !info.Mode().IsRegular() {
			continue
		}
		if bundled && folder == "titanx" {
			return path
		}
		if !bundled {
			files := componentFiles(readRegular(filepath.Join(dir, manifest), maxManifest), version, true)
			if checksum.MatchString(str(files[edge])) {
				return path
			}
		}
	}
	return ""
}
func LinuxWorker(root string) string {
	for _, folder := range []string{"usr/libexec/decklab/titanx", "var/lib/decklab-titanx-runtime"} {
		path := filepath.Join(root, folder, "edge")
		if info, e := os.Lstat(path); e == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return path
		}
	}
	return ""
}

// SupportsPersonal checks the same backend identifier that the worker parser
// accepts. Upgrades can retain an older lab-only component. Never run a second
// worker or change the active profile to probe its capabilities.
func SupportsPersonal(path string) bool {
	const marker = "decklab-personal"
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxArchive {
		return false
	}
	buf := make([]byte, 64<<10)
	keep := 0
	for {
		n, err := io.ReadFull(file, buf[keep:])
		block := buf[:keep+n]
		if bytes.Contains(block, []byte(marker)) {
			return true
		}
		if err != nil {
			return false
		}
		keep = copy(buf, block[len(block)-len(marker)+1:])
	}
}
