//go:build decklab_registry_slice

package stationadmin

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/strictjson"
)

type copyPlan struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

func checkDirectory(root, component string) error {
	if !filepath.IsLocal(component) {
		return errors.New("档案路径无效")
	}
	for path := filepath.Join(root, component); ; path = filepath.Dir(path) {
		info, e := os.Lstat(path)
		if e == nil && !info.IsDir() {
			return errors.New("档案目录不可为符号链接或普通文件")
		}
		if e != nil && !os.IsNotExist(e) {
			return e
		}
		if root == path {
			return nil
		}
	}
}
func regular(path string) (*os.File, error) {
	fi, e := os.Lstat(path)
	if e != nil {
		return nil, e
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("日志路径不是普通文件")
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	check, e := f.Stat()
	if e != nil || !os.SameFile(fi, check) {
		f.Close()
		return nil, errors.New("日志文件已变化")
	}
	return f, nil
}
func digest(path string) (string, error) {
	f, e := regular(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return string(h.Sum(nil)), nil
}
func (p copyPlan) matched() (bool, error) {
	right, e := digest(p.Target)
	if os.IsNotExist(e) {
		return false, nil
	}
	if e == nil {
		left, e := digest(p.Source)
		if e == nil && left == right {
			return true, nil
		}
	}
	return false, errors.New("目标文件已存在且不同，拒绝覆盖: " + p.Target)
}
func logs(src, dst string, legacy bool) ([]copyPlan, error) {
	entries, e := os.ReadDir(src)
	if os.IsNotExist(e) && !legacy {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var plan []copyPlan
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".log") || !entry.Type().IsRegular() {
			continue
		}
		target := name
		if legacy {
			kind := "serial"
			if strings.HasPrefix(name, "adb-") {
				kind = "adb"
			} else if strings.HasPrefix(name, "ssh") {
				kind = "ssh"
			}
			sum := sha256.Sum256([]byte(src))
			target = fmt.Sprintf("%s-legacy-%x-%s", kind, sum[:8], name)
		}
		item := copyPlan{filepath.Join(src, name), filepath.Join(dst, target)}
		if !legacy {
			if _, e = item.matched(); e != nil {
				return nil, e
			}
		}
		plan = append(plan, item)
	}
	return plan, nil
}
func (p copyPlan) copy() error {
	if exists, e := p.matched(); e != nil || exists {
		return e
	}
	src, e := regular(p.Source)
	if e != nil {
		return e
	}
	defer src.Close()
	directory := filepath.Dir(p.Target)
	if e = os.MkdirAll(directory, 0750); e != nil {
		return e
	}
	tmp, e := os.CreateTemp(directory, ".archive-*")
	if e != nil {
		return e
	}
	defer os.Remove(tmp.Name())
	_, e = io.Copy(tmp, src)
	if e == nil {
		e = tmp.Sync()
	}
	if closed := tmp.Close(); e == nil {
		e = closed
	}
	if e != nil {
		return e
	}
	// A hard link publishes complete data and never replaces a concurrent file.
	if e = os.Link(tmp.Name(), p.Target); e != nil && !os.IsExist(e) {
		return e
	}
	if same, e := p.matched(); e != nil {
		return e
	} else if !same {
		return errors.New("日志复制结果无法确认")
	}
	return nil
}
func stage(plan []copyPlan) error {
	for _, item := range plan {
		if e := item.copy(); e != nil {
			return e
		}
	}
	return nil
}
func cleanup(src, dst string, plan []copyPlan) (int, error) {
	from, e := os.Lstat(src)
	if os.IsNotExist(e) {
		return 0, nil
	}
	if e != nil {
		return 0, e
	}
	to, e := os.Lstat(dst)
	if e == nil && os.SameFile(from, to) {
		return 0, nil
	}
	for _, item := range plan {
		same, e := item.matched()
		if e != nil || !same {
			return 0, errors.New("身份已更新但日志已变化，保留源文件")
		}
		if e = os.Remove(item.Source); e != nil && !os.IsNotExist(e) {
			return 0, e
		}
	}
	if os.Remove(src) == nil {
		return 1, nil
	}
	return 0, nil
}

type entry struct {
	Serial string   `json:"serial"`
	Label  string   `json:"label"`
	Host   string   `json:"hostname"`
	Path   string   `json:"by_path"`
	Dev    string   `json:"dev"`
	Dirs   []string `json:"log_dirs"`
}

func (c command) importLegacy(ctx context.Context) (object, error) {
	raw, e := os.ReadFile(c.mapping)
	if e != nil {
		return nil, e
	}
	var entries []entry
	if _, e = strictjson.Decode(raw); e != nil || json.Unmarshal(raw, &entries) != nil || entries == nil {
		return nil, errors.New("导入映射必须为 JSON 数组")
	}
	source, e := filepath.Abs(c.source)
	if e != nil {
		return nil, e
	}
	if real, e := filepath.EvalSymlinks(source); e == nil {
		source = real
	}
	source = filepath.Join(source, "logs")
	plan := []copyPlan{}
	claimed := map[string]string{}
	for i := range entries {
		b := &entries[i]
		component, e := stationcore.ArchiveComponent(b.Serial, "verified-manual")
		if e != nil {
			return nil, e
		}
		b.Serial = strings.TrimSpace(b.Serial)
		if !stationtask.ValidLabel(b.Label) {
			return nil, errors.New("请填写有效的设备标签")
		}
		dest := filepath.Join(c.base, "logs")
		if e = checkDirectory(dest, component); e != nil {
			return nil, e
		}
		for _, dir := range b.Dirs {
			path := filepath.Join(source, dir)
			if filepath.IsAbs(dir) {
				path = dir
			}
			root, e := filepath.EvalSymlinks(path)
			if e != nil {
				return nil, errors.New("日志目录不在源 logs 内: " + dir)
			}
			rel, e := filepath.Rel(source, root)
			if e != nil || !filepath.IsLocal(rel) {
				return nil, errors.New("日志目录不在源 logs 内: " + dir)
			}
			if sn, ok := claimed[root]; ok && sn != b.Serial {
				return nil, errors.New("同一旧目录不能分配给两个设备")
			}
			claimed[root] = b.Serial
			files, e := logs(root, filepath.Join(dest, component), true)
			if e != nil {
				return nil, e
			}
			plan = append(plan, files...)
		}
	}
	if c.apply {
		if e = c.write(ctx, func(tx *sql.Tx) error {
			for _, b := range entries {
				if e := stationtask.ImportIdentity(ctx, tx, b.Serial, b.Label, b.Host, b.Path, b.Dev); e != nil {
					return e
				}
			}
			return stage(plan)
		}); e != nil {
			return nil, e
		}
	}
	return object{"applied": c.apply, "devices": len(entries), "files": len(plan), "copies": plan}, nil
}
