//go:build decklab_registry_slice

package stationdb

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
)

// ExistingRegistry opens an existing database without schema initialization.
// Offline previews use read-only mode and never change file permissions.
// Writes here are only for the private staging copy during rollback export.
func ExistingRegistry(path string, readOnly bool) (*sql.DB, error) {
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || !filepath.IsAbs(path) {
		return nil, errors.New("unable to open database file")
	}
	mode := "ro"
	if !readOnly {
		mode = "rw"
	}
	db, e := sql.Open("sqlite", dsn(path, mode))
	if e == nil {
		db.SetMaxOpenConns(1)
	}
	return db, e
}
