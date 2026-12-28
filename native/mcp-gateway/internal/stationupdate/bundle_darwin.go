package stationupdate

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"decklab/mcp-gateway/internal/stationfleet"
	"golang.org/x/sys/unix"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	macManifest    = "bundle-manifest.json"
	maxMacManifest = 4 << 20
	maxMacFiles    = 16384
	maxMacSize     = 2 << 30
)

type macBundle struct {
	dir, hash, version, channel string
	menu                        string // staged, verified menu inventory, outside the immutable station tree
}

// An explicit offline archive and the channel's download must go through the
// same digest check. A bundle manifest describes the files; it is not a
// substitute for the separately supplied archive digest.
func (dst macStage) archive(ctx context.Context, archive, sha string) (macBundle, error) {
	var f *os.File
	var err error
	var info object
	if strings.EqualFold(filepath.Ext(archive), ".dmg") {
		f, info, err = dst.image(ctx, archive, sha)
	} else {
		// Preserve separately checksummed ZIPs from earlier releases.
		f, err = verified(archive, sha, dst.dir, 512<<20)
	}
	if err != nil {
		return macBundle{}, err
	}
	defer discard(f)
	if err = ctx.Err(); err != nil {
		return macBundle{}, err
	}
	b, err := dst.unpack(f)
	if err == nil && info != nil && (b.hash != info["DeckLabManifestSHA256"] ||
		b.version != info["CFBundleShortVersionString"] ||
		line(filepath.Join(b.dir, "release-edition.txt")) != info["DeckLabEdition"]) {
		return macBundle{}, errVersion
	}
	return b, err
}

func (dst macStage) unpack(f *os.File) (macBundle, error) {
	fi, err := f.Stat()
	if err != nil {
		return macBundle{}, err
	}
	z, err := zip.NewReader(f, fi.Size())
	if err != nil || len(z.File) > maxMacFiles {
		return macBundle{}, errArchive
	}
	// zip.Reader's fs.FS view normalizes paths and synthesizes directories.
	// Check the original names, file types and sizes before using that view.
	left := uint64(maxMacSize)
	seen := map[string]bool{}
	for _, entry := range z.File {
		name, ok := strings.CutPrefix(entry.Name, "DeckLab/")
		if !ok || !validPath(name) || seen[name] || !entry.Mode().IsRegular() || entry.UncompressedSize64 > left {
			return macBundle{}, errArchive
		}
		seen[name] = true
		left -= entry.UncompressedSize64
	}
	src, err := fs.Sub(z, "DeckLab")
	if err != nil {
		return macBundle{}, errArchive
	}
	return dst.files(src)
}

// macDirectory verifies an unpacked distribution or copies it into an empty,
// private staging directory. No program in it runs during this pass.
func macDirectory(src, dir string) (macBundle, error) {
	return macStage{dir: dir}.directory(src)
}

func (dst macStage) directory(src string) (macBundle, error) {
	dir := dst.dir
	info, err := os.Lstat(src)
	if err != nil || !info.IsDir() {
		return macBundle{}, errArchive
	}
	root, err := os.OpenRoot(src)
	if err != nil {
		return macBundle{}, err
	}
	defer root.Close()
	if dir == "" {
		b, err := dst.files(root.FS())
		if err != nil {
			return macBundle{}, err
		}
		return macIdentity(src, b.hash)
	}
	return dst.files(root.FS())
}

func (dst macStage) files(src fs.FS) (macBundle, error) {
	raw, missing, err := dst.contents(src, "")
	if err != nil {
		return macBundle{}, err
	}
	if missing != 0 {
		return macBundle{}, errArchive
	}
	sum := digest(raw)
	if dst.dir == "" {
		return macBundle{hash: sum}, nil
	}
	return macIdentity(dst.dir, sum)
}

