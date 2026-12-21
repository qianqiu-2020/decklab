//go:build decklab_registry_slice

package stationcore

import (
	"regexp"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationusb"
)

type ethernetLink struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Speed int    `json:"speed_mbps,omitempty"`
}

// The resource history belongs to a serial. Network readings and liveness
// belong only to this attachment and boot. Never restore them from history.
type runtimeObservation struct {
	At                 float64        `json:"sampled_at"`
	Source             string         `json:"source"`
	Ethernet           []ethernetLink `json:"ethernet,omitempty"`
	serial, boot, port string
	generation         stationusb.Instance
}

type liveUsage struct {
	usageSample
	observation runtimeObservation
}

var ethernetName = regexp.MustCompile(`^(eth|en|lan)[a-zA-Z0-9_-]+$`)

// Never turn a partial list into a single, apparently unambiguous, jack.
// IFF_UP (bit zero) is independent of the driver's carrier indication.
func ethernetLinks(lines []string, count string) []ethernetLink {
	if len(lines) == 0 || len(lines) > 8 || count != strconv.Itoa(len(lines)) {
		return nil
	}
	seen := map[string]bool{}
	links := make([]ethernetLink, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 4 || len(fields[0]) > 15 || !ethernetName.MatchString(fields[0]) || seen[fields[0]] {
			return nil
		}
		seen[fields[0]] = true
		link := ethernetLink{Name: fields[0], State: "unknown"}
		flags, err := strconv.ParseUint(fields[1], 0, 32)
		if err == nil && strings.HasPrefix(fields[1], "0x") {
			switch {
			case flags&1 == 0:
				link.State = "disabled"
			case fields[2] == "0":
				link.State = "down"
			case fields[2] == "1":
				link.State = "up"
				if speed, e := strconv.ParseUint(fields[3], 10, 32); e == nil && speed <= 1000000 {
					link.Speed = int(speed)
				}
			}
		}
		links = append(links, link)
	}
	return links
}

// Called after projecting current USB evidence. No command, history lookup or
// discovery is triggered by the device directory or by opening the 3D view.
func (s *Station) describeRuntime(v view, row object, flash usbPresence) {
	if !v.live() || v.b == nil || row["needs_provisioning"] == true || text(row, "identity_error") != "" {
		return
	}
	o := v.a.observation.Load()
	now := epoch()
	if o == nil || o.serial != v.serial() || o.At < v.a.started || o.At > now || now-o.At > 90 ||
		flash.Seen >= o.At || child(row, "usb_wiring", "flash")["current"] == true || !s.current(v) {
		return
	}
	adb := v.a.verifiedADB.Load()
	current := child(row, "usb_wiring", "adb")["current"] == true
	if current && (adb == nil || adb.Serial != o.serial || adb.BootID != o.boot) {
		return
	}
	if o.Source == "adb" && (!current || adb.Port != o.port || adb.Generation != o.generation) {
		return
	}
	row["runtime_observation"] = o
}
