//go:build decklab_registry_slice

package main

import (
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationcore"
)

func TestCollectorFlashPaths(t *testing.T) {
	root := t.TempDir()
	builtin := filepath.Join(root, "bundled")
	custom := filepath.Join(root, "selected")
	other := filepath.Join(root, "from-environment")
	missing := filepath.Join(root, "not-installed")
	manifest := filepath.Join(root, "flash-loaders", "manifest.json")
	for _, path := range []string{builtin, custom, other} {
		if err := os.WriteFile(path, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DECKLAB_STATIC", root)
	for _, tc := range []struct {
		name, bundled, env, saved, wantProgram, wantLoaders string
		available                                           bool
	}{
		{"packaged", builtin, "", "-", builtin, manifest, true},
		{"environment", builtin, other, "-", other, other, true},
		{"saved", builtin, other, custom, custom, custom, true},
		{"cleared", builtin, other, "", builtin, manifest, true},
		{"legacy empty", builtin, "", "", builtin, manifest, true},
		{"unavailable override", builtin, other, missing, missing, missing, false},
		{"without bundle", "", other, "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DECKLAB_FLASH_EXECUTOR", tc.env)
			t.Setenv("DECKLAB_FLASH_LOADERS", tc.env)
			o := stationcore.Options{Base: t.TempDir(), BundleRoot: root, FlashProgram: tc.bundled}
			if tc.saved != "-" {
				tx, err := stationconfig.Begin(stationconfig.Path(o.Base), "")
				if err != nil {
					t.Fatal(err)
				}
				record := stationconfig.Clone(tx.Saved)
				env := stationconfig.ObjectAt(record, "environment")
				env["FLASH_EXECUTOR"], env["FLASH_LOADERS"] = tc.saved, tc.saved
				err = tx.Commit(record, nil)
				tx.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			var socket string
			if err := configureCollector(&o, &socket, nil); err != nil {
				t.Fatal(err)
			}
			if (o.LocalImport != nil) != (tc.available && tc.bundled == tc.wantProgram) {
				t.Fatal("custom or missing executor unexpectedly selected the bundled importer")
			}
			if o.FlashProgram != tc.wantProgram || o.Loaders != tc.wantLoaders || (o.Flash != nil) != tc.available {
				t.Fatalf("program %q loaders %q available %t", o.FlashProgram, o.Loaders, o.Flash != nil)
			}
		})
	}
}

func TestCollectorExplicitEmptyFlashFlags(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DECKLAB_FLASH_EXECUTOR", filepath.Join(root, "custom-program"))
	t.Setenv("DECKLAB_FLASH_LOADERS", filepath.Join(root, "custom-manifest"))
	opts := stationcore.Options{Base: root, FlashProgram: filepath.Join(root, "package")}
	var socket string
	if err := configureCollector(&opts, &socket, map[string]string{"FLASH_EXECUTOR": "", "FLASH_LOADERS": ""}); err != nil {
		t.Fatal(err)
	}
	if opts.FlashProgram != "" || opts.Loaders != "" || opts.Flash != nil {
		t.Fatal("explicitly empty command-line flags restored a package or environment override")
	}
}

func TestCollectorFlashBundleFollowsExecutable(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Dir(executable)
	t.Setenv("DECKLAB_FLASH_EXECUTOR", "")
	t.Setenv("DECKLAB_FLASH_LOADERS", "")
	for _, web := range []string{"", t.TempDir()} {
		t.Setenv("DECKLAB_STATIC", web)
		opts := stationcore.Options{Base: t.TempDir()}
		var socket string
		flags := map[string]string{"FLASH_EXECUTOR": filepath.Join(t.TempDir(), "executor")}
		if err := configureCollector(&opts, &socket, flags); err != nil {
			t.Fatal(err)
		}
		loaderRoot := web
		if loaderRoot == "" {
			loaderRoot = installed
		}
		if opts.BundleRoot != installed || opts.Loaders != filepath.Join(loaderRoot, "flash-loaders", "manifest.json") {
			t.Fatalf("bundle %q, loaders %q, Web override %q", opts.BundleRoot, opts.Loaders, web)
		}
	}
}

func TestCollectorFlashBundleSeparateFromWeb(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DECKLAB_STATIC", t.TempDir())
	t.Setenv("DECKLAB_FLASH_EXECUTOR", "")
	t.Setenv("DECKLAB_FLASH_LOADERS", "")
	manifest := filepath.Join(root, "flash-loaders", "manifest.json")
	opts := stationcore.Options{Base: t.TempDir(), BundleRoot: root, FlashProgram: filepath.Join(root, "package"), Loaders: manifest}
	var socket string
	if err := configureCollector(&opts, &socket, nil); err != nil {
		t.Fatal(err)
	}
	if opts.Loaders != manifest {
		t.Fatal("Web assets moved the installed loader manifest")
	}
}
