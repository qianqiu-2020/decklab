package stationupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strconv"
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
	if platform == "linux" {
		switch kind {
		case "web-assets":
			return "decklab-web-assets_" + version + "_amd64.zip"
		case "web-assets-metadata":
			return "decklab-web-assets_" + version + "_amd64.json"
		}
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
	case "web-assets":
		return prefix + "web-windows-amd64.zip"
	case "web-assets-metadata":
		return prefix + "web-windows-amd64.json"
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

func (s *Service) Check(ctx context.Context, local, web bool) (object, error) {
	current := s.Version
	latest := s.checkOnly
	if latest != nil {
		current = localSuffix.ReplaceAllString(current, "")
	} else if s.setupErr != nil {
		return nil, s.setupErr
	} else {
		latest = s.channel.Latest
	}
	r, e := latest(ctx)
	if e != nil {
		return nil, e
	}
	ch := "github"
	if r.Internal() {
		ch = "nexus"
	}
	m := object{"current": current, "latest": r.Version, "available": newer(r.Version, current), "platform": s.Platform, "channel": ch, "release_url": r.Link, "notes": r.Notes, "local_install": local && s.checkOnly == nil}
	if s.checkOnly != nil {
		// A package URL also enables the manual installer command in the Web UI.
		return m, nil
	}
	m["package"] = s.upgrade(r).metadata()
	if web {
		if p, runtime, e := s.webRelease(ctx, r); e == nil && (!runtime || s.WebRuntimeSupported()) {
			m["web_component"] = object{"version": r.Version, "size": p.Size, "can_install": true}
		}
	}
	return m, nil
}
func (s *Service) webRelease(ctx context.Context, r *stationrelease.Release) (artifact, bool, error) {
	if s.assets == nil {
		return artifact{}, false, errVersion
	}
	current := s.Version
	if s.active != nil {
		current = s.active.version
	}
	pkg := s.resolve(r, "web-assets")
	descriptor := s.resolve(r, "web-assets-metadata")
	if !newer(r.Version, current) || pkg.Name == "" || pkg.Size > maxRuntimeBytes || descriptor.Name == "" || descriptor.Size > 4096 {
		return artifact{}, false, errVersion
	}
	var buf bytes.Buffer
	if e := r.Download(ctx, descriptor, &buf); e != nil {
		return artifact{}, false, e
	}
	expected := s.assets.binding()
	expected["version"], expected["sha256"], expected["size"], expected["runtime"] = r.Version, pkg.SHA256, json.Number(strconv.FormatInt(pkg.Size, 10)), false
	data := decode(buf.Bytes())
	runtime, ok := data["runtime"].(bool)
	if !ok || !runtime && pkg.Size > maxWebBytes {
		return artifact{}, false, errVersion
	}
	expected["runtime"] = runtime
	if !maps.Equal(data, expected) {
		return artifact{}, false, errVersion
	}
	return pkg, runtime, nil
}
func (p packages) download(ctx context.Context, dir string, item artifact) (string, error) {
	if item.Name == "" || filepath.Base(item.Name) != item.Name || strings.ContainsAny(item.Name, "\\/:") {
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
	if r.Version != req.version || !newer(r.Version, s.Version) {
		return packages{}, errVersion
	}
	p := s.upgrade(r)
	if p.main.Name == "" {
		return packages{}, errVersion
	}
	return p, nil
}
