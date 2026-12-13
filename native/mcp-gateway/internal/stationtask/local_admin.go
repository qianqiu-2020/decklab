//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"
)

// These operations run under the collector's exclusive lock, without a
// collector startup, task recovery or attachment to any hardware.
func ImportIdentity(ctx context.Context, tx *sql.Tx, serial, label, host, path, device string) error {
	info, e := json.Marshal(map[string]any{"serial": serial, "hostname": host, "ips": []string{}})
	if e != nil {
		return e
	}
	q := IdentityRequest{Action: "bind", Serial: serial, Info: info, Label: &label, Path: path, Device: device}
	if e = validateBoardIdentity(q); e != nil {
		return e
	}
	_, e = upsertBoardIdentity(ctx, tx, q, float64(time.Now().UnixMicro())/1e6)
	return e
}

func ValidConflictReason(reason string) bool { return validIdentityConflictReason(reason) }
func ResolveIdentity(ctx context.Context, tx *sql.Tx, serial, reason string, detected float64) error {
	if !validIdentityConflictReason(reason) {
		return errors.New("解除冲突须填写核实原因")
	}
	row, e := readBoardRegistryRow(ctx, tx, serial)
	if e != nil {
		return e
	}
	if row == nil {
		return errors.New("档案不存在，无法核实冲突归属")
	}
	return resolveRegistryConflict(ctx, tx, serial, &boardConflictResolution{Actor: "admin", DetectedAt: detected, Reason: reason}, float64(time.Now().UnixMicro())/1e6)
}

// RepairIdentity requires the exact identity read during the archive
// preflight. Only proven references follow a corrected serial.
func RepairIdentity(ctx context.Context, tx *sql.Tx, old, serial, original string) error {
	row, e := readBoardRegistryRow(ctx, tx, old)
	if e != nil {
		return e
	}
	if row == nil || string(row.Info) != strings.TrimSpace(original) || !validRegistrySerial(serial) {
		return errors.New("原档案已变化，无法更改身份")
	}
	var conflict bool
	if e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)", serial).Scan(&conflict); e != nil {
		return e
	}
	if conflict {
		return errors.New("目标序列号已确认不唯一")
	}
	var info map[string]json.RawMessage
	if json.Unmarshal(row.Info, &info) != nil || info == nil {
		return errors.New("档案内容无效")
	}
	now := float64(time.Now().UnixMicro()) / 1e6
	var detail string
	_ = json.Unmarshal(info["serial_source"], &detail)
	source, action := "verified-manual", "identity-confirmed"
	if old != serial {
		var held bool
		if e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)", "board:"+old).Scan(&held); e != nil {
			return e
		}
		if held {
			return errors.New("开发板刷机维护占用尚未释放，不能修改身份")
		}
		source, action, detail = "verified-correction", "identity-corrected", old
		if _, ok := info["reported_serial"]; !ok {
			info["reported_serial"], _ = json.Marshal(old)
		}
		if _, e = tx.ExecContext(ctx, "PRAGMA defer_foreign_keys=ON"); e != nil {
			return e
		}
	}
	info["serial"], _ = json.Marshal(serial)
	info["serial_source"], _ = json.Marshal(source)
	info["identity_status"], _ = json.Marshal("confirmed")
	raw, e := json.Marshal(info)
	if e != nil {
		return e
	}
	if old != serial {
		if _, e = tx.ExecContext(ctx, "UPDATE boards SET serial=?,info=? WHERE serial=?", serial, string(raw), old); e != nil {
			return e
		}
		if e = migrateBoardReferences(ctx, tx, old, serial, now); e != nil {
			return e
		}
	} else if _, e = tx.ExecContext(ctx, "UPDATE boards SET info=? WHERE serial=?", string(raw), serial); e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, "INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,'admin',?,?)", serial, now, action, detail)
	return e
}
func ReadBoardAudit(ctx context.Context, base, key string) (*sql.DB, error) {
	return (terminalAuditFiles{directory: filepath.Join(base, "terminal-input-audits")}).open(ctx, key, "ro")
}
