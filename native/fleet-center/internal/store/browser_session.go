package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const BrowserSessionLifetime = 8 * time.Hour

type browserSessionKey struct{}

func WithBrowserSession(ctx context.Context, session string) context.Context {
	return context.WithValue(ctx, browserSessionKey{}, session)
}

func BrowserSession(ctx context.Context) string {
	session, _ := ctx.Value(browserSessionKey{}).(string)
	return session
}

func (s *Store) CreateBrowserSession(ctx context.Context, token, replaced string) (string, error) {
	hash, err := credentialHash(token)
	if err != nil {
		return "", err
	}
	return transaction(ctx, s, func(tx *sql.Tx) (string, error) {
		now := s.now()
		if _, err := tx.ExecContext(ctx, "DELETE FROM project_browser_sessions WHERE expires<=?", now.Unix()); err != nil {
			return "", err
		}
		session := credential()
		result, err := tx.ExecContext(ctx, `INSERT INTO project_browser_sessions SELECT ?,token,?
			FROM projects WHERE token=?`, digest(session), now.Add(BrowserSessionLifetime).Unix(), hash)
		if err != nil {
			return "", err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return "", err
		}
		if count == 0 {
			return "", denied()
		}
		if replaced != "" {
			if _, err := tx.ExecContext(ctx, "DELETE FROM project_browser_sessions WHERE session=?", digest(replaced)); err != nil {
				return "", err
			}
		}
		return session, nil
	})
}

func (s *Store) EndBrowserSession(ctx context.Context, session string) error {
	if session == "" {
		return nil
	}
	_, err := transaction(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		_, err := tx.ExecContext(ctx, "DELETE FROM project_browser_sessions WHERE session=?", digest(session))
		return struct{}{}, err
	})
	return err
}

func (s *Store) browserProject(ctx context.Context, tx *sql.Tx) (string, error) {
	hash, err := credentialHash(BrowserSession(ctx))
	if err != nil {
		return "", err
	}
	var project string
	err = tx.QueryRowContext(ctx, `SELECT p.project FROM project_browser_sessions b
		JOIN projects p ON p.token=b.project_token WHERE b.session=? AND b.expires>?`,
		hash, s.now().Unix()).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return "", denied()
	}
	return project, err
}
