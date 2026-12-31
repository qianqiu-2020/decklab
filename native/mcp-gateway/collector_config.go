//go:build decklab_registry_slice

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationpath"
)

func configureCollector(o *stationcore.Options, socket *string, overrides map[string]string) error {
	// Executable configuration comes only from the administrator's service
	// environment. Never read this path from Web-managed station settings.
	o.ChannelPlugins = os.Getenv("DECKLAB_CHANNEL_PLUGINS")
	o.Settings = stationcore.NewSettings(o.Base, "backend")
	defaults := map[string]string{"BY_PATH": o.Directory, "SOCKET": *socket}
	for k, v := range defaults {
		if v == "" {
			delete(defaults, k)
		}
	}
	o.Settings.OverrideDefaults(defaults)
	o.Settings.OverrideDefaults(overrides)
	if err := o.LoadSettings(); err != nil {
		return err
	}
	env := o.Settings.Environment()
	if o.Settings.Saved("SOCKET") {
		*socket = env["SOCKET"]
	}
	// Older Web settings persist empty paths for the packaged defaults.
	// Clearing an override must not revive an old environment variable.
	flashPath := func(key, bundled string) string {
		if path := env[key]; path != "" {
			return path
		}
		if path, explicit := overrides[key]; explicit {
			return path
		}
		return bundled
	}
	bundled := o.FlashProgram
	o.FlashProgram = flashPath("FLASH_EXECUTOR", o.FlashProgram)
	o.Loaders = flashPath("FLASH_LOADERS", o.Loaders)
	// An extracted Mac station can contain test plans without a flash executor.
	if o.BundleRoot == "" && (runtime.GOOS == "darwin" || o.FlashProgram != "") {
		// An extracted station must use its own assets even if another
		// edition is installed on this machine.
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		o.BundleRoot = filepath.Dir(executable)
	}
	if o.FlashProgram != "" {
		if !filepath.IsAbs(o.FlashProgram) {
			return errors.New("invalid flash executor path")
		}
		if o.Loaders == "" {
			root := os.Getenv("DECKLAB_STATIC")
			if root == "" {
				root = o.BundleRoot
			}
			o.Loaders = filepath.Join(root, "flash-loaders", "manifest.json")
		}
		base := filepath.Join(stationpath.StoragePath(o.Base), "flashing")
		o.Flash = stationflash.Executor(o.FlashProgram, base)
		if o.FlashProgram == bundled {
			o.LocalImport = stationflash.LocalImporter(bundled, base, o.Flash)
		}
		o.FlashFlags = stationflash.Features(o.FlashProgram, o.BundleRoot)
	}
	return nil
}
