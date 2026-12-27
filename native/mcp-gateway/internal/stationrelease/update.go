package stationrelease

import (
	"context"
	"encoding/json"
	"strings"
)

func (c *Channel) Internal() bool { return c != nil && c.base != "" }

type Release struct {
	*Channel
	Version, Notes, Link string
	data                 object
}

func (c *Channel) Latest(ctx context.Context) (*Release, error) {
	addr := strings.TrimSuffix(githubTags, "tags/v") + "latest"
	if c.Internal() {
		addr = c.base + "/latest.json"
	}
	m, e := c.manifest(ctx, addr)
	if e != nil {
		return nil, e
	}
	version, _ := m["version"].(string)
	notes, _ := m["notes"].(string)
	var link string
	if c.Internal() {
		_, ok := m["packages"].(object)
		if !ok || m["schema"] != json.Number("1") || m["edition"] != "internal" {
			return nil, errManifest
		}
		link = c.base + "/v" + version + "/release.json"
	} else {
		tag, _ := m["tag_name"].(string)
		var ok bool
		version, ok = strings.CutPrefix(tag, "v")
		if !ok || m["draft"] != false || m["prerelease"] != false {
			return nil, errManifest
		}
		notes, _ = m["body"].(string)
		link = project + "/releases/tag/" + tag
	}
	if !ValidVersion(version) {
		return nil, errManifest
	}
	runes := []rune(strings.TrimSpace(notes))
	cc := *c
	cc.version = version
	return &Release{&cc, version, string(runes[:min(len(runes), 24000)]), link, m}, nil
}

func (r *Release) Package(key, name string) (Package, error) {
	var group string
	switch key {
	case "linux", "windows", "darwin":
		group = "packages"
	case "linux-station", "windows-station", "linux-desktop", "windows-desktop", "linux-titanx", "windows-titanx":
		group = "components"
	default:
		return Package{}, errManifest
	}
	return r.asset(r.data, group, key, name, 512<<20)
}

func (p Package) Metadata() object {
	if p.Name == "" {
		return nil
	}
	return object{"name": p.Name, "url": p.address, "size": p.Size, "sha256": p.SHA256}
}

// Installer resolves the same-version complete Windows setup as a fallback
// for station installations where an unprivileged addon cannot be written.
func (c *Channel) Installer(ctx context.Context, platform, name string) (Package, error) {
	addr := githubTags + c.version
	if c.Internal() {
		addr = c.base + "/v" + c.version + "/release.json"
	}
	m, e := c.manifest(ctx, addr)
	if e != nil {
		return Package{}, e
	}
	return c.asset(m, "packages", platform, name, 512<<20)
}
