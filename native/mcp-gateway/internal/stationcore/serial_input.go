//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"io"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationshell"
)

func (j *job) stageSerialInput(c console, input *commandInput, receipt, result object, nonce string) (*filePlan, error) {
	file := input.file
	path := stationshell.InputPath(nonce)
	if file.Name == "titanx-case-script" && strings.HasPrefix(text(receipt, "command"), "file='/tmp/shell-cases/") {
		_, reader, e := j.s.artifacts.Read(j.ctx, file.ID, input.owner, "")
		if e != nil {
			return nil, e
		}
		preview, e := io.ReadAll(io.LimitReader(reader, stationartifact.ChunkLimit))
		reader.Close()
		if e != nil {
			return nil, e
		}
		receipt["script_preview"] = commandPreview(preview)
	}
	receipt["stdin_size"], receipt["stdin_sha256"], receipt["stdin_path"] = file.Size, file.SHA256, path
	receipt["serial_window"] = object{"connection_id": c.a.id, "start_off": c.a.stream.cursor()}
	receipt["state"], result["cleanup_confirmed"] = "staging-input", false
	if e := j.changeWithArtifact("stage-input", result, "", file.ID); e != nil {
		return nil, e
	}
	return &filePlan{destination: fileEndpoint{v: j.target, path: path, channel: "serial", link: c.transferLink()}, owner: input.owner, artifact: file.ID}, nil
}

// On pre-dispatch failure clean only the path this task verified. The
// staging directory uses its own ownership cookie. Never glob for siblings.
func (j *job) discardSerialInput(c console, plan *filePlan, receipt, result object, safeToWrite bool) error {
	// A partial staging line can still be in the shell editor. Never
	// append a cleanup command to it or claim that the file was removed.
	clean := safeToWrite && j.removeSerialInput(c, plan, receipt)
	delete(receipt, "started_at")
	receipt["finished_at"] = epoch()
	if clean {
		receipt["state"], result["cleanup_confirmed"] = "input-discarded", true
		return j.change("discard-input", result, "")
	}
	receipt["state"], result["cleanup_confirmed"] = "input-unconfirmed", false
	return j.change("retain", result, "")
}

func (j *job) removeSerialInput(c console, plan *filePlan, receipt object) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(j.ctx), 8*time.Second)
	defer cancel()
	f := stationshell.Quote(plan.destination.path)
	digest := stationshell.Quote(text(receipt, "stdin_sha256"))
	check := "if [ ! -L " + f + " ]; then if [ ! -e " + f + " ]; then echo SD_OK=1; elif [ -f " + f + " ]; then h=$(sha256sum < " + f + `) && [ "${h%% *}" = ` + digest + " ] && rm -f " + f + " && echo SD_OK=1; fi; fi"
	reply, e := c.transferLink().Eval(ctx, check, 5*time.Second)
	return e == nil && !plan.cleanupUnknown && strings.TrimSpace(reply) == "SD_OK=1"
}
