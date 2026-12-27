package stationboard

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"decklab/mcp-gateway/internal/stationrelease"
	"decklab/mcp-gateway/internal/strictjson"
)

// The full Mac distribution carries optional drivers for this version.
// Preview bundles have no driver catalog and must not request x86 packages.
func driversAvailable(version string) bool {
	if runtime.GOOS != "darwin" {
		return true
	}
	exe, err := os.Executable()
	if err != nil || !stationrelease.ValidVersion(version) {
		return false
	}
	root := filepath.Dir(exe)
	for _, p := range plugins {
		if !installed(filepath.Join(root, "drivers", p.macName(version))) {
			return false
		}
	}
	return installed(filepath.Join(root, "bundle-manifest.json"))
}

func (p plugin) macName(version string) string {
	return "decklab-" + p.id + "-" + version + "-darwin-arm64.tar.gz"
}

func macDriverBinary(data []byte) bool {
	return len(data) >= 32 && binary.LittleEndian.Uint32(data) == 0xfeedfacf &&
		binary.LittleEndian.Uint32(data[4:]) == 0x0100000c && binary.LittleEndian.Uint32(data[12:]) == 2
}

func bundleFile(dir *os.Root, path string, limit int64) ([]byte, error) {
	fi, err := dir.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > limit {
		return nil, errInstall
	}
	f, err := dir.Open(path)
	if err != nil {
		return nil, errInstall
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != fi.Size() {
		return nil, errInstall
	}
	return data, nil
}

func (p plugin) macArchive(root, version string) (stationrelease.Package, []byte, error) {
	var pkg stationrelease.Package
	if !stationrelease.ValidVersion(version) {
		return pkg, nil, errInstall
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return pkg, nil, errInstall
	}
	defer dir.Close()
	if fi, err := dir.Lstat("drivers"); err != nil || !fi.IsDir() {
		return pkg, nil, errInstall
	}
	inventory, err := bundleFile(dir, "bundle-manifest.json", 4<<20)
	if err != nil {
		return pkg, nil, errInstall
	}
	v, err := strictjson.Decode(inventory)
	doc, _ := v.(object)
	files, _ := doc["files"].(object)
	path := "drivers/" + p.macName(version)
	entry, _ := files[path].(object)
	n, _ := entry["size"].(json.Number)
	size, e := n.Int64()
	if err != nil || doc["schema"] != json.Number("1") || doc["scope"] != "complete-distribution-files" ||
		e != nil || size <= 0 || size > 2*maxFile {
		return pkg, nil, errInstall
	}
	data, err := bundleFile(dir, path, size)
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if err != nil || int64(len(data)) != size || entry["sha256"] != digest {
		return pkg, nil, errInstall
	}
	return stationrelease.Package{Name: p.macName(version), SHA256: digest, Size: size}, data, nil
}
