package stationimage

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

type Source struct{ Name, Browse, Download string }

const nexusRoot = "/service/rest/repository/browse/"

var errURL = errors.New("image URL must be HTTP(S), without credentials or fragment")

func ImageURL(s string) (*url.URL, error) {
	if s == "" || len(s) > 8192 || strings.ContainsFunc(s, func(c rune) bool { return c <= 32 || c == 127 || c == '\\' }) {
		return nil, errURL
	}
	u, e := url.Parse(s)
	if e != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil, errURL
	}
	if p := u.Port(); p != "" {
		if n, e := strconv.Atoi(p); e != nil || n < 1 || n > 65535 {
			return nil, errURL
		}
	}
	return u, nil
}
func directory(s string, origin bool) (*url.URL, error) {
	u, e := ImageURL(s)
	if e != nil || len(s) > 2048 || u.Scheme != "https" || strings.ContainsAny(s, "?#%") || strings.HasPrefix(u.Path, "//") || !(strings.HasSuffix(u.Path, "/") || origin && u.Path == "") {
		return nil, errURL
	}
	for part := range strings.SplitSeq(u.Path, "/") {
		if part == "." || part == ".." {
			return nil, errURL
		}
	}
	return u, nil
}
func Sources(browse, download string) (map[string]Source, error) {
	const public = "https://archive.spacemit.com/image/"
	sources := map[string]Source{"public": {"公开镜像", public, public}}
	browse, download = strings.TrimSpace(browse), strings.TrimSpace(download)
	if browse == "" && download == "" {
		return sources, nil
	}
	u, e := directory(browse, true)
	if e != nil {
		return nil, e
	}
	origin := "https://" + u.Host
	if u.Path == "" || u.Path == "/" {
		browse, download = origin+nexusRoot+"image/", origin+"/repository/image/"
	} else if download == "" {
		name, ok := strings.CutPrefix(strings.TrimSuffix(u.Path, "/"), nexusRoot)
		if !ok || name == "" || strings.ContainsFunc(name, func(c rune) bool {
			return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_.-", c))
		}) {
			return nil, errors.New("自定义目录需要填写组织镜像下载地址")
		}
		download = origin + "/repository/" + name + "/"
	}
	if _, e = directory(download, false); e != nil {
		return nil, e
	}
	sources["internal"] = Source{"组织镜像", browse, download}
	return sources, nil
}

func CatalogPath(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	decoded, e := url.PathUnescape(p)
	if len(p) > 2048 || e != nil || decoded != p || strings.ContainsFunc(p, func(c rune) bool { return c < 32 || strings.ContainsRune("\\?#", c) }) {
		return "", errors.New("invalid image catalog path")
	}
	parts := strings.Split(strings.TrimRight(p, "/"), "/")
	if parts[0] != "k1" && parts[0] != "k3" {
		return "", errors.New("catalog is restricted to K1 and K3 images")
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("invalid image catalog path")
		}
	}
	return strings.Join(parts, "/") + "/", nil
}
func httpsPort(u *url.URL) string {
	if u.Port() == "" {
		return "443"
	}
	return u.Port()
}
func (s Source) Contains(link string) bool {
	u, e := ImageURL(link)
	if e != nil || u.Scheme != "https" || strings.HasSuffix(u.Path, "/") {
		return false
	}
	base, e := directory(s.Download, false)
	if e != nil || !strings.EqualFold(base.Hostname(), u.Hostname()) || httpsPort(base) != httpsPort(u) {
		return false
	}
	relative, ok := strings.CutPrefix(u.Path, base.Path)
	if !ok || relative == "" {
		return false
	}
	_, e = CatalogPath(relative)
	return e == nil
}
