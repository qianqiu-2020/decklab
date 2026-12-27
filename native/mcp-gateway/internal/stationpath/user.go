package stationpath

import (
	"os"
	"path/filepath"
)

// UserData is shared by the macOS foreground station and offline admin.
// The portable application folder can move without taking the data with it.
func UserData() (string, error) {
	root, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "DeckLab"), nil
}
