package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"

	"decklab/mcp-gateway/internal/stationshell"
)

type remoteBoardInput struct {
	ID     string `json:"id"`
	Size   *int64 `json:"size"`
	SHA256 string `json:"sha256"`
}

type remoteBoardAdmission struct {
	Input  *remoteBoardInput  `json:"input,omitempty"`
	TitanX *serialCaseContext `json:"titanx,omitempty"`
}

type remoteBoardEvidence struct {
	InputSize     *int64             `json:"stdin_size"`
	InputSHA256   string             `json:"stdin_sha256"`
	InputRole     string             `json:"stdin_role"`
	ScriptPreview *string            `json:"script_preview"`
	TitanX        *serialCaseContext `json:"titanx"`
}

func validRemoteInput(size *int64, digest string) bool {
	return size != nil && *size >= 0 && *size <= maxSerialInputBytes && desktopDigest.MatchString(digest)
}

func validRemoteBoardAdmission(kind string, req *remoteBoardAdmission) bool {
	return req == nil || remoteBoardCommand(kind) && (req.Input != nil || req.TitanX != nil) &&
		req.TitanX.valid() && (req.Input == nil ||
		artifactID.MatchString(req.Input.ID) && validRemoteInput(req.Input.Size, req.Input.SHA256))
}

func (e remoteBoardEvidence) valid() bool {
	if !e.TitanX.valid() {
		return false
	}
	if e.InputSize == nil {
		return e.InputSHA256 == "" && e.InputRole == "" && e.ScriptPreview == nil
	}
	return validRemoteInput(e.InputSize, e.InputSHA256) && (e.InputRole == "" || e.InputRole == "command") &&
		(e.ScriptPreview == nil || *e.ScriptPreview == stationshell.HiddenWirelessCommand ||
			len(*e.ScriptPreview) <= 3*int(min(*e.InputSize, 65536)))
}

// The collector claims the existing upload before opening its bytes. The Go
// transaction checks that same claim immediately before recording remote issue.
func readRemoteBoardInput(ctx context.Context, tx *sql.Tx, input remoteBoardInput, actor, serial, task string) (*artifactRecord, error) {
	artifact, err := readArtifact(ctx, tx, input.ID)
	if err != nil {
		return nil, err
	}
	if artifact.Direction != "upload" || !ownsArtifact(artifact, actor, &serial) ||
		artifact.Size != *input.Size || artifact.Received != artifact.Size || artifact.SHA256 != input.SHA256 ||
		(task == "" && artifact.State != "ready") ||
		(task != "" && (artifact.State != "claimed" || artifact.TaskID == nil || *artifact.TaskID != task)) {
		return nil, &QueueFailure{409, "remote command input evidence changed"}
	}
	return artifact, nil
}

func checkRemoteBoardEvidence(ctx context.Context, tx *sql.Tx, req boardTransition, value adbBoardReceipt,
	saved json.RawMessage, binding boardTaskBinding, actor, serial string) error {
	invalid := &QueueFailure{409, "remote command input evidence changed"}
	wanted := binding.Remote
	if wanted == nil {
		if value.InputSize != nil || value.TitanX != nil {
			return invalid
		}
		return nil
	}
	if !reflect.DeepEqual(value.TitanX, wanted.TitanX) || (value.InputSize == nil) != (wanted.Input == nil) {
		return invalid
	}
	if wanted.Input == nil {
		return nil
	}
	if *value.InputSize != *wanted.Input.Size || value.InputSHA256 != wanted.Input.SHA256 {
		return invalid
	}
	if len(saved) != 0 {
		var before adbBoardReceipt
		if json.Unmarshal(saved, &before) != nil || value.InputRole != before.InputRole ||
			binding.Issued && !reflect.DeepEqual(value.ScriptPreview, before.ScriptPreview) {
			return invalid
		}
	}
	if req.Event != "issue" {
		return nil
	}
	artifact, err := readRemoteBoardInput(ctx, tx, *wanted.Input, actor, serial, req.TaskID)
	if err != nil {
		return err
	}
	command := artifact.Name == "titanx-case-command"
	preview := command || artifact.Name == "titanx-case-script" && strings.HasPrefix(value.Command, "file='/tmp/shell-cases/")
	if command != (value.InputRole == "command") || preview != (value.ScriptPreview != nil) {
		return invalid
	}
	return nil
}
