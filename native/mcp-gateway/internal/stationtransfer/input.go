//go:build decklab_registry_slice

package stationtransfer

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"regexp"
	"strconv"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
)

const InputBatch = 4 * 1024

var inputTarget = regexp.MustCompile("^" + regexp.QuoteMeta(stationshell.InputPath("")) + "[0-9a-f]{24}$")

type inputAbsent struct{ error }

func (e *inputAbsent) Unwrap() error { return e.error }

// InputAbsent reports a pre-write refusal followed by positive evidence
// that neither the staging directory nor the command input exists.
func InputAbsent(err error) bool {
	_, ok := err.(*inputAbsent)
	return ok
}

// Responses on a tty include the frame delimiter's leading newline.
func inputReply(out, want string) bool { return out == want+"\n" || out == want+"\n\n" }

// PutInput stages small, already sealed command input over a turn-taking
// link. This is never used for arbitrary destinations, copies or overwrites.
// Only return an abortable transfer if the receiver positively identified
// an error in our stage. A lost or inconsistent receipt stops all writes.
func PutInput(ctx context.Context, link Link, path string, data []byte, expected string) (*Transfer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !inputTarget.MatchString(path) || link.Eval == nil || link.Pipe != nil || len(data) == 0 || len(data) > min(link.MaxBatch, InputBatch) {
		return nil, fail(400, "无效的串口命令输入")
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != expected {
		return nil, fail(409, "串口命令输入已变化")
	}
	t := &Transfer{link: link, ID: newID(), Direction: "upload", Path: path, target: path, Size: int64(len(data))}
	stage, err := t.stageCommand()
	if err != nil {
		return nil, err
	}
	// Check tools before mkdir. Only an exact pre-mutation reply from
	// this frame may select the portable path. Never replay a lost write.
	fallback := "SD_STREAM=" + t.ID
	size := strconv.Itoa(len(data))
	probe := serialProbe + "command -v ln >/dev/null || need ln\n" + probeUpload
	tools := `[ "$sd_write" = base64 ] && [ "$sd_hash" = board ]`
	body, decompress := data, ""
	if zip := compressed(data); zip != nil {
		body, decompress = zip, " | gzip -d"
		tools += ` && [ "$sd_gzip" = 1 ]`
	}
	write := "printf %s '" + base64.StdEncoding.EncodeToString(body) + "' | base64 -d" + decompress
	check := stats(t.file) + ` && [ "$size" = ` + size + ` ] && [ "${checksum%% *}" = ` + expected + " ]"
	script := probe + `if ! { ` + tools + `; }; then echo ` + fallback +
		`; elif status=$( ` + stage + ` ) && [ "$status" = SD_OK=1 ]; then if ` + t.staged() +
		` && [ "$(wc -c < ` + t.file + `)" = 0 ] && ` + write + " >> " + t.file +
		"; then " + t.publishCommand(check) +
		"; if [ -e " + t.dir + " ] || [ -L " + t.dir + " ]; then echo SD_ERROR=stage; fi" +
		`; else echo SD_ERROR=stage; fi; else echo "$status"; fi) 2>/dev/null`
	out, err := link.Eval(ctx, script, 120*time.Second)
	if err != nil {
		return nil, err
	}
	if inputReply(out, fallback) {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		t, err = Start(ctx, link, "upload", path, int64(len(data)), false)
		if err != nil {
			return t, err
		}
		for len(data) > 0 {
			n := min(len(data), t.BatchSize)
			if err = t.Write(ctx, t.Offset, data[:n], true); err != nil {
				return t, err
			}
			data = data[n:]
		}
		return t, t.Finish(ctx, expected)
	}
	if !inputReply(out, "SD_SIZE="+size+"\nSD_SHA="+expected+"\nSD_OK=1") {
		if inputReply(out, "SD_ERROR=stage") || inputReply(out, "SD_ERROR=create") {
			return t, fail(409, peerError(out))
		}
		if name := field(out, "SD_MISSING"); name != "" && inputReply(out, "SD_MISSING="+name) {
			return nil, t.missingInputTool(ctx, name)
		}
		return nil, fail(502, "串口命令输入校验或落盘失败："+peerError(out))
	}
	t.Offset, t.SHA256, t.finished = t.Size, expected, true
	return t, nil
}

// These exact replies exit before mkdir. Check absence without
// removing anything, even an existing file with the same digest.
func (t *Transfer) missingInputTool(ctx context.Context, name string) error {
	refusal := fail(409, missingTool(name))
	switch name {
	case "wc", "ln", "staging", "decode":
	default:
		return refusal
	}
	if ctx.Err() != nil {
		return refusal
	}
	tag := "SD_ABSENT=" + t.ID
	query := "if [ -x " + t.parent + " ] && [ ! -e " + t.dir + " ] && [ ! -L " + t.dir +
		" ] && [ ! -e " + t.target + " ] && [ ! -L " + t.target + " ]; then echo " + tag + "; fi"
	got, err := t.link.Eval(ctx, query, 20*time.Second)
	if err != nil || !inputReply(got, tag) {
		return refusal
	}
	return &inputAbsent{refusal}
}