// Return the outstanding file count separately so interrupted copies can
// be checked for cleanup without making them usable as programs.
func (dst macStage) contents(src fs.FS, interrupted string) ([]byte, int, error) {
	dir := dst.dir
	st, err := fs.Lstat(src, macManifest)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxMacManifest {
		return nil, 0, errArchive
	}
	reader, err := src.Open(macManifest)
	if err != nil {
		return nil, 0, errArchive
	}
	raw, err := io.ReadAll(io.LimitReader(reader, maxMacManifest+1))
	reader.Close()
	doc := decode(raw)
	files := child(doc, "files")
	if err != nil || int64(len(raw)) != st.Size() || doc["schema"] != json.Number("1") ||
		doc["scope"] != "complete-distribution-files" || len(files) == 0 || len(files) >= maxMacFiles {
		return nil, 0, errArchive
	}
	dirs, names := map[string]bool{".": true}, map[string]string{}
	fold := cases.Fold()
	key := func(name string) string { return fold.String(norm.NFD.String(name)) }
	for name := range files {
		if !validPath(name) || names[key(name)] != "" || key(name) == key(macManifest) || key(strings.SplitN(name, "/", 2)[0]) == "data" {
			return nil, 0, errArchive
		}
		names[key(name)] = name
		for part := path.Dir(name); !dirs[key(part)]; part = path.Dir(part) {
			dirs[key(part)] = true
		}
	}
	if dir != "" {
		if dst.marker != "" {
			if err := dst.record(digest(raw)); err != nil {
				return nil, 0, err
			}
		}
		mf, err := os.OpenFile(filepath.Join(dir, macManifest), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			return nil, 0, err
		}
		_, err = mf.Write(raw)
		if err = errors.Join(err, mf.Close()); err != nil {
			return nil, 0, err
		}
	}
	writing := false
	left := int64(maxMacSize)
	err = fs.WalkDir(src, ".", func(name string, entry fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		keyName := key(name)
		if entry.IsDir() && dirs[keyName] {
			return nil
		}
		info, e := entry.Info()
		if e != nil || !info.Mode().IsRegular() {
			return errArchive
		}
		// Finder can create this on opening a folder, after ZIP extraction.
		if interrupted != "" && name == interrupted {
			if !privateMacFile(info, maxMacSize) {
				return errArchive
			}
			writing = true
			return nil
		}
		if name == macManifest || (entry.Name() == ".DS_Store" && interrupted == "") {
			return nil
		}
		canonical := names[keyName]
		delete(names, keyName)
		item := child(files, canonical)
		size, _ := item["size"].(json.Number)
		n, e := size.Int64()
		if canonical == "" || e != nil || n < 0 || n > left || n != info.Size() ||
			!digestPattern.MatchString(get(item, "sha256")) || (item["kind"] != "resource" && item["kind"] != "native") {
			return errArchive
		}
		left -= n
		from, e := src.Open(name)
		if e != nil {
			return e
		}
		defer from.Close()
		hash := sha256.New()
		var output io.Writer = hash
		var target *os.File
		var p string
		if dir != "" {
			p = filepath.Join(dir, filepath.FromSlash(canonical))
			if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
				return e
			}
			out := p
			if dst.marker != "" {
				out = filepath.Join(dir, macWriting(filepath.Base(dir)))
			}
			target, e = os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|info.Mode().Perm()&0100)
			if e != nil {
				return e
			}
			output = io.MultiWriter(target, hash)
		}
		count, e := io.Copy(output, io.LimitReader(from, n+1))
		if target != nil {
			e = errors.Join(e, target.Close())
		}
		if e != nil || count != n || hex.EncodeToString(hash.Sum(nil)) != item["sha256"] {
			return errArchive
		}
		if target != nil && dst.marker != "" {
			return unix.RenamexNp(target.Name(), p, unix.RENAME_EXCL)
		}
		return nil
	})
	if writing && len(names) == 0 {
		return nil, 0, errArchive
	}
	if err != nil {
		return nil, 0, err
	}
	return raw, len(names), nil
}

func macIdentity(dir, hash string) (macBundle, error) {
	record := installationRecord(dir)
	svc := New(dir, dir, "")
	if record["profile"] != "macos-complete" || record["platform"] != "darwin-arm64" ||
		svc.setupErr != nil && svc.setupErr != errOfflineMac || !stationfleet.ValidPackagedCenter(dir) {
		return macBundle{}, errVersion
	}
	programs := []string{"decklab", "decklabctl", "Start-DeckLab.command", "Install-DeckLab.command", "Stop-DeckLab.command", "Rollback-DeckLab.command", "Uninstall-DeckLab.command",
		"terminal-worker/decklab-terminal-worker", "flash/decklab-flash", "platform-tools/adb", "platform-tools/fastboot", "decklab-visual-runner"}
	resources := []string{"index.html", "static/app.js", "mcp-catalog.json", "CHANGELOG.md", "flash/libusb-1.0.dylib", "flash-loaders/manifest.json",
		"flash-third-party/PRIVATE-COMPONENT.txt", "flash-third-party/libusb-COPYING.txt",
		"platform-tools/NOTICE.txt", "platform-tools/source.properties",
		"drivers/decklab-modbus-driver-" + svc.Version + "-darwin-arm64.tar.gz",
		"drivers/decklab-esphome-board-driver-" + svc.Version + "-darwin-arm64.tar.gz"}
	// A local build may have no release metadata. Its team tools still
	// distinguish the two editions and must survive a local upgrade.
	worker, declared := record["titanx_worker"].(bool)
	if !declared || !svc.Installed("desktop") || worker && !svc.Installed("titanx") {
		return macBundle{}, errVersion
	}
	channel := "standalone"
	if worker {
		resources = append(resources, "visual-cases.json")
		channel = "team"
	} else if _, err := os.Lstat(filepath.Join(dir, "titanx")); !errors.Is(err, os.ErrNotExist) {
		return macBundle{}, errVersion
	}
	// An installer can stage its successor and roll back to an older build.
	// Optional programs belong to that bundle, not to this gateway's pins.
	native := []string{"decklab"}
	const importer = "flash/decklab-import"
	if _, err := os.Lstat(filepath.Join(dir, importer)); !errors.Is(err, os.ErrNotExist) {
		programs = append(programs, importer)
		native = append(native, importer)
	}
	for _, name := range programs {
		st, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Mode()&0100 == 0 {
			return macBundle{}, errArchive
		}
	}
	for _, name := range resources {
		if st, err := os.Lstat(filepath.Join(dir, name)); err != nil || !st.Mode().IsRegular() || st.Size() <= 0 {
			return macBundle{}, errArchive
		}
	}
	for _, name := range native {
		exe, err := macho.Open(filepath.Join(dir, name))
		if err != nil {
			return macBundle{}, errArchive
		}
		exe.Close()
		if exe.Cpu != macho.CpuArm64 || exe.Type != macho.TypeExec {
			return macBundle{}, errArchive
		}
	}
	// Legacy local builds had no release marker. The checked worker above
	// already distinguishes offline editions. Center defaults may change
	// between releases without changing the trusted update source.
	if svc.setupErr == errOfflineMac {
		return macBundle{dir: dir, hash: hash, version: svc.Version, channel: channel}, nil
	}
	for _, file := range []string{"release-edition.txt", "update-channel.json", "update-nexus-ca.pem"} {
		raw, err := read(filepath.Join(dir, file), 128<<10)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return macBundle{}, errVersion
		}
		channel += digest(raw)
	}
	return macBundle{dir: dir, hash: hash, version: svc.Version, channel: channel}, nil
}
