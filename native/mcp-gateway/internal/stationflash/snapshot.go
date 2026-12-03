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
	ErrDuplicateSelector = errors.New("multiple flashing devices occupy the same physical selector")
	endpointPattern      = regexp.MustCompile(`^[1-9][0-9]{0,4}(\.[1-9][0-9]{0,2}){1,15}$`)
	fingerprint          = regexp.MustCompile(`^[a-f0-9]{64}$`)
	targetID             = regexp.MustCompile(`^[a-f0-9]{24}$`)
)

type Observation struct {
	Endpoint    string `json:"endpoint"`
	Fingerprint string `json:"fingerprint"`
}

type StoredTarget struct {
	Observation
	ID         string `json:"id"`
	Generation string `json:"generation"`
	Present    bool   `json:"present"`
}

type Snapshot struct {
	Observed []Observation  `json:"observed"`
	Stored   []StoredTarget `json:"stored"`
}

type Attachment struct {
	ID         string `json:"id"`
	Generation string `json:"generation"`
	Reuse      bool   `json:"reuse"`
}

func (seen Observation) valid() bool {
	return endpointPattern.MatchString(seen.Endpoint) && fingerprint.MatchString(seen.Fingerprint)
}

func newID() (string, error) {
	var bytes [12]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes[:]), nil
}

// Evaluate adapts Plan to the existing local snapshot policy protocol.
func Evaluate(raw json.RawMessage) ([]byte, error) {
	var current Snapshot
	if err := json.Unmarshal(raw, &current); err != nil {
		return nil, errors.New("invalid flash snapshot")
	}
	attachments, err := Plan(current)
	if errors.Is(err, ErrDuplicateSelector) {
		return json.Marshal(map[string]string{"error": "duplicate-selector"})
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string][]Attachment{"attachments": attachments})
}

// Plan returns one target per observed selector, in observation order.
// An absent or changed attachment loses its generation, never its historical
// target ID.
func Plan(current Snapshot) ([]Attachment, error) {
	if current.Observed == nil || current.Stored == nil ||
		len(current.Observed) > maxTargets || len(current.Stored) > maxTargets {
		return nil, errors.New("invalid flash snapshot")
	}
	endpoints := make(map[string]bool, len(current.Observed))
	for _, seen := range current.Observed {
		if !seen.valid() {
			return nil, errors.New("invalid flash observation")
		}
		if endpoints[seen.Endpoint] {
			return nil, ErrDuplicateSelector
		}
		endpoints[seen.Endpoint] = true
	}
	stored := make(map[string]StoredTarget, len(current.Stored))
	for _, old := range current.Stored {
		if !endpoints[old.Endpoint] || stored[old.Endpoint].ID != "" || !targetID.MatchString(old.ID) ||
			!targetID.MatchString(old.Generation) || old.Fingerprint != "" && !fingerprint.MatchString(old.Fingerprint) {
			return nil, errors.New("invalid stored flash attachment")
		}
		stored[old.Endpoint] = old
	}

	attachments := make([]Attachment, 0, len(current.Observed))
	for _, seen := range current.Observed {
		old := stored[seen.Endpoint]
		if old.Present && old.Fingerprint == seen.Fingerprint {
			attachments = append(attachments, Attachment{ID: old.ID, Generation: old.Generation, Reuse: true})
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
		attachments = append(attachments, Attachment{ID: id, Generation: generation})
	}
	return attachments, nil
}
