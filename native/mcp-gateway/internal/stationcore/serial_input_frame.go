//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

// Ask for one complete answer on a new line. A terminal echo, an older
// acknowledgement or a partial prompt cannot advance the sender. Do not
// include the collected text or the payload in errors.
func (c console) inputAnswer(line, id string, timeout time.Duration) (string, error) {
	start := c.raw().cursor()
	if err := c.write(line + c.a.newline); err != nil {
		return "", err
	}
	var value string
	tag := []byte("\n__SD_A_" + id + ":")
	_, err := c.wait(start, timeout, func(b []byte) bool {
		_, rest, ok := bytes.Cut(b, tag)
		if !ok {
			return false
		}
		answer, _, ok := bytes.Cut(rest, []byte("\n"))
		if ok {
			value = string(bytes.TrimSuffix(answer, []byte("\r")))
		}
		return ok
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return "", problem(504, stationtask.SerialInputCheckTimeout)
	}
	return value, err
}

const inputPartTimeout = 4 * time.Second

// The input transport starts with a tool probe that itself spans many
// lines. Pace and acknowledge that probe just like the subsequent data,
// verification and cleanup frames. Shell syntax only becomes executable
// after the complete encoded frame (including its nonce) was checked.
func (c console) stageTransfer(command, nonce string) error {
	// Detect the optional digest tool before creating anything on the board.
	// The two words in the printf input cannot echo the response verbatim.
	answer, err := c.inputAnswer(`command -v sha256sum >/dev/null;printf '\n__SD_A_%s:%s\n' `+nonce+` "$?"`, nonce, inputPartTimeout)
	if err != nil {
		return err
	}
	payload := stationshell.ProbePayload(command, nonce)
	switch answer {
	case "0":
		return c.stageHashed(payload)
	case "1", "127":
		return c.stagePortable(payload)
	default:
		return problem(409, stationtask.SerialInputMismatch)
	}
}

// Each digest covers the actual shell variable, including every preceding
// part. Never accept the terminal echo as evidence that an assignment
// succeeded. The challenge is separate from the data being assigned.
func (c console) stageHashed(payload string) error {
	h := sha256.New()
	prefix := "__decklab_transfer="
	for left := payload; left != ""; {
		n := min(len(left), 96)
		part := left[:n]
		_, _ = h.Write([]byte(part))
		tag := randomID()
		line := prefix + "'" + part + `';printf '\n__SD_A_%s:' ` + tag + `;printf %s "$__decklab_transfer"|sha256sum`
		got, err := c.inputAnswer(line, tag, inputPartTimeout)
		if err != nil {
			return err
		}
		if got != hex.EncodeToString(h.Sum(nil))+"  -" {
			return problem(409, stationtask.SerialInputMismatch)
		}
		left = left[n:]
		prefix = "__decklab_transfer=$__decklab_transfer"
	}
	return nil
}

// On minimal systems without sha256sum, use the same encoded readback
// as stageProbe. The final check covers ordering and concatenation too.
// Allow a slow UART more than one part timeout to return the whole frame.
func (c console) stagePortable(payload string) error {
	prefix := "__decklab_transfer="
	for left := payload; left != ""; {
		n := min(len(left), 56)
		tag := randomID()
		line := "__decklab_part='" + left[:n] + "';" + prefix + `$__decklab_part;printf '\n__SD_A_%s:%s:%s\n' ` + tag + ` "${#__decklab_transfer}" "$__decklab_part";unset __decklab_part`
		got, err := c.inputAnswer(line, tag, inputPartTimeout)
		if err != nil {
			return err
		}
		if got != strconv.Itoa(len(payload)-len(left)+n)+":"+left[:n] {
			return problem(409, stationtask.SerialInputMismatch)
		}
		left = left[n:]
		prefix = "__decklab_transfer=$__decklab_transfer"
	}
	tag := randomID()
	got, err := c.inputAnswer(`printf '\n__SD_A_%s:%s\n' `+tag+` "$__decklab_transfer"`, tag, 30*time.Second)
	if err != nil {
		return err
	}
	if got != payload {
		return problem(409, stationtask.SerialInputMismatch)
	}
	return nil
}
