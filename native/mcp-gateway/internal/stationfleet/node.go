//go:build decklab_registry_slice

package stationfleet

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationowner"
)

// Collector is the authenticated private link used by the Web proxy.
type Collector func(ctx context.Context, route, actor string, query, body object) (object, int, error)

type Node struct {
	displayName             atomic.Value // registered name only, also used by the Web access poll
	base, version           string
	defaults                deployment
	collector               Collector
	dbMu                    sync.Mutex
	db                      *sql.DB
	mu                      sync.Mutex
	lastSync                float64
	syncedRevision          *int64
	lastError, publicOrigin string
	certificate             *Certificate
	certificateStatus       string
	httpsListeners          []string
	retiredDomains          map[string]bool
	externalTLS             bool
	waitCancel              context.CancelFunc
	wake, refresh           chan struct{}
	cancel                  context.CancelFunc
	done                    chan struct{}

	// Only the dispatch worker accesses the negotiated capabilities.
	legacyNode, maintenanceNode                                string
	retryPresence, retryMaintenance, retryWork, retryBootstrap time.Time
	maintenanceRevision                                        int64
	maintenanceSupported                                       bool
}

func Open(ctx context.Context, base, root, version, public string, collector Collector) (*Node, error) {
	if base == "" || root == "" || collector == nil {
		return nil, errors.New("missing station registration settings")
	}
	n := &Node{base: base, version: version, defaults: deploymentCenter(root), collector: collector, publicOrigin: public, wake: make(chan struct{}, 1), refresh: make(chan struct{}, 1), done: make(chan struct{})}
	cfg, err := n.config(ctx)
	if err != nil {
		n.closeDB()
		return nil, err
	}
	n.rememberName(cfg)
	ctx, n.cancel = context.WithCancel(ctx)
	go n.run(ctx)
	return n, nil
}
func (n *Node) Close() error {
	n.cancel()
	<-n.done
	return n.closeDB()
}
func (n *Node) closeDB() error {
	n.dbMu.Lock()
	defer n.dbMu.Unlock()
	if n.db != nil {
		return n.db.Close()
	}
	return nil
}
func (n *Node) database(ctx context.Context, create bool) (*sql.DB, error) {
	n.dbMu.Lock()
	defer n.dbMu.Unlock()
	if n.db == nil {
		path := filepath.Join(n.base, "fleet-node.sqlite3")
		if !create {
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				return nil, nil
			} else if err != nil {
				return nil, err
			}
		}
		var err error
		n.db, err = stationdb.OpenFleet(ctx, path)
		if err != nil {
			return nil, err
		}
	}
	return n.db, nil
}

