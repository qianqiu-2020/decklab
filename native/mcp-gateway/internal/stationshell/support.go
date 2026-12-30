package stationshell

import (
	"regexp"
	"strings"
)

// Support logs are deliberately opt-in. This catches recognizable credential
// lines, including echoed shell arguments. Free-form output can still contain
// private information, so it must never be part of the default report.
var supportSecret = regexp.MustCompile(`(?i)(?:password|passwd|passphrase|secret|token|api[-_]?key|private[-_ ]?key|authorization|cookie|\bpsk|\bwep[-_]?key)\b|\bbearer\s+|decklab-(?:ag|sh)-|/support#[a-z0-9_-]{32}|://[^/\s]+:[^/\s]*@`)

var keyBlock = regexp.MustCompile(`(?i)(?:^|\s)[a-z0-9+/]{64,}={0,2}$`)
var checksum = regexp.MustCompile(`(?i)(?:^|\s)[0-9a-f]{64}$`)

const HiddenSupportLine = "[已隐藏可能含凭据的内容]"

func SensitiveLogLine(s string) bool {
	if strings.ContainsAny(s, "\x1b\r") {
		// An OSC sequence can itself contain credentials, while an ANSI
		// style change can split a word. Check both forms before exporting.
		if supportSecret.MatchString(s) {
			return true
		}
		s = Clean([]byte(s))
	}
	return WirelessCredentials(s) || supportSecret.MatchString(s) || keyBlock.MatchString(s) && !checksum.MatchString(s)
}
