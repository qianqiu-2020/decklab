//go:build decklab_registry_slice

package stationweb

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
)

type channelMCPOrigin struct{}

// A station-owned probe can be independent of a serial console. Do not look
// up a current key here or silently replace the selected connection on open.
// For session operations the collector rechecks the original scope and owner.
func (s *Server) bindChannelAction(r *http.Request, c *invocation) *problem {
	_, demo := s.cfg.Backend.transport.(demoTransport)
	if demo || c.owner && s.admin() == "" && !privateStationRequest(r, s.cfg.Agent.Base) ||
		r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return forbidden
	}
	m := c.payload
	if r.URL.RawQuery != "" || !mediaJSON(r) || m == nil {
		return &problem{400, "通路操作需要 JSON 请求体，不能使用查询参数", ""}
	}
	// A Bearer authenticated as the owner (including embedded MCP) is
	// still an agent. Neither client_id nor a supplied actor grants UI rights.
	id := c.headers.Get("X-DeckLab-Client-Id")
	if has(m, "client_id") {
		if !clientID.MatchString(str(m, "client_id")) || id != "" && m["client_id"] != id {
			return &problem{400, "客户端标识无效或不一致", ""}
		}
		id = str(m, "client_id")
	}
	mcp := r.Context().Value(channelMCPOrigin{}) == s
	browser := !mcp && s.webOwnerAccess(r, c.principal) && one(str(m, "actor"), "", "web") && !strings.HasPrefix(id, "cli-")
	// Namespace the client on the trusted side of the proxy. Only in-process
	// MCP has this context marker. Its ordinary caller ID rotates on restart,
	// while channel receipts must remain visible to the same grant.
	prefix := "api-"
	if mcp {
		prefix, id = "mcpc-", c.actor
		if c.owner {
			id = "web"
		}
	} else if browser {
		prefix = "web-"
	}
	if id != "" {
		c.headers.Set("X-DeckLab-Client-Id", fmt.Sprintf("%s%x", prefix, sha256.Sum256([]byte(id))))
	}
	delete(m, "client_id")
	if !browser {
		c.headers.Set("X-DeckLab-Channel-Agent", "1")
	}
	switch str(m, "action") {
	case "list", "open", "call", "renew", "close", "status":
	case "bind", "recover":
		if !browser {
			return forbidden
		}
	default:
		return &problem{400, "未知的通路操作", "invalid-channel-action"}
	}
	if c.maintainer() {
		if (has(m, "serial") || m["action"] == "open") && m["serial"] != c.grant.Serial {
			return forbidden
		}
		m["serial"] = c.grant.Serial
	}
	// Prevent unrelated API clients that omit their ID from accidentally
	// sharing the same owner's sessions and idempotency keys.
	if id == "" && m["action"] != "list" {
		return &problem{400, "请提供稳定的客户端标识", "missing-channel-client"}
	}
	m["actor"] = c.actor
	if c.owner {
		m["actor"] = "web"
	}
	return nil
}