func lock(ctx context.Context, path string) (*stationowner.Lock, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := stationowner.AcquireFile(path + ".lock")
		if !errors.Is(err, stationowner.ErrBusy) {
			return f, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

type settings struct {
	Enrolled    bool     `json:"enrolled"`
	Name        string   `json:"name"`
	Center      string   `json:"center_url"`
	ID          string   `json:"node_id"`
	Paused      bool     `json:"paused"`
	ShareAll    bool     `json:"share_all"`
	Shared      []string `json:"shared_serials"`
	Maintenance []string `json:"maintenance_serials"`
	Revision    int64    `json:"revision"`
	Automatic   bool     `json:"self_enrolled"`
	Token       string   `json:"token,omitempty"`
	Invite      string   `json:"invite_hash,omitempty"`
	Bootstrap   string   `json:"bootstrap_invite,omitempty"`
}

func (c settings) shares(sn string) bool { return c.ShareAll || slices.Contains(c.Shared, sn) }
func (c settings) enabled(sn string) bool {
	return c.Enrolled && !c.Paused && c.shares(sn) && slices.Contains(c.Maintenance, sn)
}
func (n *Node) defaultsConfig() settings {
	return settings{Center: n.defaults.url, Shared: []string{}, Maintenance: []string{}}
}
func (n *Node) config(ctx context.Context) (settings, error) {
	cfg := n.defaultsConfig()
	db, err := n.database(ctx, false)
	if err != nil || db == nil {
		return cfg, err
	}
	var data string
	err = db.QueryRowContext(ctx, "SELECT data FROM settings WHERE id=1").Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if json.Unmarshal([]byte(data), &cfg) != nil || cfg.Enrolled && (!idPattern.MatchString(cfg.ID) || cfg.Token == "" || cfg.Center == "") {
		return settings{}, errors.New("invalid station registration")
	}
	return cfg, nil
}
func (n *Node) save(ctx context.Context, c settings) error {
	db, err := n.database(ctx, true)
	if err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "INSERT OR REPLACE INTO settings VALUES(1,?)", string(b))
	if err == nil {
		n.rememberName(c)
	}
	return err
}

func (n *Node) rememberName(c settings) {
	name := ""
	if c.Enrolled {
		name = c.Name
	}
	n.displayName.Store(name)
}

func (n *Node) DisplayName() string {
	if n == nil {
		return ""
	}
	name, _ := n.displayName.Load().(string)
	return name
}
func (n *Node) automatic() bool {
	return n.defaults.internal && strings.HasPrefix(n.defaults.url, "https://") && n.defaults.problem == ""
}
func (n *Node) Snapshot(ctx context.Context) (object, error) {
	c, err := n.config(ctx)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	message := n.lastError
	if n.defaults.problem != "" {
		message = n.defaults.problem
	}
	return object{"enrolled": c.Enrolled, "name": c.Name, "center_url": c.Center, "node_id": c.ID, "paused": c.Paused, "share_all": c.ShareAll, "shared_serials": c.Shared, "maintenance_serials": c.Maintenance, "revision": c.Revision, "self_enrolled": c.Automatic, "last_sync": n.lastSync, "synced_revision": n.syncedRevision, "error": message, "self_enrollment": n.automatic()}, nil
}

var (
	idPattern     = regexp.MustCompile(`^[a-f0-9]{32}$`)
	stationName   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	invitation    = regexp.MustCompile(`^[!-~]{8,512}$`)
	changed       = issue(409, "工位配置已变化，请刷新后重试")
	invalidName   = issue(400, "请填写英文或拼音工位名，可用数字和连字符")
	invalidFields = issue(400, "工位配置字段无效")
)

func exact(m object, keys ...string) bool {
	if len(m) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}
func hash(data string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(data))) }
func token(length int) string {
	raw := make([]byte, length)
	rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}
func newID() string { var raw [16]byte; rand.Read(raw[:]); return hex.EncodeToString(raw[:]) }
func serials(value any, maintenance bool) ([]string, error) {
	items, ok := value.([]any)
	if !ok || len(items) > 1024 {
		return nil, issue(400, "无效的共享设备配置")
	}
	list := make([]string, 0, len(items))
	for _, item := range items {
		s, _ := item.(string)
		if maintenance {
			if s == "" || utf8.RuneCountInString(s) > 128 || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
				return nil, issue(400, "无效的维护授权设备配置")
			}
		} else if s == "" || len(s) > 160 || strings.ContainsFunc(s, func(r rune) bool { return r < 32 }) {
			return nil, issue(400, "无效的共享设备配置")
		}
		list = append(list, s)
	}
	slices.Sort(list)
	return slices.Compact(list), nil
}

