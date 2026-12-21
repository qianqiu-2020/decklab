package stationtask

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/strictjson"
)

type transferChannelLabels struct {
	Channel            string `json:"channel"`
	SourceChannel      string `json:"source_channel"`
	DestinationChannel string `json:"destination_channel"`
}

type transferEndpoint struct {
	Kind          string  `json:"kind"`
	State         string  `json:"state"`
	Name          string  `json:"name"`
	Device        string  `json:"device"`
	Serial        string  `json:"serial"`
	ConnectionID  string  `json:"connection_id"`
	Path          string  `json:"path"`
	Channel       string  `json:"channel"`
	Bytes         *int64  `json:"bytes"`
	VerifiedBytes *int64  `json:"verified_bytes"`
	Attempted     *int64  `json:"attempted_bytes"`
	StartedAt     float64 `json:"started_at"`
	FinishedAt    float64 `json:"finished_at"`
}

type transferStage struct {
	Phase string  `json:"phase"`
	At    float64 `json:"at"`
}

type transferEvidence struct {
	Direction       string           `json:"direction"`
	Source          transferEndpoint `json:"source"`
	Destination     transferEndpoint `json:"destination"`
	TotalBytes      *int64           `json:"total_bytes"`
	SHA256          string           `json:"sha256"`
	Stages          []transferStage  `json:"stages"`
	FailedSide      string           `json:"failed_side"`
	FailedOperation string           `json:"failed_operation"`
}

type transferProgress struct {
	transferChannelLabels
	Done     *int64           `json:"done"`
	Total    *int64           `json:"total"`
	Phase    string           `json:"phase"`
	Transfer transferEvidence `json:"transfer"`
}

type transferResult struct {
	transferChannelLabels
	OK                bool             `json:"ok"`
	Path              string           `json:"path"`
	Size              *int64           `json:"size"`
	SHA256            string           `json:"sha256"`
	Transfer          transferEvidence `json:"transfer"`
	ArtifactID        string           `json:"artifact_id"`
	Overwrite         *bool            `json:"overwrite,omitempty"`
	BootID            string           `json:"boot_id,omitempty"`
	ReservationID     string           `json:"reservation_id,omitempty"`
	LeaseGeneration   int64            `json:"lease_generation,omitempty"`
	Name              string           `json:"name"`
	SourceDevice      string           `json:"source_device"`
	DestinationDevice string           `json:"destination_device"`
	RateDiagnostics   struct {
		EffectiveKiBS   float64 `json:"effective_kib_s"`
		TotalSeconds    float64 `json:"total_s"`
		SourceKiBS      float64 `json:"source_kib_s"`
		DestinationKiBS float64 `json:"destination_kib_s"`
	} `json:"rate_diagnostics"`
}

var transferPhases = []string{"checking", "copying", "uploading", "downloading", "verifying", "completed"}
var transferStates = []string{"waiting", "running", "complete", "failed", "cancelled", "stopped"}

func decodeTransferDocument(raw json.RawMessage, target any) bool {
	fields, err := strictjson.Decode(raw)
	if err != nil || !canonicalTransferFields(fields) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(target) == nil
}

func canonicalTransferFields(value any) bool {
	switch items := value.(type) {
	case map[string]any:
		for key, nested := range items {
			if key != strings.ToLower(key) || !canonicalTransferFields(nested) {
				return false
			}
		}
	case []any:
		for _, nested := range items {
			if !canonicalTransferFields(nested) {
				return false
			}
		}
	}
	return true
}

func verifyTransferEndpoint(endpoint transferEndpoint, destination bool, channel string, total *int64, targets []transferTarget) bool {
	if !slices.Contains(transferStates, endpoint.State) || endpoint.StartedAt < 0 || endpoint.FinishedAt < 0 ||
		endpoint.Bytes == nil || endpoint.VerifiedBytes == nil ||
		*endpoint.VerifiedBytes < 0 || *endpoint.Bytes < *endpoint.VerifiedBytes ||
		(total != nil && *endpoint.Bytes > *total) || destination != (endpoint.Attempted != nil) ||
		(destination && (*endpoint.Attempted < *endpoint.Bytes || total != nil && *endpoint.Attempted > *total)) {
		return false
	}
	if channel == "" {
		return endpoint.Kind == "host" && len(endpoint.Name) <= 255 && endpoint.Device == "" &&
			endpoint.Serial == "" && endpoint.ConnectionID == "" && endpoint.Path == "" && endpoint.Channel == ""
	}
	return endpoint.Kind == "board" && endpoint.Channel == channel && endpoint.Name == "" &&
		(endpoint.Serial != "" || channel == "serial") &&
		endpoint.Device != "" && len(endpoint.Device) <= 1024 && endpoint.Path != "" && len(endpoint.Path) <= 1024 &&
		slices.Contains(targets, transferTarget{endpoint.Serial, endpoint.ConnectionID})
}

