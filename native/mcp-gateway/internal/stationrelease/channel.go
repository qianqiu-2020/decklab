// Package stationrelease reads the installed release channel. The peer,
// version and expected filename are chosen by the installed application.
package stationrelease

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/strictjson"
)

const (
	project    = "https://github.com/qianqiu-2020/decklab"
	githubTags = "https://api.github.com/repos/qianqiu-2020/decklab/releases/tags/v"
)

var (
	versionPattern = regexp.MustCompile("^[0-9]{1,6}[.][0-9]{1,6}[.][0-9]{1,6}$")
	nexusPath      = regexp.MustCompile("^/repository(/[A-Za-z0-9_-]+){2,}$")
	segment        = regexp.MustCompile("^[A-Za-z0-9_.-]+$")
	checksum       = regexp.MustCompile("^[a-f0-9]{64}$")
	errChannel     = errors.New("发行版标识或更新渠道配置无效，请使用原渠道安装包修复")
	errManifest    = errors.New("无法验证当前版本的组件清单")
	errPackage     = errors.New("组件下载或校验失败")
)

type object = map[string]any
type Channel struct {
	base, version string
	client        *http.Client
}
type Package struct {
	Name, SHA256 string
	Size         int64
	address      string
}

func readConfig(root, file string, limit int64) ([]byte, error) {
	path := filepath.Join(root, file)
	info, e := os.Lstat(path)
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errChannel
	}
	return os.ReadFile(path)
}
func decode(data []byte) object {
	if !utf8.Valid(data) {
		return nil
	}
	v, e := strictjson.Decode(data)
	if e != nil {
		return nil
	}
	m, _ := v.(object)
	return m
}
func ValidVersion(v string) bool { return versionPattern.MatchString(v) }

func Open(root, version string) (*Channel, error) {
	edition, e := readConfig(root, "release-edition.txt", 128)
	if e != nil || !ValidVersion(version) {
		return nil, errChannel
	}
	c := &Channel{version: version}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	raw, e := readConfig(root, "update-channel.json", 65536)
	switch strings.TrimSpace(string(edition)) {
	case "community":
		if !errors.Is(e, os.ErrNotExist) {
			return nil, errChannel
		}
		if _, e = os.Lstat(filepath.Join(root, "update-nexus-ca.pem")); !errors.Is(e, os.ErrNotExist) {
			return nil, errChannel
		}
	case "internal":
		cfg := decode(raw)
		if e != nil || cfg == nil {
			return nil, errChannel
		}
		for k, v := range cfg {
			if k != "nexus_base" && (k != "nexus_ca" || v != true) {
				return nil, errChannel
			}
		}
		base, _ := cfg["nexus_base"].(string)
		c.base = strings.TrimRight(base, "/")
		u, e := url.Parse(c.base)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(c.base, "#\\") || !nexusPath.MatchString(u.Path) {
			return nil, errChannel
		}
		if cfg["nexus_ca"] == true {
			pem, e := readConfig(root, "update-nexus-ca.pem", 128<<10)
			roots := x509.NewCertPool()
			if e != nil || !roots.AppendCertsFromPEM(pem) {
				return nil, errChannel
			}
			tlsConfig.RootCAs = roots
		}
	default:
		return nil, errChannel
	}
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, DisableKeepAlives: true, DialContext: (&net.Dialer{Timeout: 12 * time.Second}).DialContext, TLSClientConfig: tlsConfig, TLSHandshakeTimeout: 12 * time.Second, ResponseHeaderTimeout: 12 * time.Second}
	c.client = &http.Client{Transport: transport, Timeout: 15 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 || !c.allowed(r.URL) {
			return errPackage
		}
		return nil
	}}
	return c, nil
}

func (c *Channel) allowed(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return false
	}
	if c.base == "" {
		switch u.Host {
		case "api.github.com", "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
			return true
		}
		return false
	}
	tail, ok := strings.CutPrefix(u.String(), c.base+"/")
	if !ok {
		return false
	}
	for part := range strings.SplitSeq(tail, "/") {
		if part == "." || part == ".." || !segment.MatchString(part) {
			return false
		}
	}
	return true
}

