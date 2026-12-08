package store

import (
	"context"
	"database/sql"
	"net/url"
	"strings"
)

func setMaintenanceOrigin(ctx context.Context, tx *sql.Tx, node, value string) error {
	if value == "" {
		_, err := tx.ExecContext(ctx, "DELETE FROM maintenance_origins WHERE node=?", node)
		return err
	}
	address, err := url.Parse(value)
	if err != nil || address.Scheme != "https" || address.Hostname() == "" || address.User != nil ||
		address.Path != "" || address.RawQuery != "" || address.ForceQuery || address.Fragment != "" {
		return invalid("invalid-maintenance-origin")
	}
	host, err := CertificateName(address.Hostname())
	if err != nil {
		return err
	}
	var assigned bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM station_certificate_names
		WHERE node=? AND name=? AND position IS NOT NULL)`, node, host).Scan(&assigned); err != nil {
		return err
	}
	// Stale station configuration must not stop the scheduler's normal sync.
	if !assigned {
		_, err := tx.ExecContext(ctx, "DELETE FROM maintenance_origins WHERE node=?", node)
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO maintenance_origins(node,origin,hostname) VALUES(?,?,?)
		ON CONFLICT(node) DO UPDATE SET origin=excluded.origin,hostname=excluded.hostname
		WHERE origin<>excluded.origin OR hostname<>excluded.hostname`, node, "https://"+strings.ToLower(address.Host), host)
	return err
}
