//go:build decklab_registry_slice

package stationaccess

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type Member struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Delegate bool   `json:"delegate"`
	Created  int64  `json:"created"`
	Expires  int64  `json:"expires"`
	Revoked  *int64 `json:"revoked"`
}

const memberFields = "id,name,role,delegate,created,expires,revoked"

func (m *Member) destinations() []any {
	return []any{&m.ID, &m.Name, &m.Role, &m.Delegate, &m.Created, &m.Expires, &m.Revoked}
}
func memberInfo(label, role string) (string, error) {
	if rank(role) == 0 {
		return "", errors.New("请选择有效的协作角色")
	}
	return name(label, true)
}
func (s *Store) Invite(ctx context.Context, label, role string, delegate bool, ttl int64) (string, Member, error) {
	label, err := memberInfo(label, role)
	if err != nil {
		return "", Member{}, err
	}
	if ttl < 60 || ttl > 30*86400 {
		return "", Member{}, errors.New("邀请有效期应介于 1 分钟和 30 天之间")
	}
	now := s.now().Unix()
	token := "member-" + secret()
	m := Member{ID: id(), Name: label, Role: role, Delegate: delegate, Created: now, Expires: now + ttl}
	_, err = s.db.ExecContext(ctx, "INSERT INTO collaborators VALUES(?,?,?,?,?,?,?,NULL)", m.ID, hash(token), m.Name, m.Role, m.Delegate, now, m.Expires)
	if err != nil {
		return "", Member{}, err
	}
	return token, m, nil
}

var sessionFormat = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

func (s *Store) Member(ctx context.Context, token string) (Member, error) {
	if !strings.HasPrefix(token, "member-") || !sessionFormat.MatchString(strings.TrimPrefix(token, "member-")) {
		return Member{}, ErrDenied
	}
	var m Member
	err := s.db.QueryRowContext(ctx, "SELECT "+memberFields+" FROM collaborators WHERE token_hash=? AND revoked IS NULL AND expires>?", hash(token), s.now().Unix()).Scan(m.destinations()...)
	if errors.Is(err, sql.ErrNoRows) {
		return Member{}, ErrDenied
	}
	return m, err
}
func (s *Store) Members(ctx context.Context) ([]Member, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+memberFields+" FROM collaborators ORDER BY created DESC,id DESC LIMIT 200")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Member{}
	for rows.Next() {
		var m Member
		if err = rows.Scan(m.destinations()...); err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

func (s *Store) Change(ctx context.Context, m Member, revoke bool) (bool, error) {
	if !memberID.MatchString(m.ID) {
		return false, errors.New("无效的协作者编号")
	}
	if !revoke {
		label, err := memberInfo(m.Name, m.Role)
		if err != nil {
			return false, err
		}
		m.Name = label
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now := s.now().Unix()
	var result sql.Result
	if revoke {
		result, err = tx.ExecContext(ctx, "UPDATE collaborators SET revoked=COALESCE(revoked,?) WHERE id=?", now, m.ID)
	} else {
		result, err = tx.ExecContext(ctx, "UPDATE collaborators SET name=?,role=?,delegate=? WHERE id=? AND revoked IS NULL AND expires>?", m.Name, m.Role, m.Delegate, m.ID, now)
	}
	if err != nil {
		return false, err
	}
	if n, e := result.RowsAffected(); e != nil || n == 0 {
		return false, e
	}
	// A role reduction and revocation of the affected delegated grants must
	// become visible together. Lower, still-authorized roles keep working.
	q := "UPDATE grants SET revoked=?,revocation_generation=revocation_generation+1 WHERE issuer=? AND revoked IS NULL"
	args := []any{now, m.ID}
	if !revoke && m.Delegate {
		allowed := []string{"observer", "operator", "maintainer"}[:rank(m.Role)]
		q += " AND role NOT IN (?" + strings.Repeat(",?", len(allowed)-1) + ")"
		for _, role := range allowed {
			args = append(args, role)
		}
	}
	if _, err = tx.ExecContext(ctx, q, args...); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func passwordProof(password, token string) string {
	mac := hmac.New(sha256.New, []byte(password))
	mac.Write([]byte(token))
	return fmt.Sprintf("%x", mac.Sum(nil))
}

// AdminSessionSeconds is the fixed lifetime of a new browser session and its cookie.
const AdminSessionSeconds = 48 * 3600

func (s *Store) OpenAdmin(ctx context.Context, password string) (string, error) {
	if password == "" {
		return "", ErrDenied
	}
	token := secret()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	now := s.now().Unix()
	if _, err = tx.ExecContext(ctx, "DELETE FROM administrator_sessions WHERE expires<=?", now); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO administrator_sessions VALUES(?,?,?)", hash(token), passwordProof(password, token), now+AdminSessionSeconds); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return token, nil
}
func (s *Store) Admin(ctx context.Context, token, password string) bool {
	return s.AdminRemaining(ctx, token, password) > 0
}

// AdminRemaining preserves the original login deadline when a browser
// continues that same session on the station's HTTPS origin.
func (s *Store) AdminRemaining(ctx context.Context, token, password string) int {
	if password == "" || !sessionFormat.MatchString(token) {
		return 0
	}
	var proof string
	var expires int64
	now := s.now().Unix()
	if err := s.db.QueryRowContext(ctx, "SELECT password_proof,expires FROM administrator_sessions WHERE token_hash=? AND expires>?", hash(token), now).Scan(&proof, &expires); err != nil ||
		subtle.ConstantTimeCompare([]byte(proof), []byte(passwordProof(password, token))) != 1 {
		return 0
	}
	return int(expires - now)
}
func (s *Store) Logout(ctx context.Context, token string) error {
	if !sessionFormat.MatchString(token) {
		return nil
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM administrator_sessions WHERE token_hash=?", hash(token))
	return err
}
