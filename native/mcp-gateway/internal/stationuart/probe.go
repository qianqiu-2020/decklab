package stationuart

import (
	"decklab/mcp-gateway/internal/stationshell"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Read the serial TLV only after validating the declared extent and checksum.
// Presence and a usable, unique serial are two separate observations.
func ONIESerial(raw string) (string, bool) {
	if len(raw) > 4096 {
		return "", false
	}
	data, e := hex.DecodeString(raw)
	if e != nil || len(data) < 17 || string(data[:9]) != "TlvInfo\x00\x01" {
		return "", false
	}
	end := 11 + int(binary.BigEndian.Uint16(data[9:11]))
	if end < 17 || end > len(data) || data[end-6] != 0xfe || data[end-5] != 4 || binary.BigEndian.Uint32(data[end-4:end]) != crc32.ChecksumIEEE(data[:end-4]) {
		return "", false
	}
	found, serial := false, ""
	for i := 11; i < end; {
		if i+2 > end {
			return "", false
		}
		code, n := data[i], int(data[i+1])
		i += 2
		if i+n > end {
			return "", false
		}
		if code == 0x23 {
			if found {
				return "", true
			}
			found = true
			for _, b := range data[i : i+n] {
				if b >= 128 {
					return "", true
				}
			}
			serial = strings.TrimSpace(string(data[i : i+n]))
		}
		i += n
	}
	if !printableSerial(serial) {
		return "", true
	}
	return serial, true
}
func printableSerial(s string) bool {
	return len(s) > 0 && len(s) <= 32 && !strings.ContainsFunc(s, func(c rune) bool { return c < 33 || c > 126 })
}

var (
	unusable     = regexp.MustCompile(`(?i)^(?:unknown|unknow|none|null|n/a|0123456789abcdef|0x[0f]+|0+|f+)$`)
	ipv4         = regexp.MustCompile(`^(\S+)\s+(\d+\.\d+\.\d+\.\d+/\d+)`)
	osValue      = regexp.MustCompile(`^[a-z0-9_-]{1,48}$`)
	invalidProbe = errors.New("missing, duplicated or invalid identification fields")
)

func UsableSerial(s string) bool {
	return s != "" && len(s) <= 100 && utf8.ValidString(s) && !unusable.MatchString(s) && !strings.ContainsFunc(s, func(c rune) bool { return c < 32 })
}

func NormalizeSoC(serial, family, id string) string {
	if family == "spacemit socs" {
		switch id {
		case "M1-8571", "K1-6370", "K1-6350", "K1-6371", "M103-6370", "M103-6371":
			n, e := strconv.ParseUint(serial, 16, 55)
			if e != nil || len(serial) != 16 || n == 0 || n == 1<<55-1 {
				return ""
			}
			serial = strings.ToUpper(serial)
		}
	}
	if !UsableSerial(serial) {
		return ""
	}
	return serial
}

// ParseProbe must only receive the verified body, never the echoed command.
func ParseProbe(raw string, custom bool) (map[string]any, IdentityEvidence, error) {
	var evidence IdentityEvidence
	fields := map[string]string{}
	seen := map[string]bool{}
	ips := []string{}
	body := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	safe := body[:0]
	osCount := 0
	for _, line := range body {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			safe = append(safe, line)
			continue
		}
		switch key {
		case "EEPROM_HEX":
			line = "EEPROM_HEX=<redacted>"
			fallthrough
		case "HOST", "MODEL", "SERIAL", "SSHD", "SOC_SERIAL", "SOC_FAMILY", "SOC_ID", "EEPROM_SERIAL", "BOOT_MARKER", "UBOOT_VERSION":
			if _, exists := fields[key]; exists {
				return nil, evidence, invalidProbe
			}
			if strings.Contains(value, "$(") || strings.Contains(value, "2>/dev/null") {
				value = ""
			}
			fields[key] = strings.TrimSpace(value)
		case "IP":
			m := ipv4.FindStringSubmatch(value)
			if len(m) > 0 && !seen[m[2]] && !strings.HasPrefix(m[2], "127.") {
				seen[m[2]] = true
				ips = append(ips, m[1]+" "+m[2])
			}
		case "OS_ID":
			osCount++
			fields[key] = strings.ToLower(strings.Trim(strings.TrimSpace(value), "'\""))
		case "__SD_PROBE_EXIT":
			if custom {
				if _, dup := fields[key]; dup || value != "0" {
					return nil, evidence, errors.New("custom probe failed or returned duplicate exit status")
				}
				fields[key] = value
				continue
			}
		}
		safe = append(safe, line)
	}
	if custom {
		if fields["__SD_PROBE_EXIT"] != "0" {
			return nil, evidence, errors.New("missing custom probe exit status")
		}
	} else {
		for _, key := range []string{"HOST", "SERIAL", "MODEL", "SSHD"} {
			if _, ok := fields[key]; !ok {
				return nil, evidence, invalidProbe
			}
		}
	}
	cleaned := []rune(strings.Join(safe, "\n"))
	serial, present := ONIESerial(fields["EEPROM_HEX"])
	if fields["EEPROM_SERIAL"] != "" {
		serial = fields["EEPROM_SERIAL"]
	}
	info := map[string]any{"hostname": fields["HOST"], "serial": fields["SERIAL"], "model": fields["MODEL"], "sshd": fields["SSHD"], "ips": ips, "raw": string(cleaned[max(0, len(cleaned)-1200):]), "eeprom_serial": serial, "eeprom_present": present || serial != ""}
	if osCount == 1 && osValue.MatchString(fields["OS_ID"]) {
		info["os_id"] = fields["OS_ID"]
	}
	for _, k := range []string{"SOC_SERIAL", "SOC_FAMILY", "SOC_ID", "BOOT_MARKER", "UBOOT_VERSION"} {
		info[strings.ToLower(k)] = fields[k]
	}
	evidence.Reported = fields["SERIAL"]
	evidence.ReportedUsable = UsableSerial(evidence.Reported)
	if printableSerial(serial) && UsableSerial(serial) {
		evidence.EEPROM = serial
	}
	evidence.SoC = NormalizeSoC(fields["SOC_SERIAL"], fields["SOC_FAMILY"], fields["SOC_ID"])
	evidence.SameSoC = strings.EqualFold(evidence.SoC, evidence.Reported)
	evidence.BootloaderProof = fields["UBOOT_VERSION"] != ""
	evidence.Marker = stationshell.Marker(fields["BOOT_MARKER"])
	info["needs_provisioning"] = !evidence.ReportedUsable && evidence.EEPROM == ""
	if custom {
		info["exit_code"] = 0
		if !evidence.ReportedUsable && evidence.Marker == "" && evidence.EEPROM == "" && evidence.SoC == "" {
			info["identified"] = false
		}
	}
	return info, evidence, nil
}
