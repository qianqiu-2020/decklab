//go:build decklab_registry_slice

package stationcore

import (
	"net/http"
	"regexp"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationlease"
)

var fleetActor = regexp.MustCompile(`^fleet/(?:inventory|[a-zA-Z0-9._-]{0,32}/[a-f0-9]{32})$`)
var fleetAgent = regexp.MustCompile(`^shared-agent/[a-f0-9]{16}$`)

// parseFleet runs on the collector's private listener. The public Web
// service creates these headers from its own mailbox or a verified grant;
// a client-supplied actor or nested proof must never be sufficient.
func (r *request) parseFleet(h http.Header) error {
	trusted := slices.Equal(h.Values("X-DeckLab-Fleet"), []string{"1"}) && fleetActor.MatchString(r.actor) && slices.Equal(h.Values("X-DeckLab-Actor"), []string{r.actor})
	if strings.HasPrefix(r.actor, "fleet/") && !trusted {
		return problem(403, "center actor requires a trusted station")
	}
	if raw, has := r.data["fleet_claim"]; has {
		if !trusted || r.path != "input-claim" || r.data["scope"] != "board" || r.actor == "fleet/inventory" || text(r.data, "serial") == "" || text(r.data, "connection_id") == "" {
			return problem(403, "center allocation requires a trusted grant")
		}
		grant, _ := raw.(object)
		deadline, err := intField(grant, "expires_before", -1, 0, 1<<63-1)
		if err != nil || deadline < 0 || len(grant) != 3 || text(grant, "id") == "" || text(grant, "token") == "" {
			return problem(400, "invalid center allocation")
		}
		// The board registry validates the secret, identifier and expiry in
		// the same transaction that records the original board connection.
		r.data["fleet_claim"] = &stationlease.Allocation{ID: text(grant, "id"), Token: text(grant, "token"), ExpiresBefore: deadline}
	}
	p, _ := r.data["execution_lease"].(object)
	_, delegated := p["delegate"]
	if delegated || h.Get("X-DeckLab-Fleet-Delegate") != "" {
		if !slices.Equal(h.Values("X-DeckLab-Fleet-Delegate"), []string{"1"}) || !slices.Equal(h.Values("X-DeckLab-Actor"), []string{r.actor}) ||
			!slices.Equal(h.Values("X-DeckLab-Grant-Generation"), []string{"0"}) || !fleetAgent.MatchString(r.actor) || text(p, "delegate") != r.actor ||
			r.path == "input-renew" || (r.path == "input-claim" || r.path == "input-release") && (r.data["scope"] == "board" || r.data["scope"] == "channel") || p["channel"] != nil {
			return problem(403, "center delegation requires a verified maintenance grant")
		}
		delete(p, "delegate")
		proof, err := r.proof()
		if err != nil {
			return err
		}
		proof.Delegate = r.actor
		r.temporary = proof
		delete(r.data, "execution_lease")
	} else if trusted && r.path == "image-download" {
		// Image downloads have no lease field in their persistent task input.
		proof, err := r.proof()
		if err != nil {
			return err
		}
		r.temporary = proof
		delete(r.data, "execution_lease")
	}
	return nil
}
