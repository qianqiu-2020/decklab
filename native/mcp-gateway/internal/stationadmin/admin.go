//go:build decklab_registry_slice

// Package stationadmin performs local workstation maintenance. Previews
// never start a collector, acquire its lock or initialize a schema.
package stationadmin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

type object = map[string]any
type cliError struct{ error }

func (cliError) RegistryExitCode() int { return 2 }

const usage = "usage: decklab-admin [--base PATH] {reset-password,leave-center,import-legacy,correct-serial,confirm-serial,resolve-conflict,export-legacy-registry} [options]"

type command struct {
	base, action, serial, old, reason, source, mapping, output string
	apply, uninstall                                           bool
	schema                                                     int
}

func parse(args []string, out io.Writer) (command, error) {
	var c command
	root := flag.NewFlagSet("decklab-admin", flag.ContinueOnError)
	root.SetOutput(io.Discard)
	root.StringVar(&c.base, "base", "", "station data directory")
	root.Usage = func() {}
	if e := root.Parse(args); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			fmt.Fprintln(out, usage)
			fmt.Fprintln(out, "Local administrator password reset, center departure, identity repair and archive import. Writes require --apply except export-legacy-registry.")
		}
		return c, e
	}
	c.action = root.Arg(0)
	sub := flag.NewFlagSet(c.action, flag.ContinueOnError)
	sub.SetOutput(io.Discard)
	sub.Usage = func() {}
	required := map[string]*string{}
	require := func(name string, v *string, help string) { required[name] = v; sub.StringVar(v, name, "", help) }
	switch c.action {
	case "reset-password":
		sub.BoolVar(&c.apply, "apply", false, "停止 Web 服务后在本机终端输入两次新管理员密码。--base 指向启动配置目录。")
	case "leave-center":
		sub.BoolVar(&c.apply, "apply", false, "停用工位后联网退出原自动登记。默认仅本机预览。--base 指向启动配置目录。")
		sub.BoolVar(&c.uninstall, "uninstall", false, "供卸载器配合 --apply 使用。已退出中心但域名未确认即时释放时返回 3。")
	case "import-legacy":
		require("source", &c.source, "legacy data directory")
		require("mapping", &c.mapping, "JSON array of serial/label/log_dirs mappings")
	case "correct-serial":
		require("old", &c.old, "original board serial")
		require("new", &c.serial, "verified unique serial")
	case "confirm-serial":
		require("serial", &c.serial, "verified board serial")
	case "resolve-conflict":
		require("serial", &c.serial, "verified board serial")
		require("reason", &c.reason, "how uniqueness and archive ownership were verified")
	case "export-legacy-registry":
		require("output", &c.output, "new directory for the verified registry copy")
		sub.IntVar(&c.schema, "target-schema", 16, "rollback schema (13, 15 or 16)")
	default:
		return c, errors.New("choose a valid administration command")
	}
	if c.action != "export-legacy-registry" && c.action != "reset-password" && c.action != "leave-center" {
		sub.BoolVar(&c.apply, "apply", false, "write offline after stopping the collector (default is dry-run)")
	}
	for _, arg := range root.Args()[1:] {
		if strings.HasPrefix(arg, "--apply=") || arg == "-apply" || strings.HasPrefix(arg, "-apply=") {
			return c, errors.New("use --apply without a value")
		}
	}
	if e := sub.Parse(root.Args()[1:]); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			if c.action == "reset-password" {
				fmt.Fprintln(out, "usage: decklab-admin [--base PATH] reset-password [--apply]")
				fmt.Fprintln(out, sub.Lookup("apply").Usage)
				return c, e
			}
			fmt.Fprintf(out, "usage: decklab-admin [--base PATH] %s [options]\n", c.action)
			sub.SetOutput(out)
			sub.PrintDefaults()
		} else if c.action == "reset-password" {
			return c, errors.New("reset-password 仅接受 --apply，请勿在命令行中填写密码")
		}
		return c, e
	}
	if sub.NArg() != 0 {
		return c, errors.New("unexpected arguments")
	}
	if c.uninstall && !c.apply {
		return c, errors.New("leave-center --uninstall requires --apply")
	}
	for key, p := range required {
		if *p == "" {
			return c, fmt.Errorf("--%s is required", key)
		}
	}
	if c.action == "export-legacy-registry" && c.schema != 13 && c.schema != 15 && c.schema != 16 {
		return c, errors.New("回退副本支持第 13、15 和 16 版数据库结构")
	}
	return c, nil
}
func Run(ctx context.Context, args []string, out io.Writer) error {
	c, e := parse(args, out)
	if errors.Is(e, flag.ErrHelp) {
		return nil
	}
	if e != nil {
		return cliError{fmt.Errorf("%s\ndecklab-admin: error: %w", usage, e)}
	}
	result, e := c.execute(ctx)
	if e != nil {
		return cliError{fmt.Errorf("decklab-admin: error: %w", e)}
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(result); err != nil {
		return err
	}
	if c.uninstall && result["retired"] == true && result["domain_released"] != true {
		return domainPending{}
	}
	return nil
}
func launchBase() (string, error) {
	path := os.Getenv("DECKLAB_BASE")
	if path == "" && runtime.GOOS == "darwin" {
		return stationpath.UserData()
	}
	if path == "" {
		exe, e := os.Executable()
		if e != nil {
			return "", e
		}
		path = filepath.Dir(exe)
		if runtime.GOOS == "windows" {
			path = filepath.Join(path, "data")
		}
	}
	return path, nil
}

func defaultBase() (string, error) {
	path, e := launchBase()
	if e != nil {
		return "", e
	}
	saved, e := stationconfig.Saved(stationconfig.Path(path))
	if e != nil {
		return "", e
	}
	if configured, ok := stationconfig.ObjectAt(saved, "environment")["BASE"].(string); ok && configured != "" {
		path = configured
	}
	return path, nil
}
func (c command) database() string { return filepath.Join(c.base, "registry.sqlite3") }
func (c command) execute(ctx context.Context) (object, error) {
	if c.action == "reset-password" {
		return c.resetPassword(ctx, terminalPassword)
	}
	if c.action == "leave-center" {
		return c.leaveCenter(ctx)
	}
	var e error
	if c.base == "" {
		c.base, e = defaultBase()
		if e != nil {
			return nil, e
		}
	}
	c.base, e = filepath.Abs(c.base)
	if e != nil {
		return nil, e
	}
	if real, e := filepath.EvalSymlinks(c.base); e == nil {
		c.base = real
	}
	if c.action == "correct-serial" || c.action == "resolve-conflict" {
		if !stationuart.UsableSerial(c.serial) || strings.TrimSpace(c.serial) != c.serial || c.old == c.serial {
			return nil, errors.New("需要经过核实的新唯一序列号")
		}
	}
	if c.action == "resolve-conflict" {
		if !stationtask.ValidConflictReason(c.reason) {
			return nil, errors.New("解除冲突须填写核实原因（1–2048 字节，不含控制字符）")
		}
		c.reason = strings.TrimSpace(c.reason)
	}
	if c.action != "import-legacy" {
		if info, e := os.Lstat(c.database()); e != nil || !info.Mode().IsRegular() {
			return nil, errors.New("unable to open database file")
		}
	}
	if c.apply || c.action == "export-legacy-registry" {
		lock, e := stationowner.Acquire(c.base)
		if e != nil {
			return nil, e
		}
		defer lock.Close()
	}
	switch c.action {
	case "import-legacy":
		return c.importLegacy(ctx)
	case "export-legacy-registry":
		return c.export(ctx)
	default:
		return c.repair(ctx)
	}
}
func (c command) write(ctx context.Context, action func(*sql.Tx) error) error {
	policy := stationdb.AuditPolicy{}
	if setting, ok := os.LookupEnv("DECKLAB_TERMINAL_AUDIT_PER_BOARD"); ok {
		enabled := setting == "1"
		policy.Override = &enabled
	}
	db, e := stationdb.OpenRegistry(ctx, c.database(), policy)
	if e != nil {
		return e
	}
	defer db.Close()
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = action(tx); e != nil {
		return e
	}
	return tx.Commit()
}
func (c command) repair(ctx context.Context) (object, error) {
	old := c.old
	if old == "" {
		old = c.serial
	}
	reader, e := stationdb.ExistingRegistry(c.database(), true)
	if e != nil {
		return nil, e
	}
	var label, info string
	var detected *float64
	var occupied, blocked bool
	e = reader.QueryRowContext(ctx, `SELECT b.label,b.info,c.detected,EXISTS(SELECT 1 FROM boards WHERE serial=?),
 EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?) FROM boards b LEFT JOIN identity_conflicts c ON b.serial=c.serial WHERE b.serial=?`, c.serial, c.serial, old).Scan(&label, &info, &detected, &occupied, &blocked)
	reader.Close()
	if errors.Is(e, sql.ErrNoRows) {
		return nil, errors.New("旧档案不存在，或目标序列号已存在")
	}
	if e != nil {
		return nil, e
	}
	result := object{"applied": c.apply, "label": label, "serial": c.serial}
	if c.action == "resolve-conflict" {
		result["conflicted"], result["detected_at"], result["reason"], result["resolved"] = detected != nil, detected, c.reason, false
		if c.apply && detected != nil {
			if e = c.write(ctx, func(tx *sql.Tx) error { return stationtask.ResolveIdentity(ctx, tx, c.serial, c.reason, *detected) }); e != nil {
				return nil, e
			}
			result["resolved"] = true
		}
		return result, nil
	}
	if blocked {
		return nil, errors.New("目标序列号已确认不唯一")
	}
	if old != c.serial {
		if occupied {
			return nil, errors.New("旧档案不存在，或目标序列号已存在")
		}
		result["old_serial"] = old
	}
	var identity struct {
		Source string `json:"serial_source"`
	}
	if e = json.Unmarshal([]byte(info), &identity); e != nil {
		return nil, errors.New("档案内容无效")
	}
	source, e := stationcore.ArchiveComponent(old, identity.Source)
	if e != nil {
		return nil, e
	}
	target, e := stationcore.ArchiveComponent(c.serial, "verified-manual")
	if e != nil {
		return nil, e
	}
	dir := filepath.Join(c.base, "logs")
	src, dst := filepath.Join(dir, source), filepath.Join(dir, target)
	if e = checkDirectory(dir, source); e != nil {
		return nil, e
	}
	if e = checkDirectory(dir, target); e != nil {
		return nil, e
	}
	plan, e := logs(src, dst, false)
	if e != nil {
		return nil, e
	}
	result["files"], result["source_dirs_removed"] = len(plan), 0
	if !c.apply {
		return result, nil
	}
	if old == c.serial && source == target {
		return nil, errors.New("该序列号已经是正式身份")
	}
	if e = stage(plan); e != nil {
		return nil, e
	}
	if e = c.write(ctx, func(tx *sql.Tx) error { return stationtask.RepairIdentity(ctx, tx, old, c.serial, info) }); e != nil {
		return nil, e
	}
	removed, e := cleanup(src, dst, plan)
	result["source_dirs_removed"] = removed
	return result, e
}
