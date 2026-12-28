package stationrelease

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// MacUpdateParent recognizes only the historical internal Mac subdirectory
// and its exact parent. It never changes a channel or selects a download URL.
// Callers must separately establish a local install or a recorded rollback.
func MacUpdateParent(previous, next string) bool {
	legacy, team, err := MacChannel(previous, "")
	if err != nil || !team || !legacy.Internal() {
		return false
	}
	root, team, err := MacChannel(next, "")
	if err != nil || !team || !root.Internal() || !Newer(root.version, legacy.version) ||
		strings.HasSuffix(root.base, "/macos") || legacy.base != root.base+"/macos" {
		return false
	}
	// Open validated the only permitted settings. Require canonical base
	// paths and preserve the CA policy as well as the actual pinned bytes.
	a, err := readConfig(previous, "update-channel.json", 65536)
	b, e := readConfig(next, "update-channel.json", 65536)
	old, updated := decode(a), decode(b)
	if err != nil || e != nil || old["nexus_base"] != legacy.base || updated["nexus_base"] != root.base ||
		old["nexus_ca"] != updated["nexus_ca"] {
		return false
	}
	for _, name := range []string{"release-edition.txt", "update-nexus-ca.pem", "station-defaults.json", "fleet-center.json"} {
		a, err := readConfig(previous, name, 1<<20)
		b, e := readConfig(next, name, 1<<20)
		if errors.Is(err, os.ErrNotExist) && errors.Is(e, os.ErrNotExist) {
			continue
		}
		if err != nil || e != nil || !bytes.Equal(a, b) {
			return false
		}
	}
	return true
}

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
	noDefaults := !stationDefaults && missing("fleet-center.json") && missing("station-root-ca.cer")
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
