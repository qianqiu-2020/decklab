//go:build decklab_registry_slice

package main

import (
	"errors"
	"os"
	"path/filepath"

	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationflash"
)

func configureCollector(o *stationcore.Options, socket *string, overrides map[string]string) error {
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
	o.FlashProgram = flashPath("FLASH_EXECUTOR", o.FlashProgram)
	o.Loaders = flashPath("FLASH_LOADERS", o.Loaders)
	if o.FlashProgram != "" {
		if !filepath.IsAbs(o.FlashProgram) {
			return errors.New("invalid flash executor path")
		}
		if o.BundleRoot == "" {
			// An extracted station must use its own assets even if another
			// edition is installed on this machine.
			executable, err := os.Executable()
			if err != nil {
				return err
			}
			o.BundleRoot = filepath.Dir(executable)
		}
		if o.Loaders == "" {
			root := os.Getenv("DECKLAB_STATIC")
			if root == "" {
				root = o.BundleRoot
			}
			o.Loaders = filepath.Join(root, "flash-loaders", "manifest.json")
		}
		o.Flash = stationflash.Executor(o.FlashProgram, filepath.Join(o.Base, "flashing"))
		o.FlashFlags = stationflash.Features(o.FlashProgram, o.BundleRoot)
	}
	return nil
}
