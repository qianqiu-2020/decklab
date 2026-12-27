//go:build linux || darwin

package stationram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Document = map[string]any

// Prepare works only from a pinned artifact descriptor. Publish the three
// verified files together, after all extraction, memory and digest checks.
func Prepare(ctx context.Context, assetsRoot string, source *os.File, name, sum, board string, ram int64, output string) (Document, error) {
	return prepare(ctx, assetsRoot, source, name, sum, board, ram, output, builtInTools)
}

func prepare(ctx context.Context, assetsRoot string, source *os.File, name, sum, board string, ram int64, output string, native bool) (Document, error) {
	if board != K1Model && board != K3Model {
		return nil, errors.New("unsupported board model")
	}
	if ram < 4*gib || ram > 128*gib {
		return nil, errors.New("invalid RAM capacity")
	}
	if _, e := os.Lstat(output); !os.IsNotExist(e) {
		return nil, errors.New("RAM output directory already exists")
	}
	if msg := available(assetsRoot, native); msg != "" {
		return nil, errors.New(msg)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	dir, e := os.MkdirTemp(filepath.Dir(output), ".ramboot-")
	if e != nil {
		return nil, e
	}
	defer os.RemoveAll(dir)
	b := builder{ctx: ctx, dir: dir, assets: assetsRoot}
	if native {
		b.native = &nativeImages{}
		defer b.native.close()
	} else {
		b.toolPath = toolPath(assetsRoot)
	}
	if e = os.Mkdir(b.p("result"), 0700); e != nil {
		return nil, e
	}
	image, e := unpack(ctx, source, dir, sum, ram)
	if e != nil {
		return nil, e
	}
	distribution, e := b.osID()
	if e != nil {
		return nil, e
	}
	root, boot := b.p("rootfs.ext4"), b.p("bootfs.ext4")
	buildroot := distribution == "buildroot"
	var a *assets
	if buildroot {
		if board != K3Model || image.roots["rootfs.ext4"] != image.roots["bootfs.img"] {
			return nil, errors.New("Buildroot RAM boot requires K3 Pico-ITX and its FAT boot partition")
		}
		a, e = b.buildroot()
	} else {
		if _, ok := image.roots["bootfs.ext4"]; !ok {
			boot = root
		}
		a, e = b.bootAssets(root, boot, board)
	}
	if e != nil {
		return nil, e
	}
	dtb := b.p("result/board.dtb")
	if e = b.loadTree(dtb, a.dtb); e != nil {
		return nil, e
	}
	if !b.matchesTree(dtb, board) {
		return nil, errors.New("device tree does not match this board")
	}
	if e = b.validateInitrd(a.initrd, buildroot); e != nil {
		return nil, e
	}
	kernel, e := kernelImage(a.kernel)
	if e != nil {
		return nil, e
	}
	if e = os.WriteFile(b.p("result/Image"), kernel, 0600); e != nil {
		return nil, e
	}
	a.kernel = nil
	disabled, e := b.disableStorage(dtb)
	if e != nil {
		return nil, e
	}
	var limitations []string
	args, chip := bootArgs, "k3"
	if board == K1Model {
		chip = "k1"
		args, limitations, e = b.k1Tree(dtb, distribution, sum)
		if e != nil {
			return nil, e
		}
	}
	if native {
		if e = b.native.writeTree(dtb); e != nil {
			return nil, e
		}
	}
	module, e := b.module(a, buildroot)
	if e != nil {
		return nil, e
	}
	info, e := os.Stat(root)
	if e != nil {
		return nil, e
	}
	compressor, e := b.compressRoot(root, info.Size(), image.rootCRC.Sum32(), min(space(dir), ram-2*gib))
	if e != nil {
		return nil, e
	}
	packed, e := os.Open(b.p("rootfs.gz"))
	if e != nil {
		return nil, e
	}
	defer packed.Close()
	stat, e := packed.Stat()
	if e != nil {
		return nil, e
	}
	initrd := stat.Size() + int64(len(a.initrd)) + (16 << 20)
	estimate := max(2*initrd, initrd+info.Size()) + 2*gib
	if estimate > ram {
		return nil, fmt.Errorf("need at least %d bytes of RAM for this image, got %d", estimate, ram)
	}
	if initrd+int64(len(module)) > space(dir) {
		return nil, errors.New("insufficient space for the prepared initramfs")
	}
	f, e := os.OpenFile(b.p("result/initrd.img"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return nil, e
	}
	e = b.appendRoot(f, a.initrd, module, packed, buildroot)
	closed := f.Close()
	if e != nil {
		return nil, e
	}
	if closed != nil {
		return nil, closed
	}
	files := Document{}
	for _, key := range []string{"Image", "board.dtb", "initrd.img"} {
		f, e := os.Open(b.p("result/" + key))
		if e != nil {
			return nil, e
		}
		st, ee := f.Stat()
		sha, e := digest(ctx, f)
		f.Close()
		if ee != nil || e != nil || st.Size() == 0 {
			return nil, errors.New("unable to verify prepared RAM payload")
		}
		files[key] = Document{"size": st.Size(), "sha256": sha}
	}
	receipt := Document{"image": name, "image_sha256": sum, "distribution": distribution, "board_model": board, "chip": chip, "architecture": "riscv64", "kernel_version": a.version, "bootargs": args, "ram_bytes": ram, "estimated_min_ram_bytes": estimate, "ram_ext4_bytes": info.Size(), "disabled_device_tree_nodes": disabled, "files": files}
	if compressor == "pigz" {
		receipt["pigz_threads"] = pigzThreads
	}
	if len(limitations) > 0 {
		receipt["limitations"] = limitations
	}
	result, e := json.MarshalIndent(receipt, "", "  ")
	if e != nil || len(result) > 65536 {
		return nil, errors.New("oversized RAM boot receipt")
	}
	if e = os.WriteFile(b.p("result/ramboot.json"), append(result, '\n'), 0600); e != nil {
		return nil, e
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	if e = os.Rename(b.p("result"), output); e != nil {
		return nil, e
	}
	return receipt, nil
}
