package stationupdate

import (
	"debug/pe"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"decklab/mcp-gateway/internal/stationrelease"
)

const (
	desktopExe      = "decklab-mcp-worker.exe"
	desktopPrefix   = "_internal/desktop-runtime/worker/"
	sdkPrefix       = "_internal/desktop-runtime/freerdp/"
	desktopManifest = "component-manifest.json"
	runtimeManifest = "runtime-manifest.json"
)

// DesktopWorker accepts the bundled worker or a matching native addon. A
// complete station upgrade must never run an old side-loaded component.
func DesktopWorker(root, version string) string {
	if !stationrelease.ValidVersion(version) || version != line(filepath.Join(root, "package-version.txt")) {
		return ""
	}
	bundled := filepath.Join(root, desktopPrefix, desktopExe)
	if regular(bundled) {
		return bundled
	}
	dir := filepath.Join(root, "desktop-component")
	m := readObject(filepath.Join(dir, desktopManifest), 4<<20)
	edition := line(filepath.Join(root, "_internal", "release-edition.txt"))
	if !desktopHeader(m, version, edition) {
		return ""
	}
	path := filepath.Join(dir, desktopPrefix, desktopExe)
	if !regular(path) {
		return ""
	}
	hash, e := fileHash(path, 512<<20)
	if e != nil || hash != child(m, "files")[desktopPrefix+desktopExe] {
		return ""
	}
	return path
}
func desktopHeader(m object, version, edition string) bool {
	return len(m) == 6 && m["schema"] == json.Number("1") && m["component"] == "desktop" && m["platform"] == "windows-amd64" && m["version"] == version && (edition == "internal" || edition == "community") && m["edition"] == edition
}
func nativeWorker(dir string, files object) error {
	worker := filepath.Join(dir, desktopPrefix)
	record := readObject(filepath.Join(worker, runtimeManifest), 512<<10)
	sdk := readObject(filepath.Join(worker, sdkPrefix, runtimeManifest), 512<<10)
	if record["schema"] != json.Number("3") || record["role"] != "desktop-worker" || record["platform"] != "windows-amd64" || record["architecture"] != "amd64" || record["executable"] != desktopExe || sdk["schema"] != json.Number("1") || sdk["platform"] != "windows-amd64" || sdk["abi"] != json.Number("1") || sdk["wrapper"] != "decklab-freerdp.dll" {
		return errArchive
	}
	entries := child(record, "files")
	libs := child(sdk, "files")
	if len(entries) != len(files)-1 || len(entries) != len(libs)+4 || libs["decklab-freerdp.dll"] == nil {
		return errArchive
	}
	for _, name := range []string{desktopExe, "third-party/Go-LICENSE", "third-party/Go-PATENTS", sdkPrefix + runtimeManifest} {
		if entries[name] == nil {
			return errArchive
		}
	}
	for name := range entries {
		row := child(entries, name)
		if !validPath(name) || !digestPattern.MatchString(get(row, "sha256")) || files[desktopPrefix+name] != row["sha256"] {
			return errArchive
		}
		if relative, ok := strings.CutPrefix(name, sdkPrefix); ok && relative != runtimeManifest && get(child(libs, relative), "sha256") != row["sha256"] {
			return errArchive
		}
		if name == desktopExe || strings.HasSuffix(strings.ToLower(name), ".dll") {
			image, e := pe.Open(filepath.Join(worker, filepath.FromSlash(name)))
			if e != nil {
				return errArchive
			}
			machine := image.Machine
			image.Close()
			if machine != pe.IMAGE_FILE_MACHINE_AMD64 {
				return errArchive
			}
		}
	}
	for name := range libs {
		if entries[sdkPrefix+name] == nil {
			return errArchive
		}
	}
	return nil
}
func (s *Service) desktopArchive(archive, sha string) error {
	if s.Platform != "windows" || !s.Needed("desktop") || line(filepath.Join(s.Root, "package-version.txt")) != s.Version {
		return errComponent
	}
	dst := filepath.Join(s.Root, "desktop-component")
	if _, e := os.Lstat(dst); !os.IsNotExist(e) {
		return errComponent
	}
	stage, e := os.MkdirTemp(s.Root, ".desktop-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	f, e := verified(archive, sha, stage, 512<<20)
	if e != nil {
		return e
	}
	defer discard(f)
	bundle, e := openBundle(f, desktopManifest, 20000, 1<<30, 4<<20)
	if e != nil {
		return e
	}
	edition := "community"
	if s.channel.Internal() {
		edition = "internal"
	}
	if !desktopHeader(bundle.manifest, s.Version, edition) {
		return errVersion
	}
	for name := range bundle.entries {
		lower := strings.ToLower(name)
		if !strings.HasPrefix(name, desktopPrefix) || strings.Contains(lower, "python") || strings.HasPrefix(filepath.Ext(lower), ".py") {
			return errArchive
		}
	}
	dir := filepath.Join(stage, "desktop-component")
	if e = bundle.extract(dir); e != nil {
		return e
	}
	if e = nativeWorker(dir, child(bundle.manifest, "files")); e != nil {
		return e
	}
	if e = write(filepath.Join(dir, desktopManifest), bundle.manifest); e != nil {
		return e
	}
	return os.Rename(dir, dst)
}
