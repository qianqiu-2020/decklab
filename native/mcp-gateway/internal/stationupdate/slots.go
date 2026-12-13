package stationupdate

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationrelease"
)

const (
	webManifest = "web-assets-manifest.json"
	maxWebBytes = 64 << 20
	maxManifest = 512 << 10
)

var (
	errRuntime = errors.New("此 Web 组件包含旧版服务代码，请升级完整工位包")
	errSlot    = errors.New("网页资源记录或权限无效，请使用完整工位包修复")
	errReady   = errors.New("网页服务未就绪或未加载预期组件")
	noticePath = regexp.MustCompile(`^web-runtime/third-party/mcp-gateway/(inventory[.]json|[A-Za-z0-9_./~-]+/(?i:LICENSE|COPYING|NOTICE|PATENTS)([.-][A-Za-z0-9_.-]+)?)$`)
	assetPath  = regexp.MustCompile("^[A-Za-z0-9_./-]+$")
)

type slots struct {
	native                       bool
	root, installation, platform string
	identity                     object
	required                     map[string]bool
	owner                        int
}
type slot struct{ path, version, sha, executable string }

func (a *slot) component() any {
	if a == nil {
		return nil
	}
	return object{"version": a.version, "sha256": a.sha}
}
func (a *slot) key() any {
	if a == nil {
		return nil
	}
	return a.sha
}
func Compatibility(root, platform string) (object, error) {
	edition := line(filepath.Join(configDir(root, platform), "release-edition.txt"))
	var version, collector, agent string
	switch platform {
	case "windows":
		version = line(filepath.Join(root, "package-version.txt"))
		collector, _ = fileHash(filepath.Join(root, "decklab.exe"), 512<<20)
		agent = collector
	case "linux":
		version = get(readObject(filepath.Join(root, "installation.json"), 4096), "version")
		collector = line(filepath.Join(root, ".collector-build-id"))
		agent = line(filepath.Join(root, ".agent-build-id"))
	}
	if !stationrelease.ValidVersion(version) || edition != "community" && edition != "internal" || !digestPattern.MatchString(collector) || !digestPattern.MatchString(agent) {
		return nil, errInstallation
	}
	return object{"station_version": version, "edition": edition, "collector_build_id": collector, "agent_build_id": agent}, nil
}
func newSlots(root, platform string, required map[string]bool) (*slots, error) {
	identity, e := Compatibility(root, platform)
	if e != nil {
		return nil, e
	}
	dir, e := assetDirectory(root)
	if e != nil {
		return nil, e
	}
	return &slots{root: dir, installation: root, platform: platform, identity: identity, required: required, native: nativeCapable(root, identity)}, nil
}
func (a *slots) binding() object {
	m := maps.Clone(a.identity)
	m["schema"] = json.Number("1")
	m["component"] = a.platform + "-web-assets"
	return m
}
func (a *slots) initialize() (*stationowner.Lock, error) {
	if a.platform == "windows" {
		parent := filepath.Dir(a.root)
		if e := os.Mkdir(parent, 0700); e != nil && !os.IsExist(e) {
			return nil, e
		}
		if e := trusted(parent, true, a.owner); e != nil {
			return nil, e
		}
	}
	for _, dir := range []string{a.root, filepath.Join(a.root, "slots")} {
		if e := os.Mkdir(dir, 0755); e == nil {
			if e = os.Chmod(dir, 0755); e != nil {
				return nil, e
			}
		} else if !os.IsExist(e) {
			return nil, e
		}
		if e := trusted(dir, true, a.owner); e != nil {
			return nil, e
		}
	}
	path := filepath.Join(a.root, "installer.lock")
	if e := trusted(path, false, a.owner); e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	return stationowner.AcquireFile(path)
}
func (a *slots) selection() (object, error) {
	path := filepath.Join(a.root, "selection.json")
	empty := object{"active": nil, "previous": nil}
	for _, p := range []string{a.root, path} {
		if e := trusted(p, p == a.root, a.owner); e != nil {
			if os.IsNotExist(e) {
				return empty, nil
			}
			return nil, e
		}
	}
	m := readObject(path, 1024)
	if len(m) != 2 {
		return nil, errSlot
	}
	for k := range empty {
		v, ok := m[k]
		if !ok || v != nil && !digestPattern.MatchString(get(m, k)) {
			return nil, errSlot
		}
	}
	return m, nil
}
func (a *slots) validate(m object) error {
	fields := a.binding()
	if len(m) != len(fields)+2 {
		return errSlot
	}
	for k, v := range fields {
		if m[k] != v {
			return errVersion
		}
	}
	version := get(m, "version")
	if !stationrelease.ValidVersion(version) || newer(get(fields, "station_version"), version) {
		return errVersion
	}
	files := child(m, "files")
	if _, hasCode := files[runtimeName(a.platform)]; hasCode && !a.native {
		return errRuntime
	}
	n := len(a.required)
	for name := range files {
		if (name == runtimeName(a.platform) || files[runtimeName(a.platform)] != nil && noticePath.MatchString(name) && validPath(name)) && digestPattern.MatchString(get(files, name)) {
			n++
			continue
		}
		if strings.HasPrefix(name, "decklab_core/") {
			return errRuntime
		}
		if !a.required[name] || !validPath(name) || !assetPath.MatchString(name) || !digestPattern.MatchString(get(files, name)) {
			return errSlot
		}
	}
	if len(files) != n || files["index.html"] == nil {
		return errSlot
	}
	return nil
}
func (a *slots) load(sha string, verify bool) (*slot, error) {
	if sha == "" {
		return nil, nil
	}
	if !digestPattern.MatchString(sha) {
		return nil, errSlot
	}
	parent := filepath.Join(a.root, "slots")
	dir := filepath.Join(parent, sha)
	for _, p := range []string{a.root, parent, dir} {
		if e := trusted(p, true, a.owner); e != nil {
			return nil, e
		}
	}
	manifest := filepath.Join(dir, webManifest)
	if e := trusted(manifest, false, a.owner); e != nil {
		return nil, e
	}
	m := readObject(manifest, maxManifest)
	if m["archive_sha256"] != sha {
		return nil, errSlot
	}
	delete(m, "archive_sha256")
	if e := a.validate(m); e != nil {
		return nil, e
	}
	exe := runtimeName(a.platform)
	if verify {
		remaining := int64(maxWebBytes)
		for name, expected := range child(m, "files") {
			path := filepath.Join(dir, filepath.FromSlash(name))
			for d := filepath.Dir(path); d != dir; d = filepath.Dir(d) {
				if e := trusted(d, true, a.owner); e != nil {
					return nil, e
				}
			}
			if e := trusted(path, false, a.owner); e != nil {
				return nil, e
			}
			fi, e := os.Lstat(path)
			if e != nil {
				return nil, e
			}
			limit := remaining
			if name == exe {
				limit = maxRuntimeBytes
				if a.platform == "linux" && (fi.Mode()&0111 == 0 || fi.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0) {
					return nil, errSlot
				}
			} else {
				remaining -= fi.Size()
			}
			if hash, e := fileHash(path, limit); e != nil || hash != expected {
				return nil, errArchive
			}
			if name == exe && nativeWeb(path, a.platform) != nil {
				return nil, errArchive
			}
		}
	}
	return &slot{dir, get(m, "version"), sha, get(child(m, "files"), exe)}, nil
}
func (a *slots) stage(path, sha, version string) (*slot, error) {
	return a.stageBound(path, sha, version, nil)
}
func (a *slots) stageBound(path, sha, version string, runtime *bool) (*slot, error) {
	f, e := verified(path, sha, a.root, maxRuntimeBytes)
	if e != nil {
		return nil, e
	}
	defer discard(f)
	bundle, e := openBundle(f, webManifest, 2048, maxRuntimeBytes, maxManifest-128)
	if e != nil {
		return nil, e
	}
	if e = a.validate(bundle.manifest); e != nil {
		return nil, e
	}
	if version != "" && version != bundle.manifest["version"] {
		return nil, errVersion
	}
	exe := runtimeName(a.platform)
	if runtime != nil && *runtime != (bundle.entries[exe] != nil) {
		return nil, errVersion
	}
	var browser uint64
	for name, entry := range bundle.entries {
		if name != exe {
			browser += entry.UncompressedSize64
		}
	}
	if browser > maxWebBytes {
		return nil, errArchive
	}
	parent := filepath.Join(a.root, "slots")
	dst := filepath.Join(parent, sha)
	if _, e = os.Lstat(dst); os.IsNotExist(e) {
		dir, e := os.MkdirTemp(parent, ".stage-")
		if e != nil {
			return nil, e
		}
		defer os.RemoveAll(dir)
		if e = bundle.extract(dir); e != nil {
			return nil, e
		}
		for name := range bundle.entries {
			path := filepath.Join(dir, filepath.FromSlash(name))
			mode := os.FileMode(0644)
			if name == exe {
				if nativeWeb(path, a.platform) != nil {
					return nil, errArchive
				}
				mode = 0755
			}
			if e = os.Chmod(path, mode); e != nil {
				return nil, e
			}
			for parent := filepath.Dir(path); parent != dir; parent = filepath.Dir(parent) {
				if e = os.Chmod(parent, 0755); e != nil {
					return nil, e
				}
			}
		}
		bundle.manifest["archive_sha256"] = sha
		if e = write(filepath.Join(dir, webManifest), bundle.manifest); e != nil {
			return nil, e
		}
		if e = os.Chmod(dir, 0755); e != nil {
			return nil, e
		}
		if e = os.Rename(dir, dst); e != nil {
			return nil, e
		}
	}
	target, e := a.load(sha, true)
	if e != nil {
		return nil, e
	}
	// An existing slot with the right name must match the release we just
	// verified, even if its own inventory was rewritten along with its files.
	bundle.manifest["archive_sha256"] = sha
	if !reflect.DeepEqual(bundle.manifest, readObject(filepath.Join(dst, webManifest), maxManifest)) {
		return nil, errArchive
	}
	return target, nil
}
func (a *slots) offer(state object) object {
	current, e := a.load(get(state, "active"), false)
	if e != nil || current == nil {
		return nil
	}
	previous, e := a.load(get(state, "previous"), false)
	if e != nil {
		return nil
	}
	version := get(a.identity, "station_version")
	if previous != nil {
		version = previous.version
	}
	if !newer(current.version, version) {
		return nil
	}
	return object{"version": version, "token": stationconfig.Digest(state)}
}
func (s *Service) Rollback() object {
	if s == nil || s.active == nil {
		return nil
	}
	state, e := s.assets.selection()
	if e != nil || state["active"] != s.active.sha {
		return nil
	}
	return s.assets.offer(state)
}

