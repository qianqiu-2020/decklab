//go:build decklab_registry_slice

package stationfleet

import (
	"testing"

	"decklab/mcp-gateway/internal/stationuart"
)

// Inventory and claim both read the collector's JSON link projection. Saved
// credentials alone are not evidence that an SSH service is available.
func TestFleetSSHLinkAdvertisement(t *testing.T) {
	for _, tc := range []struct {
		state     string
		evidence  stationuart.LinkEvidence
		announced bool
	}{
		{"observed", stationuart.LinkEvidence{SshAddress: true, SshService: true}, true},
		{"connected", stationuart.LinkEvidence{SshActive: true}, true},
		{"configured", stationuart.LinkEvidence{SshSaved: true}, false},
		{"last_seen", stationuart.LinkEvidence{SshAddress: true}, false},
	} {
		t.Run(tc.state, func(t *testing.T) {
			tc.evidence.UartAlive = true
			row := asJSON(t, object{"links": stationuart.Links(tc.evidence)})
			if state := obj(obj(row["links"])["ssh"])["state"]; state != tc.state {
				t.Fatalf("collector reported SSH state %v", state)
			}
			caps, online := features(row)
			if !online || !caps["serial"] || caps["ssh"] != tc.announced || caps["ssh-command"] != tc.announced {
				t.Fatalf("unexpected fleet capabilities for online UART: %v", caps)
			}
		})
	}
}