func (n *Node) Apply(ctx context.Context, body object) (object, error) {
	action := str(body, "action")
	switch action {
	case "enroll":
		if !exact(body, "action", "center_url", "registration_code", "name") {
			return nil, invalidFields
		}
	case "self-enroll":
		if !exact(body, "action", "name") {
			return nil, invalidFields
		}
	case "rename":
		if !exact(body, "action", "name", "revision") {
			return nil, invalidFields
		}
	case "configure":
		if !exact(body, "action", "revision", "paused", "share_all", "shared_serials") && !exact(body, "action", "revision", "paused", "share_all", "shared_serials", "maintenance_serials") {
			return nil, invalidFields
		}
	case "unenroll":
		if !exact(body, "action", "revision") {
			return nil, invalidFields
		}
		guard, err := lock(ctx, filepath.Join(n.base, "fleet-node.dispatch"))
		if err != nil {
			return nil, err
		}
		defer guard.Close()
	default:
		return nil, invalidFields
	}
	// Serialize changes of identity with both certificate installation
	// and publication. The order is dispatch, certificate, then settings.
	if action == "rename" || action == "unenroll" {
		guard, err := certificateLock(ctx, n.base)
		if err != nil {
			return nil, err
		}
		defer guard.Close()
	}
	guard, err := lock(ctx, filepath.Join(n.base, "fleet-node.settings"))
	if err != nil {
		return nil, err
	}
	defer guard.Close()
	cfg, err := n.config(ctx)
	if err != nil {
		return nil, err
	}
	if _, has := body["revision"]; has {
		v, ok := integer(body["revision"])
		if !ok {
			return nil, issue(400, "无效的工位配置版本")
		}
		if !cfg.Enrolled || v != cfg.Revision {
			return nil, changed
		}
	}
	var released bool
	switch action {
	case "enroll", "self-enroll":
		err = n.register(ctx, cfg, body, false)
	case "rename":
		released, err = n.rename(ctx, cfg, str(body, "name"))
	case "configure":
		err = n.configure(ctx, cfg, body)
	case "unenroll":
		released, err = n.unenroll(ctx, cfg)
	}
	if err != nil {
		return nil, err
	}
	if action != "rename" && action != "unenroll" {
		n.notify(action != "configure")
	}
	state, err := n.Snapshot(ctx)
	if err == nil && released {
		state["domain_released"] = true
	}
	return state, err
}

func (n *Node) register(ctx context.Context, c settings, m object, bootstrap bool) error {
	if c.Enrolled {
		return issue(409, "工位已注册中心")
	}
	name := strings.TrimSpace(str(m, "name"))
	code := str(m, "registration_code")
	invite := hash(code)
	address := n.defaults.url
	automatic := m["action"] == "self-enroll"
	if automatic {
		if !n.automatic() {
			return issue(403, "自动登记需要内部版预设的可信 HTTPS 中心")
		}
		name = strings.ToLower(name)
		if !stationName.MatchString(name) {
			return invalidName
		}
		invite = "self-enrollment"
	} else {
		var err error
		if address, err = origin(str(m, "center_url")); err != nil {
			return err
		}
		if name == "" || utf8.RuneCountInString(name) > 80 || strings.ContainsFunc(str(m, "name"), func(r rune) bool { return r < 32 }) {
			return issue(400, "请输入工位名称（最多 80 个字符）")
		}
		if !invitation.MatchString(code) {
			return issue(400, "请输入有效的中心注册码")
		}
	}
	// Persist the station secret before the first POST. A restart after a
	// lost reply must present the same secret without storing the invitation.
	if c.Invite != invite || c.Center != address || !automatic && c.Name != name || c.Token == "" {
		c.Token = token(40)
	}
	c.Center, c.Name, c.Invite = address, name, invite
	if err := n.save(ctx, c); err != nil {
		return err
	}
	var answer object
	var err error
	if automatic {
		answer, err = n.center(ctx, address, "self-enroll", c.Token, object{"name": name})
		if err != nil {
			return registrationError(err, false)
		}
	} else {
		answer, err = n.center(ctx, address, "enroll", code, object{"name": name, "token": c.Token})
		if err != nil {
			return err
		}
	}
	id := str(answer, "node_id")
	if !idPattern.MatchString(id) {
		return issue(502, "中心返回的工位编号无效")
	}
	c.ID, c.Enrolled, c.Automatic, c.Invite = id, true, automatic, ""
	c.Revision++
	if bootstrap {
		c.Bootstrap = invite
	}
	if err = n.save(ctx, c); err != nil {
		return err
	}
	n.setError("")
	return nil
}
func registrationError(err error, rename bool) error {
	e := failure(err)
	if e.Status == 404 {
		if rename {
			return issue(409, "中心版本不支持修改工位名称，请先更新中心")
		}
		return issue(409, "中心尚未启用自动登记。请联系中心管理员领取注册码，或先开始接线。")
	}
	message := map[string]string{
		"station-name-in-use":                          "这个工位名称已被占用，请换一个名称。",
		"station-source-address-not-allowed":           "中心未能核对工位 IP。请检查 VPN 或代理是否改变了出口地址，并确认当前网络允许自动登记。",
		"station-certificate-address-already-assigned": "此 IP 已分配给另一台工位，请联系中心管理员。",
		"station-address-in-use":                       "工位当前 IP 仍登记在另一台工位名下，请联系中心管理员。",
		"station-registration-changed":                 "中心已有此工位的登记记录，请核对原工位名称和网络。",
		"node-has-unsettled-allocations":               "中心仍有未结清的分配，请处理原分配后重试",
	}[e.Code]
	if message != "" {
		return issue(e.Status, message, e.Code)
	}
	return err
}
func (n *Node) rename(ctx context.Context, c settings, name string) (bool, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !stationName.MatchString(name) {
		return false, invalidName
	}
	if !c.Automatic {
		return false, changed
	}
	if name == c.Name {
		return false, nil
	}
	// Even a lost reply requires an authoritative check. Notify once,
	// after the local change has either committed or failed.
	defer n.notify(true)
	answer, err := n.releaseRequest(ctx, c, "self-rename", object{"name": name})
	if err != nil {
		return false, registrationError(err, true)
	}
	if answer["name"] != name {
		return false, issue(502, "中心未确认新的工位名称")
	}
	c.Name = name
	c.Revision++
	return answer["domain_released"] == true, n.save(ctx, c)
}
func (n *Node) configure(ctx context.Context, c settings, m object) error {
	paused, p := m["paused"].(bool)
	all, a := m["share_all"].(bool)
	if !p || !a {
		return issue(400, "无效的共享设备配置")
	}
	shared, err := serials(m["shared_serials"], false)
	if err != nil {
		return err
	}
	if m["maintenance_serials"] != nil {
		c.Maintenance, err = serials(m["maintenance_serials"], true)
		if err != nil {
			return err
		}
	}
	if len(c.Maintenance) > 0 && !strings.HasPrefix(c.Center, "https://") {
		return issue(400, "维护授权需要受信的 HTTPS 中心")
	}
	c.Paused, c.ShareAll, c.Shared = paused, all, shared
	c.Maintenance = slices.DeleteFunc(c.Maintenance, func(sn string) bool { return !c.shares(sn) })
	c.Revision++
	return n.save(ctx, c)
}

