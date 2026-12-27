package stationtitanx

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"

	"decklab/mcp-gateway/internal/strictjson"
)

// MacWorker only considers the pair shipped with this station. The personal
// Edge uses the adjacent case-cli. Neither a system binary nor a component from
// a previous installation is a fallback for a damaged or partial extraction.
func MacWorker(root, version string) string {
	if !filepath.IsAbs(root) || version == "" {
		return ""
	}
	metadata := installation(root)
	files := obj(metadata["titanx_files"])
	if metadata["profile"] != "macos-complete" || metadata["platform"] != "darwin-arm64" || metadata["version"] != version ||
		metadata["titanx_worker"] != true || len(files) != 2 {
		return ""
	}
	folder := filepath.Join(root, "titanx")
	if info, err := os.Lstat(folder); err != nil || !info.IsDir() {
		return ""
	}
	data, err := strictjson.Decode(readRegular(filepath.Join(folder, "manifest.json"), maxManifest))
	doc := obj(data)
	packaged := obj(doc["files"])
	if err != nil || len(doc) != 5 || num(doc["schema"]) != 1 || doc["platform"] != "darwin-arm64" ||
		doc["component"] != "titanx" || doc["edition"] != "internal" || len(packaged) != 2 {
		return ""
	}
	for _, name := range []string{"edge", "case-cli"} {
		expected := str(files[name])
		if !checksum.MatchString(expected) || packaged[name] != expected ||
			!macProgram(filepath.Join(folder, name), expected) {
			return ""
		}
	}
	return filepath.Join(folder, "edge")
}

func macProgram(path, expected string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || info.Size() > maxArchive {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	if current, err := file.Stat(); err != nil || !os.SameFile(current, info) {
		return false
	}
	var b [64]byte
	if _, err = file.ReadAt(b[:], 0); err != nil || binary.LittleEndian.Uint32(b[:]) != 0xfeedfacf ||
		binary.LittleEndian.Uint32(b[4:]) != 0x0100000c || binary.LittleEndian.Uint32(b[12:]) != 2 {
		return false
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(file, maxArchive+1))
	return err == nil && n == info.Size() && hex.EncodeToString(sum.Sum(nil)) == expected
}
