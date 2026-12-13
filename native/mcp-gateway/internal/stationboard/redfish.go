package stationboard

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"

	"decklab/mcp-gateway/internal/redfish"
	"decklab/mcp-gateway/internal/stationconfig"
)

func digest(prefix, value string) string {
	sum := sha256.Sum256([]byte(value))
	return prefix + hex.EncodeToString(sum[:])
}
func uuid(s string) string {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "urn:"), "uuid:")
	s = strings.ToLower(strings.ReplaceAll(strings.Trim(s, "{}"), "-", ""))
	if len(s) != 32 {
		return ""
	}
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}
func parseRedfish(c *Control, m object, origin, ca string, names []string) bool {
	if !only(m, "provider", "url", "system_id", "system_uuid", "chassis_id", "chassis_uuid", "serial_number", "credentials_file", "processor_id", "processor_serial_number", "ca_file", "actions", "timeout", "allow_agent") {
		return false
	}
	t := redfish.Target{Origin: origin, SystemID: str(m, "system_id"), Actions: names, CAFile: ca, Timeout: 1}
	chassis := m["chassis_id"] != nil || m["chassis_uuid"] != nil || m["serial_number"] != nil
	switch {
	case m["processor_id"] != nil || m["processor_serial_number"] != nil:
		if chassis || m["system_uuid"] != nil {
			return false
		}
		t.ProcessorID, t.ProcessorSerialNumber = str(m, "processor_id"), str(m, "processor_serial_number")
		if t.ProcessorID == "" || t.ProcessorSerialNumber == "" {
			return false
		}
		c.Resource = digest("redfish-processor:", stationconfig.CompactASCII([]string{strings.ToLower(origin), t.SystemID, t.ProcessorID, t.ProcessorSerialNumber}))
	case m["system_uuid"] != nil && m["system_uuid"] != "":
		t.SystemUUID = uuid(str(m, "system_uuid"))
		if chassis || t.SystemUUID == "" {
			return false
		}
		c.Resource = "redfish:" + t.SystemUUID
	default:
		t.ChassisID, t.ChassisUUID, t.SerialNumber = str(m, "chassis_id"), uuid(str(m, "chassis_uuid")), str(m, "serial_number")
		if strings.ContainsFunc(t.SerialNumber, func(ch rune) bool { return !unicode.IsPrint(ch) }) {
			return false
		}
		c.Resource = digest("redfish-slot:", stationconfig.CompactASCII([]string{t.ChassisUUID, t.SystemID, t.SerialNumber}))
	}
	t.Username, t.Password = "x", "x"
	if !t.Valid() {
		return false
	}
	t.Username, t.Password = "", ""
	c.Redfish = &t
	return true
}
