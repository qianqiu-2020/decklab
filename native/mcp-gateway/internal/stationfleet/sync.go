//go:build decklab_registry_slice

package stationfleet

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
)

func (n *Node) setError(message string) {
	n.mu.Lock()
	n.lastError = message
	n.mu.Unlock()
}

func (n *Node) notify(certificate bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	select {
	case n.wake <- struct{}{}:
	default:
	}
	if n.waitCancel != nil {
		n.waitCancel()
	}
	if certificate {
		select {
		case n.refresh <- struct{}{}:
		default:
		}
	}
}

func (n *Node) bootstrap(ctx context.Context) error {
	if !n.defaults.internal || n.defaults.url == "" || time.Now().Before(n.retryBootstrap) {
		return nil
	}
	n.retryBootstrap = time.Now().Add(15 * time.Second)
	path := filepath.Join(n.base, "fleet-bootstrap.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	guard, err := lock(ctx, path)
	if err != nil {
		return err
	}
	defer guard.Close()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	data, err := stationowner.ReadPrivate(path, 4096)
	if err != nil {
		return issue(400, "首次注册文件必须是仅工位服务可读的普通文件")
	}
	profile, err := decode(data)
	if err != nil || !exact(profile, "station_name", "registration_code") {
		return issue(400, "无法读取或清理首次注册文件")
	}
	configGuard, err := lock(ctx, filepath.Join(n.base, "fleet-node.settings"))
	if err != nil {
		return err
	}
	defer configGuard.Close()
	cfg, err := n.config(ctx)
	if err != nil {
		return err
	}
	code := str(profile, "registration_code")
	if cfg.Enrolled {
		if cfg.Bootstrap != hash(code) {
			return nil
		}
	} else {
		if !n.automatic() {
			return issue(400, "首次注册需要随内部包配置的可信 HTTPS 中心")
		}
		if err = n.register(ctx, cfg, object{"center_url": n.defaults.url, "name": profile["station_name"], "registration_code": code}, true); err != nil {
			return err
		}
		n.notify(true)
	}
	current, err := os.Lstat(path)
	if err == nil && os.SameFile(info, current) && info.Size() == current.Size() && info.ModTime() == current.ModTime() {
		return os.Remove(path)
	}
	return err
}
func (n *Node) run(ctx context.Context) {
	defer close(n.done)
	for ctx.Err() == nil {
		if err := n.bootstrap(ctx); err != nil {
			e := failure(err)
			message := map[string]string{
				"invalid-invitation":                           "首次注册码无效或已过期，请重新下发此工位的注册文件。",
				"invitation-used":                              "首次注册码已被使用，请重新下发此工位的注册文件。",
				"station-certificate-address-already-assigned": "此工位的证书地址已被占用，请核对中心的地址分配。",
			}[e.Code]
			if message == "" {
				message = e.Message
			}
			n.setError(message)
		}
		busy, err := n.sync(ctx)
		delay := 5 * time.Second
		if err != nil {
			n.setError("工位同步未完成，请检查中心和采集器连接")
		} else if busy {
			delay = 50 * time.Millisecond
		} else if n.wait(ctx) {
			delay = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-n.wake:
		case <-time.After(delay):
		}
	}
}
func (n *Node) wait(ctx context.Context) bool {
	if time.Now().Before(n.retryWork) {
		return false
	}
	cfg, err := n.config(ctx)
	if err != nil || !cfg.Enrolled {
		return false
	}
	ctx, cancel := context.WithCancel(ctx)
	n.mu.Lock()
	if len(n.wake) > 0 {
		n.mu.Unlock()
		cancel()
		return true
	}
	n.waitCancel = cancel
	n.mu.Unlock()
	defer func() { cancel(); n.mu.Lock(); n.waitCancel = nil; n.mu.Unlock() }()
	answer, err := n.center(ctx, cfg.Center, "work", cfg.Token, nil)
	if err != nil {
		if code := failure(err).Status; code == 404 || code == 405 {
			n.retryWork = time.Now().Add(time.Minute)
		}
		return false
	}
	_, ok := answer["ready"].(bool)
	return ok
}

func (n *Node) supportsMaintenance(ctx context.Context, c settings) bool {
	if n.maintenanceNode != c.ID || n.maintenanceRevision != c.Revision || time.Now().After(n.retryMaintenance) {
		key, err := n.maintenanceKey(ctx, c)
		n.maintenanceNode, n.maintenanceRevision = c.ID, c.Revision
		n.retryMaintenance = time.Now().Add(30 * time.Second)
		n.maintenanceSupported = err == nil && key != ""
	}
	return n.maintenanceSupported
}
func invalidSync(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == 400 && e.Code == "invalid-fields"
}
func (n *Node) sendInventory(ctx context.Context, c settings, items, receipts []object) (object, error) {
	presence := len(items) > 0 && (n.legacyNode != c.ID || time.Now().After(n.retryPresence))
	message := object{"resources": items, "paused": c.Paused, "receipts": receipts}
	maintenance := false
	for _, item := range items {
		if !presence {
			delete(item, "present")
		}
		if c.enabled(str(item, "serial")) && n.supportsMaintenance(ctx, c) {
			caps := append(item["capabilities"].([]string), maintainer, leaseMaintainer)
			slices.Sort(caps)
			item["capabilities"] = slices.Compact(caps)
			maintenance = true
		}
	}
	if maintenance {
		message["maintenance_origin"] = n.PublicOrigin()
	}
	send := func() (object, error) { return n.center(ctx, c.Center, "sync", c.Token, message) }
	answer, err := send()
	// A legacy center rejects unknown fields before consuming receipts.
	// Never retry an ambiguous POST or any other class of error.
	if invalidSync(err) && (presence || maintenance) {
		for _, item := range items {
			delete(item, "present")
		}
		answer, err = send()
		if maintenance && invalidSync(err) {
			n.maintenanceSupported = false
			n.retryMaintenance = time.Now().Add(30 * time.Second)
			delete(message, "maintenance_origin")
			for _, item := range items {
				item["capabilities"] = slices.DeleteFunc(item["capabilities"].([]string), func(s string) bool { return s == maintainer || s == leaseMaintainer })
			}
			answer, err = send()
		}
		if presence && err == nil {
			n.legacyNode, n.retryPresence = c.ID, time.Now().Add(5*time.Minute)
		}
	}
	return answer, err
}

func (n *Node) sync(ctx context.Context) (bool, error) {
	db, err := n.database(ctx, false)
	if db == nil || err != nil {
		return false, err
	}
	// Hold the same cross-process dispatch lock through admission, execution,
	// and the receipt write. Configuration edits can still proceed during I/O.
	guard, err := lock(ctx, filepath.Join(n.base, "fleet-node.dispatch"))
	if err != nil {
		return false, err
	}
	defer guard.Close()
	cfg, err := n.config(ctx)
	if err != nil || !cfg.Enrolled {
		return false, err
	}
	var raw string
	pending := []object{}
	err = db.QueryRowContext(ctx, "SELECT receipt FROM commands WHERE pending=1 AND receipt IS NOT NULL ORDER BY rowid LIMIT 1").Scan(&raw)
	if err == nil {
		receipt, err := decode([]byte(raw))
		if err != nil {
			return false, err
		}
		pending = append(pending, receipt)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	items, err := n.inventory(ctx, cfg)
	if err != nil {
		return false, err
	}
	answer, err := n.sendInventory(ctx, cfg, items, pending)
	if err != nil {
		return false, err
	}
	commands, ok := answer["commands"].([]any)
	if !ok || len(commands) > 1 {
		return false, issue(502, "中心返回的操作队列无效")
	}
	if err = acknowledge(ctx, db, pending); err != nil {
		return false, err
	}
	n.mu.Lock()
	n.lastSync, n.lastError, n.syncedRevision = float64(time.Now().UnixNano())/1e9, "", &cfg.Revision
	n.mu.Unlock()
	if len(commands) == 0 || ctx.Err() != nil {
		return false, nil
	}
	return n.process(ctx, db, obj(commands[0]))
}

func acknowledge(ctx context.Context, db *sql.DB, pending []object) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, receipt := range pending {
		if _, err = tx.ExecContext(ctx, `UPDATE commands SET pending=0,acknowledged=CASE
  WHEN kind IN ('terminal-read','task-get','task-serial-log','flash-capabilities','flash-selection')
  AND json_extract(receipt,'$.result.expired') IS NULL THEN ? ELSE 0 END WHERE id=?`, now, str(receipt, "command_id")); err != nil {
			return err
		}
	}
	// Expire bulky read results, retaining the signature for re-deliveries.
	if _, err = tx.ExecContext(ctx, `UPDATE commands SET receipt=json_set(receipt,'$.result',json('{"expired":true}')),
 acknowledged=0 WHERE pending=0 AND acknowledged>0 AND acknowledged<=?`, now-900); err != nil {
		return err
	}
	return tx.Commit()
}
