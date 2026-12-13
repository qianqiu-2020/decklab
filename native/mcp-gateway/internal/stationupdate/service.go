// Package stationupdate implements the installed channel's release checks,
// local installer protocol and verified Web asset selection.
package stationupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationrelease"
	"decklab/mcp-gateway/internal/stationtitanx"
	"decklab/mcp-gateway/internal/strictjson"
)

type object = map[string]any

const (
	installerSocket = "/run/decklab-update.sock"
	collectorSocket = "/run/decklab/collector.sock"
	receiptPath     = "/run/decklab-update/status.json"
	linuxRoot       = "/usr/lib/decklab"
)

var (
	digestPattern   = regexp.MustCompile("^[a-f0-9]{64}$")
	localSuffix     = regexp.MustCompile(`\+local\.g[0-9a-f]{8,40}$`)
	errInstallation = errors.New("安装配置损坏，请使用原渠道安装包修复")
	errVersion      = errors.New("安装包与所选版本或发行渠道不符，请重新检查更新")
	errComponent    = errors.New("此工位无需安装该组件或缺少同版本的配套安装包")
	errBusy         = errors.New("已有更新正在下载或安装")
	errUnavailable  = errors.New("无法启动更新，请使用原渠道安装包")
	errInput        = errors.New("无效的更新请求")
	errInterrupted  = errors.New("更新过程意外中断")
)

type Service struct {
	Root, Base, Platform, Version, Language string
	channel                                 *stationrelease.Channel
	checkOnly                               func(context.Context) (*stationrelease.Release, error)
	setupErr                                error
	thin                                    bool
	assets                                  *slots
	active                                  *slot
	statusPath                              string
	socket                                  string
	collector                               string
	temporary                               string
	gate                                    sync.Mutex
	run                                     command
	reload                                  func(context.Context) (object, error)
}

