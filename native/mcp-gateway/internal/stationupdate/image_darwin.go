package stationupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"decklab/mcp-gateway/internal/stationrelease"
	"golang.org/x/sys/unix"
)

var (
	errMacImageCleanup = errors.New("未能确认更新磁盘映像已推出。请关闭正在使用它的程序，核对工位状态后重试")
	macImageDevice     = regexp.MustCompile("^/dev/disk[0-9]+$")
)

// Only the system tools parse disk images and property lists. Never launch
// the installer, an application on its volume, or a command from PATH.
func macPlist(ctx context.Context, raw []byte) (object, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/plutil", "-convert", "json", "-o", "-", "-")
	cmd.Stdin = bytes.NewReader(raw)
	data, err := cmd.Output()
	if err != nil || len(data) > 4<<20 {
		return nil, errArchive
	}
	doc := decode(data)
	if doc == nil {
		return nil, errArchive
	}
	return doc, nil
}

func macDiskInfo(ctx context.Context, args ...string) (object, error) {
	raw, err := exec.CommandContext(ctx, "/usr/bin/hdiutil", append(args, "-plist")...).Output()
	if err != nil || len(raw) > 8<<20 {
		return nil, errArchive
	}
	return macPlist(ctx, raw)
}

func macImageEntity(data object) object {
	entities, _ := data["system-entities"].([]any)
	if len(entities) != 1 {
		return nil
	}
	one, _ := entities[0].(object)
	if !macImageDevice.MatchString(get(one, "dev-entry")) {
		return nil
	}
	return one
}

// The image and mount point exist only while stage.active contains the
// private directory's file ID and "dmg". The verified inner ZIP is unlinked
// immediately. Unmount before extracting anything into the staging slot.
func (dst macStage) image(ctx context.Context, path, sha string) (*os.File, object, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if dst.marker != "" {
		if err := dst.record("dmg"); err != nil {
			return nil, nil, err
		}
	}
	dir, err := filepath.EvalSymlinks(dst.dir)
	if err != nil {
		return nil, nil, err
	}
	file := filepath.Join(dir, "update.dmg")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, nil, err
	}
	if err = errors.Join(copyVerified(path, sha, f, 512<<20), f.Close()); err != nil {
		_ = os.Remove(file)
		return nil, nil, err
	}
	archive, info, err := dst.readMacImage(ctx, dir, file)
	if e := errors.Join(dst.clearImage(), ctx.Err()); e != nil {
		if archive != nil {
			discard(archive)
		}
		return nil, nil, errors.Join(err, e)
	}
	return archive, info, err
}

func (dst macStage) readMacImage(ctx context.Context, dir, file string) (*os.File, object, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	// build_macos_dmg creates one checksummed UDZO, with a whole HFS+
	// filesystem and no partitions, license prompt or external segments.
	doc, err := macDiskInfo(ctx, "imageinfo", file)
	props := child(doc, "Properties")
	parts := child(doc, "partitions")
	volumes, _ := parts["partitions"].([]any)
	segments, _ := doc["Segments"].([]any)
	total, _ := child(doc, "Size Information")["Total Bytes"].(json.Number)
	size, _ := total.Int64()
	if err != nil || doc["Format"] != "UDZO" || props["Checksummed"] != true ||
		props["Partitioned"] != false || props["Encrypted"] != false || props["Software License Agreement"] != false ||
		len(segments) != 1 || segments[0] != file || size <= 0 || size > maxMacSize ||
		parts["partition-scheme"] != "none" || len(volumes) != 1 {
		return nil, nil, errArchive
	}
	volume, _ := volumes[0].(object)
	if volume["partition-hint"] != "Apple_HFS" {
		return nil, nil, errArchive
	}
	mount := filepath.Join(dir, "volume")
	if err = os.Mkdir(mount, 0700); err != nil {
		return nil, nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, nil, err
	}
	// Do not kill an in-flight attach on caller cancellation. Wait for the
	// bounded operation and reconcile by backing file before leaving.
	attach, stop := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer stop()
	data, err := macDiskInfo(attach, "attach", "-readonly", "-nobrowse", "-noautoopen", "-noautofsck",
		"-verify", "-mount", "required", "-mountpoint", mount, file)
	entity := macImageEntity(data)
	if err != nil || entity["mount-point"] != mount || entity["volume-kind"] != "hfs" {
		return nil, nil, errArchive
	}
	if err = ctx.Err(); err != nil {
		return nil, nil, err
	}
	return dst.macImagePayload(ctx, mount, dir)
}