func (c *Channel) get(ctx context.Context, address string) (io.ReadCloser, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if e != nil || !c.allowed(req.URL) {
		return nil, errPackage
	}
	req.Header.Set("User-Agent", "DeckLab/"+c.version)
	res, e := c.client.Do(req)
	if e != nil {
		return nil, errPackage
	}
	if res.StatusCode != 200 {
		res.Body.Close()
		return nil, errPackage
	}
	return res.Body, nil
}

// Component accepts one unambiguous artifact from the exact installed release.
func (c *Channel) Component(ctx context.Context, key, filename string, limit int64) (Package, error) {
	if !segment.MatchString(filename) || filename == "." || filename == ".." {
		return Package{}, errManifest
	}
	addr := githubTags + c.version
	if c.base != "" {
		addr = c.base + "/v" + c.version + "/release.json"
	}
	m, e := c.manifest(ctx, addr)
	if e != nil {
		return Package{}, e
	}
	return c.asset(m, "components", key, filename, limit)
}

func (c *Channel) manifest(ctx context.Context, addr string) (object, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, e := c.get(ctx, addr)
	if e != nil {
		return nil, errManifest
	}
	defer body.Close()
	raw, e := io.ReadAll(io.LimitReader(body, 1<<20+1))
	if e != nil || len(raw) > 1<<20 {
		return nil, errManifest
	}
	return decode(raw), nil
}

func (c *Channel) asset(m object, group, key, filename string, limit int64) (Package, error) {
	if !segment.MatchString(filename) || filename == "." || filename == ".." {
		return Package{}, errManifest
	}
	var e error
	pkg := Package{Name: filename}
	var entry object
	if c.base == "" {
		if m["draft"] != false || m["prerelease"] != false || m["tag_name"] != "v"+c.version {
			return Package{}, errManifest
		}
		pkg.address = project + "/releases/download/v" + c.version + "/" + filename
		assets, _ := m["assets"].([]any)
		for _, v := range assets {
			asset, _ := v.(object)
			if asset["name"] == filename {
				if entry != nil {
					return Package{}, errManifest
				}
				entry = asset
			}
		}
		if entry["state"] != "uploaded" || entry["browser_download_url"] != pkg.address {
			return Package{}, errManifest
		}
		digest, _ := entry["digest"].(string)
		pkg.SHA256, _ = strings.CutPrefix(digest, "sha256:")
		if pkg.SHA256 == digest {
			return Package{}, errManifest
		}
	} else {
		if m["schema"] != json.Number("1") || m["edition"] != "internal" || m["version"] != c.version {
			return Package{}, errManifest
		}
		components, _ := m[group].(object)
		entry, _ = components[key].(object)
		if entry["name"] != filename {
			return Package{}, errManifest
		}
		pkg.address = c.base + "/v" + c.version + "/" + filename
		pkg.SHA256, _ = entry["sha256"].(string)
	}
	size, _ := entry["size"].(json.Number)
	pkg.Size, e = size.Int64()
	if e != nil || pkg.Size <= 0 || pkg.Size > limit || pkg.Size > 512<<20 || !checksum.MatchString(pkg.SHA256) {
		return Package{}, errManifest
	}
	return pkg, nil
}

func (c *Channel) Download(ctx context.Context, pkg Package, dst io.Writer) error {
	prefix := c.base
	if prefix == "" {
		prefix = project + "/releases/download"
	}
	if pkg.address != prefix+"/v"+c.version+"/"+pkg.Name || pkg.Size <= 0 || pkg.Size > 512<<20 {
		return errPackage
	}
	body, e := c.get(ctx, pkg.address)
	if e != nil {
		return errPackage
	}
	defer body.Close()
	hash := sha256.New()
	n, e := io.Copy(io.MultiWriter(dst, hash), io.LimitReader(body, pkg.Size+1))
	if e != nil || n != pkg.Size || hex.EncodeToString(hash.Sum(nil)) != pkg.SHA256 {
		return errPackage
	}
	return nil
}
