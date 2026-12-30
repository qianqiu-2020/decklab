// Package stationupdate implements the installed channel's release checks
// and local installer protocol.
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
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationdesktop"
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
	errOfflineMac   = errors.New("当前 macOS 包仅支持离线更新")
	errInstallation = errors.New("安装配置损坏，请使用原渠道安装包修复")
	errVersion      = errors.New("安装包与所选版本或发行渠道不符，请重新检查更新")
	errComponent    = errors.New("此工位无需安装该组件或缺少同版本的配套安装包")
	errBusy         = errors.New("已有更新正在下载或安装")
	errUnavailable  = errors.New("无法启动更新，请使用原渠道安装包")
	errInput        = errors.New("无效的更新请求")
	errInterrupted  = errors.New("更新过程意外中断")
	ErrUnconfirmed  = errors.New("未收到更新回执，请先检查安装状态")
	// Mac Web workers relay only these known outcomes from the supervisor.
	ErrBusy        = errBusy
	ErrUnavailable = errUnavailable
)

type Service struct {
	Root, Base, Platform, Version, Language string
	channel                                 *stationrelease.Channel
	internalEdition                         bool
	localBase                               string
	setupErr                                error
	thin                                    bool
	pacman                                  bool
	statusPath                              string
	socket                                  string
	collector                               string
	temporary                               string
	cache                                   string
	gate                                    sync.Mutex
	run                                     command
	// MacSubmit forwards a complete package request over the managed Web
	// child's inherited link. A lost acknowledgement must return ErrUnconfirmed.
	MacSubmit func(ctx context.Context, version string, prepare bool) error
	macParent func() int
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

func New(root, base, version string) *Service {
	platform := runtime.GOOS
	s := &Service{Root: root, Base: base, Platform: platform, Version: version, setupErr: errInstallation, statusPath: receiptPath, socket: installerSocket, collector: collectorSocket, temporary: "/var/tmp", run: execute}
	s.cache = "/var/cache/decklab-update"
	if platform == "windows" {
		s.statusPath = filepath.Join(base, "windows-web-update.json")
		s.temporary = ""
		s.cache = ""
		if dir, err := os.UserCacheDir(); err == nil && filepath.IsAbs(dir) {
			s.cache = filepath.Join(dir, "decklab-update-"+digest([]byte(root))[:16])
		}
	}
	if platform == "darwin" {
		s.macParent = os.Getppid
		dir := filepath.Join(base, ".macos")
		s.statusPath = filepath.Join(dir, "status.json")
		s.cache = filepath.Join(dir, "cache")
		s.temporary = dir
		s.socket, s.collector = "", ""
	}
	if !filepath.IsAbs(root) {
		return s
	}
	return s.configure(runtime.GOARCH)
}

func (s *Service) configure(arch string) *Service {
	root, platform := s.Root, s.Platform
	if platform == "darwin" {
		if arch != "arm64" || !filepath.IsAbs(s.Base) {
			return s
		}
	} else if arch != "amd64" || platform != "linux" && platform != "windows" {
		return s
	}
	record := installationRecord(root)
	if format, ok := record["package_format"]; ok {
		if platform != "linux" || format != "pacman" || record["profile"] != "complete" {
			return s
		}
		s.pacman = true
	}
	if platform != "darwin" {
		switch record["profile"] {
		case "station":
			s.thin = true
		case "complete", "core":
		default:
			return s
		}
	}
	installed := get(record, "version")
	if platform == "windows" {
		installed = line(filepath.Join(root, "package-version.txt"))
	}
	if s.Version == "" {
		s.Version = installed
	}
	// Only an exact local Linux build may follow the installed release
	// channel to a strictly newer whole package. Keep the real build ID
	// for package manager and component checks, even in the socket worker.
	channelVersion := s.Version
	if platform == "linux" && localSuffix.MatchString(installed) {
		base := localSuffix.ReplaceAllString(installed, "")
		if installed != s.Version || !stationrelease.ValidVersion(base) {
			return s
		}
		s.localBase, channelVersion = base, base
	} else if installed != s.Version {
		return s
	}
	if platform == "darwin" {
		s.channel, s.internalEdition, s.setupErr = stationrelease.MacChannel(root, channelVersion)
		if s.setupErr == nil && s.channel == nil {
			s.setupErr = errOfflineMac
		}
		return s
	}
	s.channel, s.setupErr = stationrelease.Open(configDir(root, platform), channelVersion)
	s.internalEdition = s.setupErr == nil && s.channel.Internal()
	return s
}

// InternalEdition is determined by the installation, never by user settings.
func (s *Service) InternalEdition() bool { return s != nil && s.internalEdition }

func (s *Service) releaseVersion() string {
	if s.localBase != "" {
		return s.localBase
	}
	return s.Version
}

func (s *Service) Installed(kind string) bool {
	switch kind {
	case "desktop":
		if s.Platform == "darwin" {
			return stationdesktop.MacExecutable(s.Root) != ""
		}
		if s.Platform == "windows" {
			return DesktopWorker(s.Root, s.Version) != ""
		}
		return regular(filepath.Join(s.Root, "desktop-worker", "decklab-mcp-worker"))
	case "titanx":
		if s.Platform == "darwin" {
			return stationtitanx.MacWorker(s.Root, s.Version) != ""
		}
		if s.Platform == "windows" {
			return stationtitanx.WindowsWorker(s.Root, s.Version) != ""
		}
		return stationtitanx.LinuxWorker("/") != ""
	}
	return false
}
func (s *Service) Needed(kind string) bool {
	return s != nil && s.setupErr == nil && s.localBase == "" && s.thin && (kind == "desktop" || kind == "titanx" && s.channel.Internal()) && !s.Installed(kind)
}
func (s *Service) Available() bool { return s != nil && s.setupErr == nil && s.available() }

// HoldWebCaseTurn keeps managed macOS updates from stopping a case
// assistant turn handled in Web, outside the private Agent's idle check.
func (s *Service) HoldWebCaseTurn() (func(), error) {
	if s == nil || s.Platform != "darwin" || s.MacSubmit == nil {
		return nil, nil
	}
	return readMacLock(filepath.Join(s.Base, ".macos", "cutover.lock"))
}

// AgentBlocked closes write admission while checking idleness. macOS can
// also be stopped from the installed launcher without an update receipt.
func (s *Service) AgentBlocked() bool {
	if s == nil {
		return false
	}
	if s.Platform == "darwin" {
		path := filepath.Join(s.Base, ".macos", "cutover.lock")
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			release, err := readMacLock(path)
			if err != nil {
				return true
			}
			release()
		}
	}
	return child(s.Receipt(false), "update_install_status")["state"] == "installing"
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
	case "", "desktop", "titanx":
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
	if inProgress(state) && (s.Platform == "windows" && float64(time.Now().Unix())-updated > 1500 ||
		s.Platform == "darwin" && kind == "" && s.macInterrupted(m)) {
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
			if id := get(m, "blocking_task_id"); taskID.MatchString(id) {
				receipt["blocking_task_id"] = id
			}
		}
		data["update_install_failure"] = receipt
	case "preparing", "prepared", "downloading", "installing", "installed":
		receipt["state"] = state
		if previous := get(m, "previous_version"); state == "installed" && kind == "" && stationrelease.Newer(get(m, "version"), previous) {
			receipt["previous_version"] = previous
		}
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
	} else if (state == "installed" || state == "installing") && stationrelease.Newer(req.version, s.releaseVersion()) {
		m["previous_version"] = s.releaseVersion()
	}
	if reason != nil {
		m["exit_code"] = 1
		m["error"] = reason.Error()
		var failure *packageFailure
		if errors.As(reason, &failure) {
			m["exit_code"] = failure.code
		}
		var pathErr *os.PathError
		if errors.As(reason, &pathErr) {
			m["error"] = "更新文件读写失败，请查看本机诊断"
		}
		var blocked *Blocker
		if errors.As(reason, &blocked) && taskID.MatchString(blocked.TaskID) {
			m["blocking_task_id"] = blocked.TaskID
		}
	}
	return write(s.statusPath, m)
}
func (s *Service) interrupted() error {
	m := child(s.Receipt(false), "update_install_status")
	if inProgress(get(m, "state")) {
		return s.record(request{kind: get(m, "component"), version: get(m, "version")}, "failed", errInterrupted)
	}
	return nil
}
