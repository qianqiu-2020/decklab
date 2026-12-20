package stationcases

import (
	"regexp"
	"slices"
	"strings"
)

// Hints for the launch screen only. Branches may be skipped and a dynamic
// channel is unknown until execution. Never return command text or arguments.
var explicitChannel = regexp.MustCompile(`(?:^|[[:space:];|&$(/])case-cli(?:\.exe)?[[:space:]]+[^;|&\n]*?--channel(?:[[:space:]]+|=)["']?(adb|ssh|uart|serial)["']?(?:[[:space:];|&)]|$)`)

func scriptChannels(content string) []string {
	var channels []string
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, match := range explicitChannel.FindAllStringSubmatch(line, -1) {
			name := match[1]
			if name == "uart" {
				name = "serial"
			}
			if !slices.Contains(channels, name) {
				channels = append(channels, name)
			}
		}
	}
	return channels
}
