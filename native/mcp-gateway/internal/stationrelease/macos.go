package stationrelease

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// MacChannel returns a nil channel for an offline installation. The edition
// still governs team resources. A missing file must not select a fallback
// channel or make a preview consume settings from a complete package.
func MacChannel(root, version string) (*Channel, bool, error) {
	raw, err := readConfig(root, "installation.json", 1<<20)
	record := decode(raw)
	installed, _ := record["version"].(string)
	complete := record["profile"] == "macos-complete"
	if err != nil || record["platform"] != "darwin-arm64" || !ValidVersion(installed) ||
		version != "" && installed != version ||
		!complete && record["profile"] != "macos-preview" && record["profile"] != "macos-usb-preview" {
		return nil, false, errChannel
	}
	missing := func(name string) bool {
		_, err := os.Lstat(filepath.Join(root, name))
		return errors.Is(err, os.ErrNotExist)
	}
	noUpdates := missing("update-channel.json") && missing("update-nexus-ca.pem")
	stationDefaults := !missing("station-defaults.json")
	noDefaults := !stationDefaults && missing("fleet-center.json")
	_, declared := record["offline_updates"]
	marker, err := readConfig(root, "release-edition.txt", 128)
	if errors.Is(err, os.ErrNotExist) && !declared && noUpdates && noDefaults {
		// Original portable previews and local builds carried no defaults.
		return nil, false, nil
	}
	team, known := record["titanx_worker"].(bool)
	edition := strings.TrimSpace(string(marker))
	if err != nil || !complete || !known || team && edition != "internal" ||
		!team && (edition != "community" || !noDefaults) ||
		stationDefaults && len(StationDefaults(root)) == 0 {
		return nil, false, errChannel
	}
	if record["offline_updates"] == true && noUpdates {
		return nil, team, nil
	}
	if declared && (record["offline_updates"] != false || !team) {
		return nil, false, errChannel
	}
	channel, err := Open(root, installed)
	if err != nil || channel.Internal() != team {
		return nil, false, errChannel
	}
	return channel, team, nil
}
