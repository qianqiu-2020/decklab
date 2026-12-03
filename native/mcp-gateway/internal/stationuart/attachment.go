package stationuart

// AttachmentEndpoint identifies a kernel or COM attachment for one scan.
// Identity may be absent on a placeholder connection that never opened.
type AttachmentEndpoint struct {
	Device   string     `json:"device"`
	Identity *[3]uint64 `json:"identity"`
}

type AttachmentObservation struct {
	Key      string              `json:"key"`
	Existing *AttachmentEndpoint `json:"existing"`
	Found    *AttachmentEndpoint `json:"found"`
	Stopped  bool                `json:"stopped"`
}

type AttachmentDecision struct {
	Key    string `json:"key"`
	Retire bool   `json:"retire"`
	Next   string `json:"next"`
}

func sameEndpoint(previous, current *AttachmentEndpoint) bool {
	if previous == nil || current == nil || previous.Device != current.Device {
		return false
	}
	if previous.Identity == nil || current.Identity == nil {
		return previous.Identity == nil && current.Identity == nil
	}
	return *previous.Identity == *current.Identity
}

func reconcileAttachments(observations []AttachmentObservation) []AttachmentDecision {
	result := make([]AttachmentDecision, 0, len(observations))
	for _, row := range observations {
		retire := row.Existing != nil && !sameEndpoint(row.Existing, row.Found)
		step := AttachmentDecision{Key: row.Key, Retire: retire, Next: "none"}
		switch {
		case row.Found == nil:
		case row.Existing == nil:
			step.Next = "create"
		case retire || row.Stopped:
			step.Next = "replace"
		default:
			step.Next = "reuse"
		}
		result = append(result, step)
	}
	return result
}

// ArchiveEvidence is read under the collector's device lock at attachment time.
// The caller applies the answer in the same critical section so an explicit swap
// or live competing connection cannot change the historical record it selects.
type ArchiveEvidence struct {
	Armed             bool `json:"armed"`
	PreviousRecord    bool `json:"previous_record"`
	PreviousBusy      bool `json:"previous_busy"`
	PreviousConflict  bool `json:"previous_conflict"`
	HandoffMatches    bool `json:"handoff_matches"`
	RegistryAvailable bool `json:"registry_available"`
}

func chooseAttachmentArchive(evidence ArchiveEvidence) string {
	switch {
	case evidence.Armed:
		return "unidentified"
	case evidence.PreviousRecord && !evidence.PreviousBusy && !evidence.PreviousConflict:
		return "previous"
	case evidence.HandoffMatches && evidence.RegistryAvailable:
		return "handoff"
	default:
		return "unidentified"
	}
}
