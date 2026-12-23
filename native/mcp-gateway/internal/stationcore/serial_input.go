//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationtransfer"
)

// Bound the shell variable and the time spent checking each batch, even
// when the payload cannot be compressed.
const serialInputBatch = stationtransfer.InputBatch

// All staging operations, including verification, abort and removal, use this
// one link under the command's writer lock. A successful write alone does not
// mean the shell finished the line. Only a complete nonce-framed response
// allows another command. Never send cleanup into an unfinished shell line.
func (c console) inputLink(simulated bool) stationtransfer.Link {
	// The simulator decodes a complete envelope, with no interactive shell.
	c.staging = !simulated
	eval := c.transferLink().Eval
	blocked := false
	return stationtransfer.Link{
		MaxBatch: serialInputBatch,
		Eval: func(ctx context.Context, script string, timeout time.Duration) (string, error) {
			if blocked {
				return "", problem(409, "serial input frame unconfirmed")
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			// Share one deadline across the delivery checks and the frame itself.
			attempt, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			out, err := eval(attempt, script, timeout)
			blocked = err != nil
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return "", problem(504, stationtask.SerialInputFrameTimeout)
			}
			return out, err
		},
	}
}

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
	return &filePlan{
		destination: fileEndpoint{v: j.target, path: path, channel: "serial", link: c.inputLink(j.s.config.simulated)},
		owner:       input.owner,
		artifact:    file.ID,
		singleInput: c.turns && !j.s.config.simulated,
	}, nil
}

// On pre-dispatch failure clean only the path this task verified. The
// staging directory uses its own ownership cookie. Never glob for siblings.
func (j *job) discardSerialInput(plan *filePlan, receipt, result object, safeToWrite bool) error {
	// A partial staging line can still be in the shell editor. Never
	// append a cleanup command to it or claim that the file was removed.
	clean := safeToWrite && !plan.cleanupUnknown && (plan.inputAbsent || j.removeSerialInput(plan, receipt))
	delete(receipt, "started_at")
	receipt["finished_at"] = epoch()
	if clean {
		receipt["state"], result["cleanup_confirmed"] = "input-discarded", true
		return j.change("discard-input", result, "")
	}
	receipt["state"], result["cleanup_confirmed"] = "input-unconfirmed", false
	return j.change("retain", result, "")
}

func (j *job) removeSerialInput(plan *filePlan, receipt object) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(j.ctx), 8*time.Second)
	defer cancel()
	f := stationshell.Quote(plan.destination.path)
	digest := stationshell.Quote(text(receipt, "stdin_sha256"))
	check := "if [ ! -L " + f + " ]; then if [ ! -e " + f + " ]; then echo SD_OK=1; elif [ -f " + f + " ]; then h=$(sha256sum < " + f + `) && [ "${h%% *}" = ` + digest + " ] && rm -f " + f + " && echo SD_OK=1; fi; fi"
	reply, e := plan.destination.link.Eval(ctx, check, 5*time.Second)
	return e == nil && strings.TrimSpace(reply) == "SD_OK=1"
}