type reload func(*slot) error

func (a *slots) change(before object, target *slot, restart reload) error {
	if before["active"] == target.key() {
		return restart(target)
	}
	previous, _ := a.load(get(before, "active"), true)
	path := filepath.Join(a.root, "selection.json")
	if e := write(path, object{"active": target.key(), "previous": previous.key()}); e != nil {
		return e
	}
	if e := restart(target); e != nil {
		if e = write(path, before); e != nil {
			return e
		}
		if e = restart(previous); e != nil {
			return errors.New("网页启用失败，已还原选择，但原服务未通过就绪检查")
		}
		return errors.New("网页启用失败，原网页已恢复")
	}
	return nil
}
func (s *Service) activateWeb(ctx context.Context, req request, archive, sha string, mark func() error) (*slot, error) {
	a := s.assets
	if a == nil {
		return nil, errInstallation
	}
	lock, e := a.initialize()
	if e != nil {
		return nil, e
	}
	defer lock.Close()
	state, e := a.selection()
	if e != nil {
		return nil, e
	}
	s.active, _ = a.load(get(state, "active"), true)
	restart, e := s.restart(ctx)
	if e != nil {
		return nil, e
	}
	var target *slot
	switch {
	case req.kind == "web-rollback":
		if state["active"] == nil && state["previous"] == nil {
			return nil, errSlot
		}
		if req.token != "" {
			offer := a.offer(state)
			if offer["token"] != req.token || offer["version"] != req.version {
				return nil, errVersion
			}
		}
		target, e = a.load(get(state, "previous"), true)
	case archive != "":
		target, e = a.stage(archive, sha, "")
	default:
		r, e := s.channel.Latest(ctx)
		if e != nil {
			return nil, e
		}
		if r.Version != req.version {
			return nil, errVersion
		}
		item, runtime, e := s.webRelease(ctx, r)
		if e != nil {
			return nil, e
		}
		dir, e := os.MkdirTemp(a.root, ".download-")
		if e != nil {
			return nil, e
		}
		defer os.RemoveAll(dir)
		p := packages{source: r.Channel}
		path, e := p.download(ctx, dir, item)
		if e != nil {
			return nil, e
		}
		target, e = a.stageBound(path, item.SHA256, req.version, &runtime)
		if e != nil {
			return nil, e
		}
	}
	if e != nil {
		return nil, e
	}
	if e = mark(); e != nil {
		return nil, e
	}
	return target, a.change(state, target, restart)
}