func get(m object, key string) string   { v, _ := m[key].(string); return v }
func child(m object, key string) object { v, _ := m[key].(object); return v }
func regular(path string) bool          { fi, e := os.Lstat(path); return e == nil && fi.Mode().IsRegular() }
func read(path string, max int64) ([]byte, error) {
	fi, e := os.Lstat(path)
	if e != nil {
		return nil, e
	}
	if !fi.Mode().IsRegular() || fi.Size() > max {
		return nil, errInstallation
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, max+1))
	if e != nil || int64(len(b)) > max {
		return nil, errInstallation
	}
	return b, nil
}
func line(path string) string { b, _ := read(path, 128); return strings.TrimSpace(string(b)) }
func decode(b []byte) object {
	if !utf8.Valid(b) {
		return nil
	}
	v, e := strictjson.Decode(b)
	if e != nil {
		return nil
	}
	m, _ := v.(object)
	return m
}
func readObject(path string, max int64) object {
	b, _ := read(path, max)
	return decode(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")))
}
func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func fileHash(path string, limit int64) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	return openFileHash(f, limit)
}
func openFileHash(f *os.File, limit int64) (string, error) {
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return "", errInstallation
	}
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(f, limit+1))
	if e != nil || n != info.Size() {
		return "", errInstallation
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func write(path string, m object) error {
	b, e := json.Marshal(m)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".update-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if runtime.GOOS != "windows" {
		e = f.Chmod(0644)
	}
	if e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	if closeErr := f.Close(); e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}
	for attempt := 0; attempt < 5; attempt++ {
		e = os.Rename(f.Name(), path)
		if runtime.GOOS != "windows" || !os.IsPermission(e) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return e
}
func newer(candidate, installed string) bool {
	if !stationrelease.ValidVersion(candidate) || !stationrelease.ValidVersion(installed) {
		return false
	}
	a, b := strings.Split(candidate, "."), strings.Split(installed, ".")
	for i := range a {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return false
}
func configDir(root, platform string) string {
	if platform == "windows" {
		return filepath.Join(root, "_internal")
	}
	return root
}
func installationRecord(root string) object {
	// Windows includes the complete driver inventory in this descriptor.
	return readObject(filepath.Join(root, "installation.json"), 1<<20)
}

func (s *Service) selectWeb(a *slots) {
	s.assets = a
	selection, err := a.selection()
	if err == nil {
		// Incompatible slots left by a full upgrade are never launched.
		s.active, _ = a.load(get(selection, "active"), true)
	}
}

func New(root, base, version string, required map[string]bool) *Service {
	platform := runtime.GOOS
	s := &Service{Root: root, Base: base, Platform: platform, Version: version, setupErr: errInstallation, statusPath: receiptPath, socket: installerSocket, collector: collectorSocket, temporary: "/var/tmp", run: execute}
	if platform == "windows" {
		s.statusPath = filepath.Join(base, "windows-web-update.json")
		s.temporary = ""
	}
	if runtime.GOARCH != "amd64" || !filepath.IsAbs(root) || platform != "linux" && platform != "windows" {
		return s
	}
	record := installationRecord(root)
	switch record["profile"] {
	case "station":
		s.thin = true
	case "complete", "core":
	default:
		return s
	}
	installed := get(record, "version")
	if platform == "windows" {
		installed = line(filepath.Join(root, "package-version.txt"))
	}
	if s.Version == "" {
		s.Version = installed
	}
	// A local Debian build can compare its source version with the release
	// channel. Never give installers or slot selection a release identity.
	if platform == "linux" && strings.Contains(installed, "+local") {
		baseVersion := localSuffix.ReplaceAllString(installed, "")
		if installed == s.Version && stationrelease.ValidVersion(baseVersion) {
			if source, err := stationrelease.Open(root, baseVersion); err == nil {
				s.checkOnly = source.Latest
			}
		}
		return s
	}
	if stationrelease.ValidVersion(installed) && installed != s.Version {
		return s
	}
	s.channel, s.setupErr = stationrelease.Open(configDir(root, platform), s.Version)
	if s.setupErr == nil && installed == s.Version && required != nil {
		if slots, e := newSlots(root, platform, required); e == nil {
			s.selectWeb(slots)
		}
	}
	return s
}

func (s *Service) Installed(kind string) bool {
	switch kind {
	case "desktop":
		if s.Platform == "windows" {
			return DesktopWorker(s.Root, s.Version) != ""
		}
		return regular(filepath.Join(s.Root, "desktop-worker", "decklab-mcp-worker"))
	case "titanx":
		if s.Platform == "windows" {
			return stationtitanx.WindowsWorker(s.Root, s.Version) != ""
		}
		return stationtitanx.LinuxWorker("/") != ""
	}
	return false
}
func (s *Service) Needed(kind string) bool {
	return s != nil && s.setupErr == nil && s.thin && (kind == "desktop" || kind == "titanx" && s.channel.Internal()) && !s.Installed(kind)
}
func (s *Service) Available() bool    { return s != nil && s.setupErr == nil && s.available() }
func (s *Service) WebSupported() bool { return s != nil && s.assets != nil }
func (s *Service) WebComponent() any {
	if s != nil && s.active != nil {
		return s.active.component()
	}
	return nil
}
func (s *Service) WebVersion() any {
	if s != nil && s.active != nil {
		return s.active.version
	}
	return nil
}
func (s *Service) StaticRoot() string {
	if s != nil && s.active != nil {
		return s.active.path
	}
	return ""
}
func (s *Service) Receipt(includeError bool) object {
	data := object{}
	if s == nil {
		return data
	}
	m := readObject(s.statusPath, 4096)
	if !stationrelease.ValidVersion(get(m, "version")) {
		return data
	}
	kind := get(m, "component")
	switch kind {
	case "", "desktop", "titanx", "web", "web-rollback":
	default:
		return data
	}
	stamp, _ := m["updated"].(json.Number)
	updated, e := stamp.Float64()
	if e != nil {
		return data
	}
	receipt := object{"version": m["version"], "updated": stamp}
	if kind != "" {
		receipt["component"] = kind
	}
	state := get(m, "state")
	// Setup asks the supervisor to stop its Web child. The replacement
	// process observes its installed version instead of waiting on a lost PID.
	if s.Platform == "windows" && state == "installing" && m["version"] == s.Version &&
		(kind == "" || kind == "desktop" && s.Installed("desktop")) {
		state = "installed"
	}
	if s.Platform == "windows" && (state == "downloading" || state == "installing") && float64(time.Now().Unix())-updated > 1500 {
		state = "failed"
		m["error"] = errInterrupted.Error()
		m["exit_code"] = json.Number("1")
	}
	switch state {
	case "failed":
		if code, ok := m["exit_code"].(json.Number); ok {
			receipt["exit_code"] = code
		}
		if includeError && get(m, "error") != "" {
			receipt["error"] = m["error"]
		}
		data["update_install_failure"] = receipt
	case "downloading", "installing", "installed":
		receipt["state"] = state
		data["update_install_status"] = receipt
	}
	return data
}
func (s *Service) record(req request, state string, reason error) error {
	return s.recordDownload(req, state, reason, nil)
}
func (s *Service) recordDownload(req request, state string, reason error, setup object) error {
	m := object{"version": req.version, "state": state, "updated": float64(time.Now().UnixMilli()) / 1000}
	if setup != nil {
		m["setup"] = setup
	}
	if req.kind != "" {
		m["component"] = req.kind
	}
	if reason != nil {
		m["exit_code"] = 1
		m["error"] = reason.Error()
		var pathErr *os.PathError
		if errors.As(reason, &pathErr) {
			m["error"] = "更新文件读写失败，请查看本机诊断"
		}
	}
	return write(s.statusPath, m)
}
func (s *Service) interrupted() error {
	m := child(s.Receipt(false), "update_install_status")
	if m["state"] == "downloading" || m["state"] == "installing" {
		return s.record(request{kind: get(m, "component"), version: get(m, "version")}, "failed", errInterrupted)
	}
	return nil
}
