//go:build decklab_registry_slice

package stationweb

import (
	"net"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/hostnetwork"
)

// Keep an omitted port distinct from an explicit port. A configured :80 or
// :443 accepts omission, but an unqualified host does not grant other ports.
type mcpAuthority struct {
	host string
	port int
}

func parseMCPAuthority(raw string) (mcpAuthority, bool) {
	if raw == "" || strings.Contains(raw, "/") || strings.ContainsFunc(raw, func(r rune) bool { return r > 127 }) {
		return mcpAuthority{}, false
	}
	if _, err := hostnetwork.HTTPSOrigin("https://" + raw); err != nil {
		return mcpAuthority{}, false
	}
	name, port, err := net.SplitHostPort(raw)
	if err != nil {
		return mcpAuthority{host: strings.ToLower(strings.Trim(raw, "[]"))}, true
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return mcpAuthority{strings.ToLower(name), int(n)}, err == nil && n != 0
}

func mcpAliases(raw string) map[mcpAuthority]bool {
	allowed := map[mcpAuthority]bool{}
	for _, item := range strings.Split(raw, ",") {
		value, anyPort := strings.CutSuffix(strings.TrimSpace(item), ":*")
		key, ok := parseMCPAuthority(value)
		if !ok || anyPort && key.port != 0 {
			continue
		}
		if anyPort {
			key.port = -1
		}
		allowed[key] = true
		if key.port == 80 || key.port == 443 {
			allowed[mcpAuthority{host: key.host}] = true
		}
	}
	return allowed
}

func (s *Server) mcpAliasAllowed(raw string) bool {
	if len(s.mcpAliases) == 0 {
		return false
	}
	key, ok := parseMCPAuthority(raw)
	return ok && (s.mcpAliases[key] || s.mcpAliases[mcpAuthority{key.host, -1}])
}
