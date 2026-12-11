package stationtask

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
)

// Check the entire proposed change before the collector commits WebSettings.
// The host keeps the private registry request locked through activation.
//
// ignoreTask is empty except when a running identification batch saves a
// slot it identified: its own control-slot and board holds and targets then
// do not block the save, while every other task's still do.
func checkControlWiring(ctx context.Context, conn *sql.Conn, targets map[string]bool, slots []string, ignoreTask string) error {
	if ignoreTask != "" && !taskReceiptID.MatchString(ignoreTask) {
		return &QueueFailure{400, "槽位变更无效"}
	}
	if targets == nil || len(targets) > 8192 || len(slots) > 8192 ||
		slices.ContainsFunc(slots, func(digest string) bool { return !desktopDigest.MatchString(digest) }) {
		return &QueueFailure{400, "槽位变更无效"}
	}
	for serial, assigning := range targets {
		// Permit removal of a stale configured identifier that is no longer
		// a registered serial. New bindings require a confirmed board.
		if len(serial) == 0 || len(serial) > 100 || assigning && !validRegistrySerial(serial) {
			return &QueueFailure{400, "请选择清单中的槽位和板卡"}
		}
	}
	_, err := desktopTransaction(ctx, conn, func(tx *sql.Tx) (bool, error) {
		if ignoreTask != "" {
			if err := runningIdentifyBatch(ctx, tx, ignoreTask); err != nil {
				return false, err
			}
		}
		for _, slot := range slots {
			var held bool
			err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=? AND task_id<>?)",
				"control-slot:"+slot, ignoreTask).Scan(&held)
			if err != nil {
				return false, err
			}
			if held {
				return false, &QueueFailure{423, "所选槽位正在识别新板或等待恢复"}
			}
		}
		for _, serial := range slices.Sorted(maps.Keys(targets)) {
			if targets[serial] {
				var known bool
				err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM boards WHERE serial=?
					AND NOT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?))`, serial, serial).Scan(&known)
				if err != nil {
					return false, err
				}
				if !known {
					return false, &QueueFailure{409, "请先确认板卡身份或解决序列号冲突"}
				}
			}
			if err := boardLeaseIdleExcept(ctx, tx, serial, ignoreTask); err != nil {
				var failure *QueueFailure
				if errors.As(err, &failure) && failure.Status == 423 {
					return false, &QueueFailure{423, "所选板卡仍被任务占用，请结束后再改接线"}
				}
				return false, err
			}
			var leased bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM board_input_owners
				WHERE serial=? AND state!='released')`, serial).Scan(&leased)
			if err != nil {
				return false, err
			}
			if leased {
				return false, &QueueFailure{423, "所选板卡仍有执行占用，请释放后再改接线"}
			}
		}
		return true, nil
	})
	return err
}
