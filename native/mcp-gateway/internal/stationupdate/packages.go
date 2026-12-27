package stationupdate

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"decklab/mcp-gateway/internal/stationrelease"
)

type artifact = stationrelease.Package
type packages struct {
	source interface {
		Internal() bool
		Download(context.Context, artifact, io.Writer) error
	}
	main, desktop, titanx artifact
}

func filename(platform, kind, version string) string {
	if platform == "darwin" {
		if kind == "" {
			return "decklab-" + version + "-macos-arm64-complete.zip"
		}
		return ""
	}
	if platform == "linux" {
		prefix := "decklab"
		if kind != "" {
			prefix += "-" + kind
		}
		return prefix + "_" + version + "_amd64.deb"
	}
	prefix := "decklab-" + version + "-"
	switch kind {
	case "":
		return prefix + "windows-x64-setup.exe"
	case "station":
		return prefix + "station-windows-x64-setup.exe"
	}
	return prefix + kind + "-windows-amd64.zip"
}
func (s *Service) resolve(r *stationrelease.Release, kind string) artifact {
	key := s.Platform
	if kind != "" {
		key += "-" + kind
	}
	item, _ := r.Package(key, filename(s.Platform, kind, r.Version))
	return item
}
func (s *Service) upgrade(r *stationrelease.Release) packages {
	p := packages{source: r.Channel}
	if s.thin {
		desktop, titanx := s.Installed("desktop"), s.Installed("titanx")
		if s.Platform != "windows" || !desktop && !titanx {
			p.main = s.resolve(r, "station")
			if p.main.Name != "" {
				if desktop {
					p.desktop = s.resolve(r, "desktop")
					if p.desktop.Name == "" {
						return packages{}
					}
				}
				if titanx {
					p.titanx = s.resolve(r, "titanx")
					if !r.Internal() || p.titanx.Name == "" {
						return packages{}
					}
				}
				return p
			}
		}
	}
	p.main = s.resolve(r, "")
	return p
}
func (p packages) metadata() object {
	m := p.main.Metadata()
	if p.desktop.Name != "" {
		m["desktop"] = p.desktop.Metadata()
	}
	if p.titanx.Name != "" {
		m["titanx"] = p.titanx.Metadata()
	}
	return m
}
func (s *Service) component(ctx context.Context, kind string) (packages, error) {
	if !s.Needed(kind) {
		return packages{}, errComponent
	}
	key := s.Platform + "-" + kind
	item, e := s.channel.Component(ctx, key, filename(s.Platform, kind, s.Version), 512<<20)
	if kind == "desktop" && s.Platform == "windows" && (e != nil || !writable(s.Root)) {
		item, e = s.channel.Installer(ctx, s.Platform, filename(s.Platform, "", s.Version))
	}
	return packages{source: s.channel, main: item}, e
}
func (s *Service) Desktop(ctx context.Context, onlyStatus, local bool) (object, error) {
	// On Mac the worker ships in the complete ZIP. A missing worker
	// requires replacing the bundle, never downloading a separate add-on.
	if s.Platform == "darwin" && (s.setupErr == errOfflineMac || s.setupErr == nil) {
		return object{"needed": !s.Installed("desktop"), "platform": s.Platform, "local_install": false}, nil
	}
	if s.setupErr != nil {
		return nil, s.setupErr
	}
	if !s.Needed("desktop") {
		return object{"needed": false}, nil
	}
	m := object{"needed": true, "version": s.Version}
	if !onlyStatus {
		p, e := s.component(ctx, "desktop")
		if e != nil {
			return nil, e
		}
		m["platform"], m["local_install"], m["package"] = s.Platform, local, p.metadata()
	}
	return m, nil
}

func (s *Service) Check(ctx context.Context, local bool) (object, error) {
	return s.check(ctx, local, false)
}

func (s *Service) CheckWithHistory(ctx context.Context, local bool) (object, error) {
	return s.check(ctx, local, true)
}

// InstalledHistory reads only the document shipped with this installation.
// A disconnected workstation can show its changes after an upgrade.
func (s *Service) InstalledHistory(from string) (object, error) {
	current := s.releaseVersion()
	if !stationrelease.Newer(current, from) {
		return nil, errInput
	}
	path := filepath.Join(s.Root, "CHANGELOG.md")
	if s.Platform == "linux" {
		path = filepath.Join(s.Root, "..", "..", "share", "doc", "decklab", "CHANGELOG.md")
	}
	raw, _ := read(path, stationrelease.MaxChangelog)
	history, complete := stationrelease.Changelog(string(raw), from, current)
	return object{"current": current, "installed_since": from, "history": history, "history_complete": complete}, nil
}

func (s *Service) check(ctx context.Context, local, history bool) (object, error) {
	if s.setupErr == errOfflineMac {
		return object{"current": s.Version, "latest": s.Version, "available": false, "platform": s.Platform, "channel": "offline", "local_install": false}, nil
	}
	if s.setupErr != nil {
		return nil, s.setupErr
	}
	current := s.releaseVersion()
	r, e := s.channel.Latest(ctx)
	if e != nil {
		return nil, e
	}
	ch := "github"
	if r.Internal() {
		ch = "nexus"
	}
	pkg := s.upgrade(r).metadata()
	available := stationrelease.Newer(r.Version, current)
	if s.Platform == "darwin" && pkg == nil {
		// A newer release may not include an Apple Silicon package.
		available = false
	}
	canInstall := local && pkg != nil && available
	m := object{"current": current, "latest": r.Version, "available": available, "platform": s.Platform,
		"channel": ch, "release_url": r.Link, "notes": r.Notes, "local_install": canInstall, "package": pkg}
	if history && available {
		m["history"], m["history_complete"] = r.History(ctx, current)
	}
	if s.localBase != "" {
		m["package_version"] = s.Version
	}
	if canInstall && s.cache != "" {
		m["local_prepare"] = true
	}
	return m, nil
}

func validPackageName(name string) bool {
	return name != "" && filepath.Base(name) == name && name != "." && name != ".." && !strings.ContainsAny(name, "\\/:")
}

func (p packages) download(ctx context.Context, dir string, item artifact) (string, error) {
	if !validPackageName(item.Name) {
		return "", errVersion
	}
	path := filepath.Join(dir, item.Name)
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return "", e
	}
	e = p.source.Download(ctx, item, f)
	if closeErr := f.Close(); e == nil {
		e = closeErr
	}
	return path, e
}
func (s *Service) resolveInstall(ctx context.Context, req request) (packages, error) {
	if s.setupErr != nil {
		return packages{}, s.setupErr
	}
	if req.kind != "" {
		if req.version != s.Version {
			return packages{}, errVersion
		}
		return s.component(ctx, req.kind)
	}
	r, e := s.channel.Latest(ctx)
	if e != nil {
		return packages{}, e
	}
	if r.Version != req.version || !stationrelease.Newer(r.Version, s.releaseVersion()) {
		return packages{}, errVersion
	}
	p := s.upgrade(r)
	if p.main.Name == "" {
		return packages{}, errVersion
	}
	return p, nil
}
