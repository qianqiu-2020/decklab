//go:build decklab_registry_slice

package main

import (
	"errors"
	"os"
	"path/filepath"

	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationflash"
)

func configureCollector(o *stationcore.Options, socket, flash *string) error {
	o.Settings = stationcore.NewSettings(o.Base, "backend")
	defaults := map[string]string{"BY_PATH": o.Directory, "SOCKET": *socket, "FLASH_EXECUTOR": *flash, "FLASH_LOADERS": o.Loaders}
	for k, v := range defaults {
		if v == "" {
			delete(defaults, k)
		}
	}
	o.Settings.OverrideDefaults(defaults)
	if err := o.LoadSettings(); err != nil {
		return err
	}
	env := o.Settings.Environment()
	if o.Settings.Saved("SOCKET") {
		*socket = env["SOCKET"]
	}
	if o.Settings.Saved("FLASH_EXECUTOR") {
		*flash = env["FLASH_EXECUTOR"]
	}
	if o.Settings.Saved("FLASH_LOADERS") {
		o.Loaders = env["FLASH_LOADERS"]
	}
	if *flash != "" {
		if !filepath.IsAbs(*flash) {
			return errors.New("invalid flash executor path")
		}
		if o.BundleRoot == "" {
			o.BundleRoot = "/usr/lib/decklab"
		}
		if o.Loaders == "" {
			root := os.Getenv("DECKLAB_STATIC")
			if root == "" {
				root = o.BundleRoot
			}
			o.Loaders = filepath.Join(root, "flash-loaders", "manifest.json")
		}
		o.FlashProgram = *flash
		o.Flash = stationflash.Executor(*flash, filepath.Join(o.Base, "flashing"))
		o.FlashFlags = stationflash.Features(*flash, o.BundleRoot)
	}
	return nil
}
