//go:build decklab_registry_slice

package stationfleet

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
)

const SessionSeconds int64 = 15 * 60

func (n *Node) maintenanceKey(ctx context.Context, c settings) (string, error) {
	result, err := n.center(ctx, c.Center, "maintenance-key", c.Token, nil)
	if err != nil {
		return "", err
	}
	if result["algorithm"] != "Ed25519" || str(result, "public_key") == "" {
		return "", issue(502, "中心没有返回有效的维护签名密钥")
	}
	return str(result, "public_key"), nil
}

func (n *Node) Allowed(node, serial string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c, err := n.config(ctx)
	return err == nil && node == c.ID && c.enabled(serial)
}

var notEnabled = issue(403, "当前工位未开放该板卡的维护权限", "station-maintenance-not-enabled")
var inactive = issue(409, "工位租约已结束或需要核实", "maintenance-lease-inactive")
var bindingChanged = issue(409, "板卡接线已变化，请从中心重新获取权限", "maintenance-binding-changed")

// Lease is called only for a signed allocation grant. The private proof goes
// to the collector, never into the grant or the public access response.
func (n *Node) Lease(ctx context.Context, grant stationaccess.Grant) (object, error) {
	if grant.Fleet == nil {
		return nil, notEnabled
	}
	a, _, err := n.lease(ctx, *grant.Fleet, grant.Serial)
	if err != nil {
		return nil, err
	}
	return object{"key": a.key, "binding": a.binding, "lease_id": a.lease, "generation": a.generation, "token": a.token}, nil
}
func (n *Node) lease(ctx context.Context, m stationaccess.Maintenance, serial string) (allocation, int64, error) {
	c, err := n.config(ctx)
	if err != nil {
		return allocation{}, 0, err
	}
	if m.Node != c.ID || !c.enabled(serial) || !idPattern.MatchString(m.Allocation) {
		return allocation{}, 0, notEnabled
	}
	db, err := n.database(ctx, false)
	if err != nil {
		return allocation{}, 0, err
	}
	a, err := lookup(ctx, db, m.Allocation)
	if err != nil {
		return allocation{}, 0, err
	}
	if a.state != "active" || a.generation < 1 || a.token == "" || a.serial != serial || a.resource != m.Resource || a.binding != m.Connection {
		return allocation{}, 0, inactive
	}
	answer, err := n.center(ctx, c.Center, "maintenance-allocations/"+m.Allocation, c.Token, nil)
	if err != nil {
		if failure(err).Code == "maintenance-lease-inactive" {
			return allocation{}, 0, inactive
		}
		return allocation{}, 0, err
	}
	expires, ok := integer(answer["expires"])
	if !ok || expires <= time.Now().Unix() {
		return allocation{}, 0, inactive
	}
	current, err := n.config(ctx)
	if err != nil {
		return allocation{}, 0, err
	}
	again, err := lookup(ctx, db, m.Allocation)
	if err != nil {
		return allocation{}, 0, err
	}
	if current.ID != c.ID || current.Revision != c.Revision || !current.enabled(serial) || again != a {
		return allocation{}, 0, inactive
	}
	return a, expires, nil
}

func (n *Node) Redeem(ctx context.Context, value, purpose, station string, store *stationaccess.Store) (string, stationaccess.Grant, error) {
	var empty stationaccess.Grant
	c, err := n.config(ctx)
	if err != nil {
		return "", empty, err
	}
	if !c.Enrolled || !strings.HasPrefix(c.Center, "https://") || len(c.Maintenance) == 0 {
		return "", empty, notEnabled
	}
	if station == "" || station != n.PublicOrigin() {
		return "", empty, bindingChanged
	}
	key, err := n.maintenanceKey(ctx, c)
	if err != nil {
		return "", empty, err
	}
	ticket, err := stationaccess.VerifyTicket(value, key, c.Center, station, c.ID, purpose, time.Now())
	if errors.Is(err, stationaccess.ErrExpired) {
		return "", empty, issue(403, err.Error(), "maintenance-ticket-expired")
	}
	if err != nil {
		return "", empty, issue(403, "维护票据无效或属于其他工位", "invalid-maintenance-ticket")
	}
	if !c.enabled(ticket.Serial) {
		return "", empty, notEnabled
	}
	devices, err := n.devices(ctx)
	if err != nil {
		return "", empty, err
	}
	row := devices[ticket.Serial]
	if row == nil || row["connection_id"] != ticket.Connection || resourceID(row) != ticket.Resource {
		return "", empty, bindingChanged
	}
	var expiry int64
	label := "中心维护 · " + truncate(ticket.Project, 48)
	if ticket.Allocation != "" {
		_, expiry, err = n.lease(ctx, ticket.Maintenance, ticket.Serial)
		if err != nil {
			return "", empty, err
		}
		label = "中心维护 · " + truncate(ticket.Project, 43) + " · " + ticket.Allocation[:8]
	}
	guard, err := lock(ctx, filepath.Join(n.base, "fleet-node.settings"))
	if err != nil {
		return "", empty, err
	}
	defer guard.Close()
	current, err := n.config(ctx)
	if err != nil {
		return "", empty, err
	}
	if current.ID != ticket.Node || current.Revision != c.Revision || !current.enabled(ticket.Serial) || station != n.PublicOrigin() {
		return "", empty, bindingChanged
	}
	ttl := SessionSeconds
	if expiry > 0 {
		ttl = min(ttl, expiry-time.Now().Unix()-1)
		if ttl <= 0 {
			return "", empty, inactive
		}
	}
	secret, grant, err := store.Issue(ctx, stationaccess.GrantRequest{Scope: "device", Serial: ticket.Serial, TTL: &ttl, Role: "maintainer", Name: label, Fleet: &ticket})
	if errors.Is(err, stationaccess.ErrDenied) {
		return "", empty, issue(403, "维护票据已使用或已过期，请回中心重新获取", "authorization-revoked")
	}
	return secret, grant, err
}
