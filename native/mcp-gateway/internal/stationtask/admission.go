package stationtask

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
)

// admissionSnapshot is collected under the station's task manager lock. The
// manager keeps that lock through the journal insert and worker publication.
type admissionSnapshot struct {
	Active          int    `json:"active"`
	Limit           int    `json:"limit"`
	Closing         bool   `json:"closing"`
	ExistingID      string `json:"existing_id"`
	ExistingDigest  string `json:"existing_digest"`
	SubmittedDigest string `json:"submitted_digest"`
}

type admission struct {
	Action string `json:"action"`
	TaskID string `json:"task_id"`
}

func admit(snapshot admissionSnapshot) (admission, error) {
	if snapshot.Active < 0 || snapshot.Limit < 0 {
		return admission{}, errors.New("invalid worker capacity")
	}
	if snapshot.ExistingID != "" {
		if subtle.ConstantTimeCompare([]byte(snapshot.ExistingDigest), []byte(snapshot.SubmittedDigest)) != 1 {
			return admission{Action: "conflict"}, nil
		}
		return admission{Action: "replay", TaskID: snapshot.ExistingID}, nil
	}
	if snapshot.Closing {
		return admission{Action: "stopping"}, nil
	}
	if snapshot.Active >= snapshot.Limit {
		return admission{Action: "busy"}, nil
	}
	var identity [12]byte
	if _, err := rand.Read(identity[:]); err != nil {
		return admission{}, err
	}
	return admission{Action: "create", TaskID: hex.EncodeToString(identity[:])}, nil
}