func (dst macStage) macImagePayload(ctx context.Context, mount, dir string) (*os.File, object, error) {
	// The mount is read-only. Check every component before opening the
	// fixed files so even a relative symlink cannot redirect either read.
	var st unix.Statfs_t
	if unix.Statfs(mount, &st) != nil || st.Flags&unix.MNT_RDONLY == 0 {
		return nil, nil, errArchive
	}
	contents := mount
	for _, component := range []string{"Install DeckLab.app", "Contents", "Resources"} {
		contents = filepath.Join(contents, component)
		fi, e := os.Lstat(contents)
		if e != nil || !fi.IsDir() {
			return nil, nil, errArchive
		}
	}
	raw, err := read(filepath.Join(filepath.Dir(contents), "Info.plist"), 64<<10)
	if err != nil {
		return nil, nil, errArchive
	}
	info, err := macPlist(ctx, raw)
	edition := get(info, "DeckLabEdition")
	version := get(info, "CFBundleShortVersionString")
	if err != nil || info["CFBundleIdentifier"] != "io.decklab.installer" || info["CFBundleExecutable"] != "DeckLabInstaller" ||
		info["CFBundlePackageType"] != "APPL" || !stationrelease.ValidVersion(version) || info["CFBundleVersion"] != version ||
		edition != "internal" && edition != "community" || !digestPattern.MatchString(get(info, "DeckLabManifestSHA256")) {
		return nil, nil, errArchive
	}
	if dst.menu != nil {
		raw, e := read(filepath.Join(contents, "Menu.zip"), macMenuLimit)
		if e != nil || dst.menu.unpack(raw, get(info, "DeckLabMenuSHA256")) != nil {
			return nil, nil, errArchive
		}
	}
	f, err := verified(filepath.Join(contents, "DeckLab.zip"), get(info, "DeckLabArchiveSHA256"), dir, 512<<20)
	return f, info, err
}

// A crash can occur before attach returns, or after it mounted but before
// the caller received the device name. Never guess a device from the marker,
// detach a different image, force an eject, or walk a mounted directory.
func (dst macStage) clearImage() error {
	dir, err := filepath.EvalSymlinks(dst.dir)
	if err != nil {
		return errMacImageCleanup
	}
	file, mount := filepath.Join(dir, "update.dmg"), filepath.Join(dir, "volume")
	fi, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		if _, e := os.Lstat(mount); errors.Is(e, os.ErrNotExist) {
			return nil
		}
		return errMacImageCleanup
	}
	if err != nil || !privateMacFile(fi, 512<<20) {
		return errMacImageCleanup
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	info, err := macDiskInfo(ctx, "info")
	images, ok := info["images"].([]any)
	if err != nil || !ok {
		return errMacImageCleanup
	}
	device := ""
	for _, row := range images {
		image, _ := row.(object)
		if image["image-path"] != file {
			continue
		}
		entity := macImageEntity(image)
		if device != "" || entity == nil || entity["mount-point"] != nil && entity["mount-point"] != mount {
			return errMacImageCleanup
		}
		device = get(entity, "dev-entry")
		if entity["mount-point"] == mount {
			device = mount
		}
	}
	if device != "" {
		if exec.CommandContext(ctx, "/usr/bin/hdiutil", "detach", device).Run() != nil {
			return errMacImageCleanup
		}
	}
	if st, e := os.Lstat(mount); !errors.Is(e, os.ErrNotExist) {
		if e != nil || macStageID(st) == 0 || os.Remove(mount) != nil {
			return errMacImageCleanup
		}
	}
	after, err := os.Lstat(file)
	if err != nil || !os.SameFile(fi, after) || os.Remove(file) != nil {
		return errMacImageCleanup
	}
	return nil
}
