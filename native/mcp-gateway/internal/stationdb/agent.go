//go:build decklab_registry_slice

package stationdb

import (
	"context"
	"database/sql"
	"path/filepath"
)

// OpenChats upgrades the agent chat and replay tables in place. Keep the
// original unversioned layout readable by the previous Web service.
func OpenChats(ctx context.Context, path string) (*sql.DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = private(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path, "rw"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = upgradeChats(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func upgradeChats(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = apply(ctx, tx, []string{
		"CREATE TABLE IF NOT EXISTS chats(id TEXT PRIMARY KEY,source TEXT NOT NULL,target TEXT NOT NULL,board TEXT NOT NULL,title TEXT NOT NULL,updated INTEGER NOT NULL,last_turn TEXT NOT NULL)",
		"CREATE INDEX IF NOT EXISTS chats_order ON chats(updated DESC,id DESC)",
		"CREATE TABLE IF NOT EXISTS turns(id TEXT PRIMARY KEY,chat_id TEXT NOT NULL REFERENCES chats(id),started INTEGER NOT NULL,state TEXT NOT NULL,message TEXT NOT NULL,answer TEXT,completed INTEGER,desktop_closed INTEGER,verdict TEXT,events TEXT NOT NULL DEFAULT '[]')",
		"CREATE INDEX IF NOT EXISTS turns_order ON turns(chat_id,started,id)",
		"CREATE TABLE IF NOT EXISTS replay_frames(turn_id TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,frame_id TEXT NOT NULL,png BLOB NOT NULL,PRIMARY KEY(turn_id,frame_id))",
		"ALTER TABLE turns ADD COLUMN request_fingerprint TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE chats ADD COLUMN principal TEXT NOT NULL DEFAULT 'web'",
		"ALTER TABLE chats ADD COLUMN principal_name TEXT NOT NULL DEFAULT ''",
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}
