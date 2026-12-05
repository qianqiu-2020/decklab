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

type workerCapacity struct {
	Active  int  `json:"active"`
	Limit   int  `json:"limit"`
	Closing bool `json:"closing"`
}

func (capacity *workerCapacity) check() error {
	if capacity == nil {
		return nil
	}
	if capacity.Active < 0 || capacity.Limit < 1 {
		return &QueueFailure{400, "invalid worker capacity"}
	}
	switch capacity.action() {
	case "stopping":
		return &QueueFailure{503, "collector is stopping"}
	case "busy":
		return &QueueFailure{429, "too many active tasks"}
	}
	return nil
}

func (capacity workerCapacity) action() string {
	if capacity.Closing {
		return "stopping"
	}
	if capacity.Active >= capacity.Limit {
		return "busy"
	}
	return "create"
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
	if action := (workerCapacity{Active: snapshot.Active, Limit: snapshot.Limit, Closing: snapshot.Closing}).action(); action != "create" {
		return admission{Action: action}, nil
	}
	var identity [12]byte
	if _, err := rand.Read(identity[:]); err != nil {
		return admission{}, err
	}
	return admission{Action: "create", TaskID: hex.EncodeToString(identity[:])}, nil
}
