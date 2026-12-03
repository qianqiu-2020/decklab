// Package stationflash reconciles Fastboot observations with a durable target ledger.
package stationflash

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
)

const maxTargets = 128

var (
	endpointPattern = regexp.MustCompile(`^[1-9][0-9]{0,4}(\.[1-9][0-9]{0,2}){1,15}$`)
	fingerprint     = regexp.MustCompile(`^[a-f0-9]{64}$`)
	targetID        = regexp.MustCompile(`^[a-f0-9]{24}$`)
)

type observation struct {
	Endpoint    string `json:"endpoint"`
	Fingerprint string `json:"fingerprint"`
}

type storedTarget struct {
	observation
	ID         string `json:"id"`
	Generation string `json:"generation"`
	Present    bool   `json:"present"`
}

type snapshot struct {
	Observed []observation  `json:"observed"`
	Stored   []storedTarget `json:"stored"`
}

type attachment struct {
	ID         string `json:"id"`
	Generation string `json:"generation"`
	Reuse      bool   `json:"reuse"`
}

func (seen observation) valid() bool {
	return endpointPattern.MatchString(seen.Endpoint) && fingerprint.MatchString(seen.Fingerprint)
}

func newID() (string, error) {
	var bytes [12]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes[:]), nil
}

// Evaluate returns one target per observed selector, in observation order.
// An absent or changed attachment loses its generation, never its historical
// target ID. Only the collector commits the resulting snapshot to SQLite.
func Evaluate(raw json.RawMessage) ([]byte, error) {
	var current snapshot
	if err := json.Unmarshal(raw, &current); err != nil || current.Observed == nil || current.Stored == nil ||
		len(current.Observed) > maxTargets || len(current.Stored) > maxTargets {
		return nil, errors.New("invalid flash snapshot")
	}
	endpoints := make(map[string]bool, len(current.Observed))
	for _, seen := range current.Observed {
		if !seen.valid() {
			return nil, errors.New("invalid flash observation")
		}
		if endpoints[seen.Endpoint] {
			return json.Marshal(map[string]string{"error": "duplicate-selector"})
		}
		endpoints[seen.Endpoint] = true
	}
	stored := make(map[string]storedTarget, len(current.Stored))
	for _, old := range current.Stored {
		if !endpoints[old.Endpoint] || stored[old.Endpoint].ID != "" || !targetID.MatchString(old.ID) ||
			!targetID.MatchString(old.Generation) || old.Fingerprint != "" && !fingerprint.MatchString(old.Fingerprint) {
			return nil, errors.New("invalid stored flash attachment")
		}
		stored[old.Endpoint] = old
	}

	attachments := make([]attachment, 0, len(current.Observed))
	for _, seen := range current.Observed {
		old := stored[seen.Endpoint]
		if old.Present && old.Fingerprint == seen.Fingerprint {
			attachments = append(attachments, attachment{ID: old.ID, Generation: old.Generation, Reuse: true})
			continue
		}
		id := old.ID
		if id == "" {
			var err error
			id, err = newID()
			if err != nil {
				return nil, err
			}
		}
		generation, err := newID()
		if err != nil {
			return nil, err
		}
		attachments = append(attachments, attachment{ID: id, Generation: generation})
	}
	return json.Marshal(map[string][]attachment{"attachments": attachments})
}
