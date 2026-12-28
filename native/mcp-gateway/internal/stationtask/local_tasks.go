//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"unicode/utf16"
)

// These operations use the same validation, ownership and state transitions
// as the original pipe. No external client can supply a transaction record.
type Admission = boardAdmission
type Accepted = desktopAdmissionResult
type Transition = boardTransition
type Prior = boardRequestMatch

func (r *LocalRegistry) Match(ctx context.Context, q Prior) (*string, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (*string, error) { return matchBoardRequest(ctx, c, q) })
}
func (r *LocalRegistry) Admit(ctx context.Context, q Admission) (Accepted, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (Accepted, error) { return acceptBoard(ctx, c, q) })
}
func (r *LocalRegistry) Change(ctx context.Context, q Transition) (bool, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) { return changeBoard(ctx, c, q) })
}
func (r *LocalRegistry) Queue(ctx context.Context, q QueueRequest) (bool, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) { return Schedule(ctx, c, q) })
}
func BlockingTask(err error) string {
	var c *resourceTaskConflict
	if errors.As(err, &c) && taskReceiptID.MatchString(c.TaskID) {
		return c.TaskID
	}
	return ""
}

// Bind new request IDs to exactly the same compact sorted ASCII JSON that
// earlier releases used. This includes non-BMP surrogate pairs. EscapeHTML
// must stay disabled or shell redirections will get a different digest.
func canonicalInput(doc map[string]any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if e := enc.Encode(doc); e != nil {
		return nil, &QueueFailure{400, "invalid task request input"}
	}
	var raw bytes.Buffer
	for _, r := range b.String()[:b.Len()-1] {
		switch {
		case r < 127:
			raw.WriteByte(byte(r))
		case r <= 0xffff:
			fmt.Fprintf(&raw, "\\u%04x", r)
		default:
			a, c := utf16.EncodeRune(r)
			fmt.Fprintf(&raw, "\\u%04x\\u%04x", a, c)
		}
		if raw.Len() > 65536 {
			return nil, &QueueFailure{413, "task request input too large"}
		}
	}
	return raw.Bytes(), nil
}

var keyUnavailable = &QueueFailure{503, "private task request key is unavailable or not owner-only"}

func initKey(ctx context.Context, c *sql.Conn, base, path string) error {
	var prior bool
	// Do not create a fresh key when a request may still have a receipt. A
	// backup must restore both the database and the original owner-only key.
	err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM flash_requests r JOIN tasks t ON t.id=r.task_id
 WHERE t.kind IN ('identify','ssh-enable','ssh-connect','adb-connect','file-copy','file-upload',
 'file-download','hardware-power-on','hardware-power-off','hardware-reset','hardware-enter-download',
 'hardware-wake','hardware-flash','hardware-driver','adb-command','ssh-command','serial-command','command-session','serial-rescue','board-test','case-plan'))`).Scan(&prior)
	if err != nil {
		return err
	}
	if prior {
		return &QueueFailure{503, "restore the original private task request key"}
	}
	tmp, e := os.CreateTemp(base, ".task-request-key-")
	if e != nil {
		return keyUnavailable
	}
	defer os.Remove(tmp.Name())
	var data [32]byte
	rand.Read(data[:])
	if _, e = tmp.Write(data[:]); e == nil {
		e = tmp.Sync()
	}
	if tmp.Close() != nil || e != nil {
		return keyUnavailable
	}
	if e = os.Link(tmp.Name(), path); e != nil && !errors.Is(e, os.ErrExist) {
		return keyUnavailable
	}
	if runtime.GOOS != "windows" {
		dir, e := os.Open(base)
		if e != nil {
			return keyUnavailable
		}
		defer dir.Close()
		if dir.Sync() != nil {
			return keyUnavailable
		}
	}
	return nil
}

func (r *LocalRegistry) Digest(ctx context.Context, doc map[string]any) (string, error) {
	raw, e := canonicalInput(doc)
	if e != nil {
		return "", e
	}
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (string, error) {
		if !r.hasKey {
			path := filepath.Join(r.base, ".task-request-hmac.key")
			if _, e := os.Lstat(path); errors.Is(e, os.ErrNotExist) {
				if err := initKey(ctx, c, r.base, path); err != nil {
					return "", err
				}
			}
			key, e := readKey(path)
			if e != nil {
				return "", e
			}
			r.key, r.hasKey = key, true
		}
		h := hmac.New(sha256.New, r.key[:])
		h.Write(raw)
		return hex.EncodeToString(h.Sum(nil)), nil
	})
}

type CommandOrigin = serialCaseContext
type CommandOptions = remoteBoardAdmission
type CommandSource = remoteBoardInput

func (c *serialCaseContext) Valid() bool { return c.valid() }

type OperationRecovery = manualRecoveryRequest

func (r *LocalRegistry) Recover(ctx context.Context, q OperationRecovery) (bool, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) {
		return recoverSupportedOperation(ctx, c, q, true, true)
	})
}
