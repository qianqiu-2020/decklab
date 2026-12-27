package stationram

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationimage"
)

// Create real partitions containing only synthetic data. Neither builder
// needs to mount them or to run any program from the image.
func bootFixture(t *testing.T, dir, model, distro string) string {
	t.Helper()
	run := func(name string, args ...string) {
		t.Helper()
		tool, err := exec.LookPath(name)
		if err != nil {
			t.Skip("missing fixture generator: " + name)
		}
		cmd := exec.CommandContext(t.Context(), tool, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
	}
	write := func(name string, data []byte) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	compat := "spacemit,k3-pico-itx"
	if model == K1Model {
		compat = "spacemit,k1-x"
	}
	dts := "/dts-v1/; /memreserve/ 0x1000 0x1000; / { model = %q; compatible = %q, \"spacemit,test\"; " +
		"chosen { bootargs = \"saved\"; linux,uefi-system-table = <1>; stdout-path = \"serial0\"; }; " +
		"soc { mmc@0 { status = \"okay\"; }; usb { disk {}; }; pinctrl { mmc { status = \"okay\"; }; }; }; };"
	write("board.dts", []byte(fmt.Sprintf(dts, model, compat)))
	run("dtc", "-I", "dts", "-O", "dtb", "-o", "k3-pico-itx.dtb", "board.dts")
	tree, err := os.ReadFile(filepath.Join(dir, "k3-pico-itx.dtb"))
	if err != nil {
		t.Fatal(err)
	}
	kernel := make([]byte, 96)
	copy(kernel[48:], imageMagic)
	config := []byte("CONFIG_BLK_DEV_LOOP=y\nCONFIG_EXT4_FS=y\nCONFIG_BLK_DEV_INITRD=y\n")
	write("root/usr/lib/os-release", []byte("ID="+distro+"\n"))
	parts := []string{"rootfs.ext4"}
	if distro == "buildroot" {
		parts = append(parts, "bootfs.img")
		original := fixtureCPIO(t, "init", "usr/bin/busybox", "bin/sh", "bin/mount", "bin/cat", "bin/gzip", "bin/mkdir", "bin/rm", "bin/sleep", "sbin/insmod", "sbin/switch_root")
		write("initramfs-generic.img", fixtureCompress(t, original, "gzip"))
		config = append(config, "CONFIG_OVERLAY_FS=y\n"...)
		kernel = append(kernel, "Linux version 6.18 (fixture) IKCFG_ST"...)
		kernel = append(kernel, fixtureCompress(t, config, "gzip")...)
		write("Image", append(kernel, "IKCFG_ED"...))
		run("mkfs.vfat", "-C", "bootfs.img", "8192")
		run("mcopy", "-i", "bootfs.img", "Image", "initramfs-generic.img", "k3-pico-itx.dtb", "::")
	} else {
		boot := "root/boot/"
		if model == K3Model {
			boot = "separate/"
			parts = append(parts, "bootfs.ext4")
		}
		write(boot+"config-6.18", append(config, "CONFIG_OVERLAY_FS=m\n"...))
		write(boot+"Image-6.18", kernel)
		write(boot+"initrd.img-6.18", fixtureCompress(t, fixtureCPIO(t, "init", "scripts/local"), "gzip"))
		if boot == "separate/" {
			run("mkfs.ext4", "-q", "-F", "-d", "separate", "bootfs.ext4", "8M")
		}
		systemd := make([]byte, 20)
		copy(systemd, "\x7fELF\x02\x01")
		systemd[18] = 0xf3
		write("root/usr/lib/systemd/systemd", systemd)
		const modules = "root/usr/lib/modules/6.18/"
		write(modules+"modules.dep", []byte("kernel/fs/overlayfs/overlay.ko.zst:\n"))
		write(modules+"kernel/fs/overlayfs/overlay.ko.zst", fixtureCompress(t, []byte("fixture overlay"), "zstd"))
		write(modules+"dtb/spacemit/chip.dtb", tree)
	}
	run("mkfs.ext4", "-q", "-F", "-d", "root", "rootfs.ext4", "8M")
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, part := range parts {
		data, err := os.ReadFile(filepath.Join(dir, part))
		if err != nil {
			t.Fatal(err)
		}
		writer, err := w.Create("os/" + part)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	write("image.zip", buf.Bytes())
	return filepath.Join(dir, "image.zip")
}

func TestNativeBootArchive(t *testing.T) {
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ chip, model, distro string }{
		{"k1", K1Model, "debian"}, {"k3", K3Model, "bianbu"}, {"k3", K3Model, "buildroot"},
	} {
		t.Run(tc.chip+"-"+tc.distro, func(t *testing.T) {
			dir := t.TempDir()
			archive := bootFixture(t, dir, tc.model, tc.distro)
			f, err := os.Open(archive)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			sum, err := digest(t.Context(), f)
			if err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(dir, "payload")
			build := func(ctx context.Context, expected, model string) (Document, error) {
				return prepare(ctx, root, f, "image.zip", expected, model, 8*gib, output, true)
			}
			other := K1Model
			if tc.model == K1Model {
				other = K3Model
			}
			cancelled, cancel := context.WithCancel(t.Context())
			cancel()
			for _, input := range []struct {
				ctx        context.Context
				sum, model string
			}{
				{t.Context(), strings.Repeat("0", 64), tc.model}, {t.Context(), sum, other}, {cancelled, sum, tc.model},
			} {
				if _, err := build(input.ctx, input.sum, input.model); err == nil {
					t.Fatal("accepted invalid or cancelled input")
				}
				if _, err := os.Lstat(output); !os.IsNotExist(err) {
					t.Fatal("partial payload published", err)
				}
			}
			got, err := build(t.Context(), sum, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			if got["chip"] != tc.chip || got["distribution"] != tc.distro || got["image_sha256"] != sum ||
				!slices.Equal(got["disabled_device_tree_nodes"].([]string), []string{"/soc/mmc@0", "/soc/usb"}) {
				t.Fatal(got)
			}
			for _, name := range []string{"Image", "initrd.img", "board.dtb"} {
				data, err := os.ReadFile(filepath.Join(output, name))
				if err != nil {
					t.Fatal(err)
				}
				d, err := digest(t.Context(), bytes.NewReader(data))
				meta := got["files"].(Document)[name].(Document)
				if err != nil || meta["sha256"] != d || meta["size"] != int64(len(data)) {
					t.Fatal("invalid receipt", name, err)
				}
				switch name {
				case "Image":
					if !isKernel(data) {
						t.Error("kernel")
					}
				case "initrd.img":
					if !bytes.Contains(data, []byte("ramroot/rootfs.0000")) || (tc.distro != "buildroot" && !bytes.Contains(data, []byte("fixture overlay"))) {
						t.Error("missing root or overlay")
					}
				case "board.dtb":
					tree, err := stationimage.ParseBootTree(data)
					if err != nil {
						t.Fatal(err)
					}
					if tree.Text("/soc/pinctrl/mmc", "status") != "okay" || tree.Text("/soc/usb", "status") != "disabled" ||
						tree.Text("/chosen", "stdout-path") != "serial0" || (tree.Text("/chosen", "bootargs") == "saved") != (tc.model == K3Model) {
						t.Fatal("unexpected patched device tree")
					}
				}
			}
			if _, err := build(t.Context(), sum, tc.model); err == nil {
				t.Error("overwrote existing output")
			}
			if now, err := digest(t.Context(), io.NewSectionReader(f, 0, 1<<30)); err != nil || now != sum {
				t.Error("source changed", err)
			}
		})
	}
}
