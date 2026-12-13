//go:build decklab_registry_slice

package stationdb

import (
	"context"
	"database/sql"
	"path/filepath"
)

// OpenFleet upgrades the Web node's independent outbox in place. Keep the
// original unversioned layout readable by the previous Web service.
func OpenFleet(ctx context.Context, path string) (*sql.DB, error) {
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
	if err = upgradeFleet(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func upgradeFleet(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = apply(ctx, tx, []string{
		"CREATE TABLE IF NOT EXISTS settings(id INTEGER PRIMARY KEY, data TEXT NOT NULL)",
		`CREATE TABLE IF NOT EXISTS allocations(id TEXT PRIMARY KEY, resource TEXT NOT NULL,
 key TEXT NOT NULL, serial TEXT NOT NULL, binding TEXT NOT NULL, actor TEXT NOT NULL,
 token TEXT NOT NULL, lease_id TEXT NOT NULL, generation INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL, capabilities TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS commands(id TEXT PRIMARY KEY, signature TEXT NOT NULL,
 allocation TEXT NOT NULL, kind TEXT NOT NULL, receipt TEXT, pending INTEGER NOT NULL DEFAULT 1)`,
		"ALTER TABLE commands ADD COLUMN acknowledged INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE commands ADD COLUMN lease_expires_before REAL",
		"CREATE INDEX IF NOT EXISTS commands_expiring ON commands(acknowledged) WHERE acknowledged>0",
		`CREATE TABLE IF NOT EXISTS terminals(allocation TEXT NOT NULL, sid TEXT NOT NULL,
 channel TEXT NOT NULL, PRIMARY KEY(allocation,sid))`,
		"ALTER TABLE terminals ADD COLUMN start_offset INTEGER",
		"CREATE TABLE IF NOT EXISTS jobs(allocation TEXT NOT NULL, task_id TEXT NOT NULL, PRIMARY KEY(allocation,task_id))",
		`CREATE TABLE IF NOT EXISTS flash_previews(allocation TEXT NOT NULL, plan_id TEXT NOT NULL,
 binding_revision INTEGER NOT NULL, target_id TEXT, target_generation TEXT,
 PRIMARY KEY(allocation,plan_id))`,
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}
