package stationconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf16"
)

// ASCIIJSON preserves the separators and UTF-16 escapes used in previous
// wiring revisions. A dashboard may remain open during a service upgrade.
func ASCIIJSON(doc any) string {
	var out strings.Builder
	for _, r := range string(Canonical(doc)) {
		if r < 127 {
			out.WriteRune(r)
			continue
		}
		if r <= 65535 {
			fmt.Fprintf(&out, "\\u%04x", r)
		} else {
			x, y := utf16.EncodeRune(r)
			fmt.Fprintf(&out, "\\u%04x\\u%04x", x, y)
		}
	}
	return out.String()
}

// CompactASCII preserves the JSON layout used by durable flash plans and
// request IDs. Wiring and EEPROM used the spaced variant and retain it.
func CompactASCII(doc any) string {
	var buffer bytes.Buffer
	if json.Compact(&buffer, []byte(ASCIIJSON(doc))) != nil {
		return ""
	}
	return buffer.String()
}
