// Package store owns the center's durable state and station mailbox.
package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

// Error is safe to return to a caller. Other database errors stay server-side.
type Error struct {
	Status int
	Code   string
}

func (e *Error) Error() string { return e.Code }

func invalid(code string) error { return &Error{400, code} }
func denied() error             { return &Error{401, "invalid-token"} }

type Store struct {
	db               *sql.DB
	writeGate        chan struct{}
	work             workSignals
	pendingWork      []string // guarded by writeGate, published at commit
	projects         workSignals
	pendingProjects  []string // guarded by writeGate, published at commit
	now              func() time.Time
	heartbeatTimeout time.Duration
}

func Open(ctx context.Context, path string) (*Store, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	permErr := file.Chmod(0600)
	closeErr := file.Close()
	if err := errors.Join(permErr, closeErr); err != nil {
		return nil, err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(absolute),
		RawQuery: "_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	// Use a persistent connection. All state changes still use SQLite's write
	// lock, including changes submitted by a separate administrative process.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, writeGate: make(chan struct{}, 1), now: time.Now, heartbeatTimeout: 90 * time.Second}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func transaction[T any](ctx context.Context, s *Store, action func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	// Keep the station polls in arrival order when a busy node immediately
	// submits another request. database/sql can otherwise choose any waiter.
	select {
	case s.writeGate <- struct{}{}:
		defer func() {
			s.pendingWork = nil
			s.pendingProjects = nil
			<-s.writeGate
		}()
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	out, err := action(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	for _, node := range s.pendingWork {
		s.work.notify(node)
	}
	for _, project := range s.pendingProjects {
		s.projects.notify(project)
	}
	return out, nil
}

func digest(value string) string {
	hash := sha256.Sum256([]byte(value))
	return hex.EncodeToString(hash[:])
}

func credentialHash(token string) (string, error) {
	if len(token) < 32 || len(token) > 256 || utf8.RuneCountInString(token) != len(token) {
		return "", denied()
	}
	for _, b := range []byte(token) {
		if b > 127 {
			return "", denied()
		}
	}
	return digest(token), nil
}

func randomID() string { return hex.EncodeToString(randomBytes(16)) }

func randomBytes(length int) []byte {
	b := make([]byte, length)
	rand.Read(b)
	return b
}

func credential() string { return base64.RawURLEncoding.EncodeToString(randomBytes(32)) }

func validText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && utf8.RuneCountInString(value) <= max &&
		!strings.ContainsFunc(value, func(r rune) bool { return !unicode.IsPrint(r) })
}

func canonicalJSON(value any) (string, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	// The existing fleet hashes Python's canonical JSON. Go still escapes
	// U+2028 and U+2029 with SetEscapeHTML disabled. Normalize only JSON string
	// escapes that represent these runes, leaving a literal backslash intact.
	s := strings.TrimSuffix(buf.String(), "\n")
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch {
			case strings.HasPrefix(s[i:], "\\u2028"):
				out.WriteRune('\u2028')
				i += 5
				continue
			case strings.HasPrefix(s[i:], "\\u2029"):
				out.WriteRune('\u2029')
				i += 5
				continue
			default:
				out.WriteByte(s[i])
				i++
			}
		}
		out.WriteByte(s[i])
	}
	return out.String(), nil
}

var stationVersion = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$`)

func (s *Store) cutoff() int64 { return s.now().Add(-s.heartbeatTimeout).Unix() }

func (s *Store) projectFor(ctx context.Context, db *sql.Tx, token string) (string, error) {
	if token == "" && BrowserSession(ctx) != "" {
		return s.browserProject(ctx, db)
	}
	hash, err := credentialHash(token)
	if err != nil {
		return "", err
	}
	var project string
	err = db.QueryRowContext(ctx, "SELECT project FROM projects WHERE token=?", hash).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return "", denied()
	}
	return project, err
}

func (s *Store) Project(ctx context.Context, token string) (string, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (string, error) { return s.projectFor(ctx, tx, token) })
}

func readRows[T any](rows *sql.Rows, err error, scan func(*sql.Rows) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]T, 0)
	for rows.Next() {
		row, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func decodeJSON(data string, output any) error {
	decoder := json.NewDecoder(strings.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(output); err != nil {
		return fmt.Errorf("decode persisted fleet state: %w", err)
	}
	return nil
}
