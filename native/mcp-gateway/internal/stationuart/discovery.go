// Package stationuart resolves serial attachment candidates without opening a port.
package stationuart

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

const (
	Protocol    = 1
	maxFrame    = 1024 * 1024
	maxUSBFrame = 8 * maxFrame
)

type Port struct {
	Key      string    `json:"key"`
	Device   string    `json:"device"`
	Identity [3]uint64 `json:"identity"`
}

// WindowsPort carries the raw fields from the station's Windows SetupAPI adapter.
// The fingerprint format follows the earlier collector so saved handoffs survive
// a Web upgrade and a USB attachment does not depend on a transient COM number.
type WindowsPort struct {
	Device     string `json:"device"`
	Vendor     string `json:"vendor"`
	Product    string `json:"product"`
	Serial     string `json:"serial"`
	Location   string `json:"location"`
	Interface  string `json:"interface"`
	HardwareID string `json:"hardware_id"`
}

type request struct {
	USBProtocols     bool                    `json:"usb_protocols"`
	USBPort          string                  `json:"usb_port"`
	Mode             string                  `json:"mode"`
	Directory        string                  `json:"directory"`
	Preferred        []string                `json:"preferred"`
	Key              string                  `json:"key"`
	Identity         [3]uint64               `json:"identity"`
	Windows          []WindowsPort           `json:"windows"`
	Evidence         []LinkEvidence          `json:"evidence"`
	IdentityEvidence *IdentityEvidence       `json:"identity_evidence"`
	Attachments      []AttachmentObservation `json:"attachments"`
	ArchiveEvidence  *ArchiveEvidence        `json:"archive_evidence"`
}

type response struct {
	Version            int                  `json:"version"`
	WindowsUSB         *windowsUSBInventory `json:"windows_usb,omitempty"`
	LinuxUSB           *linuxUSBInventory   `json:"linux_usb,omitempty"`
	DownloadPorts      *[][]int             `json:"download_ports,omitempty"`
	WindowsEnumeration bool                 `json:"windows_enumeration,omitempty"`
	Ports              []Port               `json:"ports"`
	Matches            bool                 `json:"matches"`
	Error              string               `json:"error,omitempty"`
	Links              []BoardLinks         `json:"links,omitempty"`
	BoardIdentity      *BoardIdentity       `json:"board_identity,omitempty"`
	AttachmentPlan     []AttachmentDecision `json:"attachment_plan,omitempty"`
	AttachmentArchive  string               `json:"attachment_archive,omitempty"`
}

var comSuffix = regexp.MustCompile(`(?i)\(COM\p{Nd}+\)`)

func portSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func windowsInterface(label string) string {
	label = strings.TrimFunc(label, portSpace)
	parts := comSuffix.Split(label, -1)
	for index := 0; index < len(parts)-1; index++ {
		parts[index] = strings.TrimRightFunc(parts[index], portSpace)
	}
	return strings.Join(parts, "")
}

func windowsSnapshot(rows []WindowsPort) ([]Port, error) {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Device < rows[j].Device })
	ports := make([]Port, 0, len(rows))
	byDevice := make(map[string]Port, len(rows))
	ambiguous := make(map[string]bool)
	for _, row := range rows {
		if row.Device == "" || strings.ContainsRune(row.Device, '\x00') {
			continue
		}
		label := windowsInterface(row.Interface)
		location := strings.TrimFunc(row.Location, portSpace)
		key := row.Device
		if location != "" {
			key = "usb-" + location
			if label != "" {
				key += "-" + label
			}
		}
		details := strings.Join([]string{row.Vendor, row.Product, row.Serial, row.Location, label, row.HardwareID}, "|")
		digest := sha256.Sum256([]byte(details))
		identity := [3]uint64{
			uint64(binary.BigEndian.Uint32(digest[:4])),
			uint64(binary.BigEndian.Uint32(digest[4:8])),
			uint64(binary.BigEndian.Uint32(digest[8:12])),
		}
		port := Port{Key: key, Device: row.Device, Identity: identity}
		device := strings.ToUpper(row.Device)
		if previous, seen := byDevice[device]; seen {
			if previous.Key != port.Key || previous.Identity != port.Identity {
				ambiguous[device] = true
			}
			continue
		}
		byDevice[device] = port
		ports = append(ports, port)
	}
	byKey := make(map[string]int, len(ports))
	valid := ports[:0]
	for _, port := range ports {
		if ambiguous[strings.ToUpper(port.Device)] {
			continue
		}
		valid = append(valid, port)
		key := port.Key
		byKey[key]++
	}
	for index := range valid {
		port := &valid[index]
		if byKey[port.Key] > 1 {
			port.Key = port.Device
		}
	}
	return valid, nil
}