func verifyTransferEvidence(transfer transferEvidence, channels transferChannelLabels, kind string, targets []transferTarget) bool {
	if "file-"+transfer.Direction != kind || (transfer.TotalBytes != nil && *transfer.TotalBytes < 0) ||
		(transfer.SHA256 != "" && !desktopDigest.MatchString(transfer.SHA256)) ||
		(transfer.FailedSide != "" && transfer.FailedSide != "source" && transfer.FailedSide != "destination") ||
		(transfer.FailedOperation != "" && !slices.Contains([]string{"preparing", "reading", "writing", "verifying"}, transfer.FailedOperation)) ||
		len(transfer.Stages) == 0 || len(transfer.Stages) > 6 {
		return false
	}
	for _, stage := range transfer.Stages {
		if !slices.Contains(transferPhases, stage.Phase) || stage.At < 0 {
			return false
		}
	}
	validChannel := func(channel string) bool { return channel == "serial" || channel == "adb" || channel == "ssh" }
	var source, destination string
	switch transfer.Direction {
	case "upload", "download":
		if !validChannel(channels.Channel) || channels.SourceChannel != "" || channels.DestinationChannel != "" {
			return false
		}
		if transfer.Direction == "upload" {
			destination = channels.Channel
		} else {
			source = channels.Channel
		}
	case "copy":
		if channels.Channel != "" || !validChannel(channels.SourceChannel) || !validChannel(channels.DestinationChannel) ||
			transfer.Source.ConnectionID == transfer.Destination.ConnectionID {
			return false
		}
		source, destination = channels.SourceChannel, channels.DestinationChannel
	}
	return verifyTransferEndpoint(transfer.Source, false, source, transfer.TotalBytes, targets) &&
		verifyTransferEndpoint(transfer.Destination, true, destination, transfer.TotalBytes, targets)
}

func validateTransferProgress(raw json.RawMessage, kind string, targets []transferTarget) bool {
	var progress transferProgress
	if !decodeTransferDocument(raw, &progress) || progress.Done == nil || progress.Total == nil ||
		*progress.Done < 0 || *progress.Total < *progress.Done || !verifyTransferEvidence(progress.Transfer, progress.transferChannelLabels, kind, targets) {
		return false
	}
	stage := progress.Transfer.Stages[len(progress.Transfer.Stages)-1]
	total := progress.Transfer.TotalBytes
	return stage.Phase == progress.Phase && *progress.Done == *progress.Transfer.Destination.Bytes &&
		(total == nil && *progress.Total == 0 || total != nil && *progress.Total == *total)
}

func validateTransferResult(raw json.RawMessage, kind string, targets []transferTarget) bool {
	return decodeTransferResult(raw, kind, targets) != nil
}

func decodeTransferResult(raw json.RawMessage, kind string, targets []transferTarget) *transferResult {
	var result transferResult
	if !decodeTransferDocument(raw, &result) || !result.OK || len(result.Path) > 1024 ||
		result.Size == nil || result.Transfer.TotalBytes == nil || *result.Size != *result.Transfer.TotalBytes ||
		!desktopDigest.MatchString(result.SHA256) || result.SHA256 != result.Transfer.SHA256 ||
		!verifyTransferEvidence(result.Transfer, result.transferChannelLabels, kind, targets) ||
		result.Transfer.Source.State != "complete" || result.Transfer.Destination.State != "complete" ||
		*result.Transfer.Source.VerifiedBytes != *result.Size || *result.Transfer.Destination.VerifiedBytes != *result.Size ||
		result.Transfer.Stages[len(result.Transfer.Stages)-1].Phase != "completed" ||
		result.RateDiagnostics.EffectiveKiBS < 0 || result.RateDiagnostics.TotalSeconds < 0 ||
		result.RateDiagnostics.SourceKiBS < 0 || result.RateDiagnostics.DestinationKiBS < 0 {
		return nil
	}
	// Old uploads without a lease receipt remain readable. A bound upload
	// must carry the complete set. Never infer evidence from defaults.
	bound := result.Overwrite != nil || result.BootID != "" || result.ReservationID != "" || result.LeaseGeneration != 0
	if bound && (kind != "file-upload" || result.Channel != "adb" || !artifactID.MatchString(result.ArtifactID) ||
		result.Overwrite == nil || !rtcBootID.MatchString(result.BootID) || !boardLeaseID.MatchString(result.ReservationID) || result.LeaseGeneration <= 0) {
		return nil
	}
	if kind == "file-download" {
		if !artifactID.MatchString(result.ArtifactID) || result.Name == "" || result.Name != result.Transfer.Destination.Name ||
			result.Path != result.Transfer.Source.Path || result.SourceDevice != "" || result.DestinationDevice != "" {
			return nil
		}
	} else {
		if !bound && result.ArtifactID != "" || result.Name != "" || result.Path != result.Transfer.Destination.Path {
			return nil
		}
		if kind == "file-copy" {
			if result.SourceDevice != result.Transfer.Source.Device || result.DestinationDevice != result.Transfer.Destination.Device {
				return nil
			}
		} else if result.SourceDevice != "" || result.DestinationDevice != "" {
			return nil
		}
	}
	return &result
}