func checkDepartureIdle(ctx context.Context, db *sql.DB) error {
	var busy bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM allocations WHERE state!='released')
 OR EXISTS(SELECT 1 FROM commands WHERE pending=1 AND receipt IS NULL)`).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return issue(409, "请先完成或查清原中心分配，再退出工位登记")
	}
	return nil
}

func (n *Node) unenroll(ctx context.Context, c settings) (bool, error) {
	db, err := n.database(ctx, false)
	if err != nil {
		return false, err
	}
	if err = checkDepartureIdle(ctx, db); err != nil {
		return false, err
	}
	defer n.notify(true)
	answer, err := n.releaseRequest(ctx, c, "unenroll", object{"node_id": c.ID})
	if err != nil {
		switch failure(err).Status {
		case 404:
			return false, issue(409, "中心版本不支持从工位退出，请先更新中心")
		case 409:
			return false, issue(409, "中心仍有未结清的分配，请处理原分配后重试")
		}
		return false, err
	}
	if answer["node_id"] != c.ID || answer["retired"] != true {
		return false, issue(502, "中心未确认退出原工位，请查看原登记")
	}
	fresh := n.defaultsConfig()
	fresh.Revision = c.Revision + 1
	data, _ := json.Marshal(fresh)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Keep historical receipts but never send them under the next registration.
	if _, err = tx.ExecContext(ctx, "UPDATE commands SET pending=0 WHERE pending=1"); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE settings SET data=? WHERE id=1", string(data)); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	n.mu.Lock()
	n.lastSync, n.syncedRevision, n.lastError = 0, nil, ""
	n.mu.Unlock()
	return answer["domain_released"] == true, nil
}

// Reader shares the persisted registration and lease checks with a private
// Agent worker without starting another heartbeat or dispatch loop.
func Reader(base string, collector Collector) *Node {
	done := make(chan struct{})
	close(done)
	return &Node{base: base, collector: collector, cancel: func() {}, done: done}
}