func resolve(req request) (response, error) {
	result := response{Version: Protocol, Ports: []Port{}}
	var err error
	switch req.Mode {
	case "linux-snapshot":
		result.Ports, err = linuxSnapshot(req.Directory, req.Preferred)
	case "linux-usb":
		var observation linuxUSBInventory
		observation, err = linuxUSB(req.Directory)
		result.LinuxUSB = &observation
	case "linux-download-ports":
		var ports [][]int
		ports, err = linuxDownloadPorts(req.Directory, req.USBPort)
		result.DownloadPorts = &ports
	case "linux-match":
		result.Matches, err = linuxMatch(req.Directory, req.Key, req.Identity)
	case "windows-usb":
		var observation windowsUSBInventory
		observation, err = windowsUSB(req.USBProtocols)
		result.WindowsUSB = &observation
	case "windows-enumerate":
		result.WindowsEnumeration = nativeWindowsEnumeration
		result.Ports, err = windowsEnumerate()
	case "windows-snapshot":
		result.Ports, err = windowsSnapshot(req.Windows)
	case "link-snapshots":
		result.Links = linkSnapshots(req.Evidence)
	case "choose-identity":
		if req.IdentityEvidence == nil {
			err = errors.New("missing board identity evidence")
			break
		}
		identity := chooseIdentity(*req.IdentityEvidence)
		result.BoardIdentity = &identity
	case "reconcile-attachments":
		result.AttachmentPlan = reconcileAttachments(req.Attachments)
	case "choose-attachment-archive":
		if req.ArchiveEvidence == nil {
			err = errors.New("missing attachment archive evidence")
			break
		}
		result.AttachmentArchive = chooseAttachmentArchive(*req.ArchiveEvidence)
	default:
		err = errors.New("unsupported UART discovery request")
	}
	return result, err
}

// Run serves newline-delimited, bounded request/reply frames over inherited pipes.
func Run(input io.Reader, output io.Writer) error {
	requests := bufio.NewScanner(input)
	requests.Buffer(make([]byte, 64*1024), maxFrame)
	for requests.Scan() {
		var req request
		result := response{Version: Protocol, Ports: []Port{}, Error: "invalid UART discovery request"}
		if json.Unmarshal(requests.Bytes(), &req) == nil {
			var err error
			result, err = resolve(req)
			if err != nil {
				result.Ports = []Port{}
				result.Error = "UART discovery unavailable"
			}
		}
		line, err := json.Marshal(result)
		if err != nil {
			return err
		}
		limit := maxFrame
		if req.Mode == "linux-usb" || req.Mode == "windows-usb" {
			limit = maxUSBFrame
		}
		if len(line) >= limit {
			return errors.New("device discovery response exceeds limit")
		}
		if _, err := output.Write(append(line, '\n')); err != nil {
			return err
		}
	}
	return requests.Err()
}

// DownloadPorts preserves the physical path and accepts only reciprocal
// companion-port links reported by the host.
func DownloadPorts(port string) ([][]int, error) {
	return linuxDownloadPorts("/sys/bus/usb/devices", port)
}
