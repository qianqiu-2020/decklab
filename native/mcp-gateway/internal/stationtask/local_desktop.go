//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
)

type DesktopAdmission = desktopAdmission
type DesktopTransition = desktopTransition

func (r *LocalRegistry) AdmitDesktop(ctx context.Context, q DesktopAdmission) (Accepted, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (Accepted, error) { return acceptDesktopTask(ctx, c, q, true) })
}
func (r *LocalRegistry) ChangeDesktop(ctx context.Context, q DesktopTransition) (bool, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) { return changeDesktopTask(ctx, c, q, true) })
}
func (r *LocalRegistry) DesktopConflict(ctx context.Context, serial string) (bool, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (bool, error) {
		var conflict bool
		e := c.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)", serial).Scan(&conflict)
		return conflict, e
	})
}
func (r *LocalRegistry) DesktopActivity(ctx context.Context, serial, actor, action, detail string) error {
	_, err := useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) {
		a := desktopActivity{Serial: serial, Actor: actor, Action: action, Detail: detail}
		if action == "desktop-disconnect-previous" || action == "desktop-live-ended" {
			return recordTaskActivity(ctx, c, a)
		}
		return recordDesktopActivity(ctx, c, a)
	})
	return err
}

// Previous collectors used sorted ASCII JSON with spaces for public actions
// and the collector request HMAC for secret and clipboard inputs.
func (r *LocalRegistry) DesktopDigest(ctx context.Context, m map[string]any) (string, error) {
	if m["action"] == "secret" || m["action"] == "clipboard" {
		return r.Digest(ctx, m)
	}
	raw, e := canonicalInput(m)
	if e != nil {
		return "", e
	}
	spaced := make([]byte, 0, len(raw)+32)
	quoted := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		spaced = append(spaced, c)
		if quoted && c == '\\' {
			i++
			spaced = append(spaced, raw[i])
			continue
		}
		if c == '"' {
			quoted = !quoted
		}
		if !quoted && (c == ',' || c == ':') {
			spaced = append(spaced, ' ')
		}
	}
	hash := sha256.Sum256(spaced)
	return hex.EncodeToString(hash[:]), nil
}
