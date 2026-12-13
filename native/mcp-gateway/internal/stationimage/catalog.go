package stationimage

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

type Fields = map[string]any

const maxIndex = 2 << 20

var rawImage = regexp.MustCompile(`\.(img|raw)(\.|$)`)
var htmlTag = regexp.MustCompile(`<[^>]*>`)

func Format(name string) string {
	low := strings.ToLower(name)
	if low == "flash-all.zip" || low == "flash_all.zip" || rawImage.MatchString(low) {
		return ""
	}
	for _, s := range []string{".tar.gz", ".tgz", ".tar", ".zip"} {
		if strings.HasSuffix(low, s) {
			return "package"
		}
	}
	for _, s := range []string{".itb", ".ext4", ".bin"} {
		if strings.HasSuffix(low, s) {
			return "partition-file"
		}
	}
	return ""
}
func EscapePath(p string) string {
	return strings.ReplaceAll(url.QueryEscape(p), "+", "%20")
}
func escaped(p string) string { return strings.ReplaceAll(EscapePath(p), "%2F", "/") }

type anchor struct {
	href, line string
	cells      *[]string
}

func links(raw string) []anchor {
	z := html.NewTokenizer(strings.NewReader(raw))
	var rows []anchor
	var fields *[]string
	var cell *strings.Builder
	var link *anchor
	pos := 0
	// The same link may be inside an HTML table or on a plain index line.
	// Keep row references until all its date and size cells have been read.
	for len(rows) < 4096 {
		kind := z.Next()
		if kind == html.ErrorToken {
			break
		}
		start := pos
		pos += len(z.Raw())
		switch kind {
		case html.StartTagToken:
			t := z.Token()
			switch t.Data {
			case "tr":
				fields = &[]string{}
			case "td":
				cell = &strings.Builder{}
			case "a":
				link = nil
				for _, a := range t.Attr {
					if a.Key == "href" && len(a.Val) <= 8192 {
						line := raw[start:]
						if i := strings.IndexByte(line[:min(len(line), 16384)], '\n'); i >= 0 {
							line = line[:i]
						} else {
							line = line[:min(len(line), 16384)]
						}
						link = &anchor{a.Val, line, fields}
					}
				}
			}
		case html.TextToken:
			if cell != nil && cell.Len() < 8192 {
				cell.Write(z.Text())
			}
		case html.EndTagToken:
			switch z.Token().Data {
			case "a":
				if link != nil {
					rows = append(rows, *link)
					link = nil
				}
			case "tr":
				fields = nil
			case "td":
				if fields != nil && cell != nil && len(*fields) < 3 {
					*fields = append(*fields, strings.Join(strings.Fields(cell.String()), " "))
				}
				cell = nil
			}
		}
	}
	return rows
}

func (s Source) ParseIndex(dir, raw string) []Fields {
	base, _ := url.Parse(s.Browse + escaped(dir))
	browse, _ := url.Parse(s.Browse)
	download, _ := url.Parse(s.Download)
	seen := map[string]bool{}
	entries := []Fields{}
	for _, a := range links(raw) {
		if a.href == "" || a.href == "../" || a.href == "./" {
			continue
		}
		target, e := base.Parse(a.href)
		if e != nil || target.Scheme != "https" || target.User != nil || target.RawQuery != "" || target.Fragment != "" {
			continue
		}
		folder := strings.HasSuffix(target.EscapedPath(), "/")
		root := download
		if folder {
			root = browse
		}
		if target.Host != root.Host || !strings.HasPrefix(target.Path, root.Path) {
			continue
		}
		relative, e := CatalogPath(strings.TrimPrefix(target.Path, root.Path))
		if e != nil || relative == "" || !strings.HasPrefix(relative, dir) || relative == dir {
			continue
		}
		if !folder {
			relative = strings.TrimSuffix(relative, "/")
		}
		name := strings.TrimSuffix(relative[len(dir):], "/")
		if name == "" || strings.Contains(name, "/") || name[0] == '.' || name[0] == '_' || seen[relative] {
			continue
		}
		kind := "directory"
		if !folder {
			kind = Format(name)
		}
		if kind == "" {
			continue
		}
		seen[relative] = true
		item := Fields{"name": name, "path": relative, "kind": kind}
		if !folder {
			item["url"], item["validation"] = s.Download+escaped(relative), "preview-required"
			if a.cells != nil && len(*a.cells) >= 3 {
				cells := *a.cells
				item["modified"], item["size_label"] = cells[1], cells[2]
				if n, e := strconv.ParseUint(cells[2], 10, 63); e == nil {
					item["size"] = int64(n)
				}
			} else {
				words := strings.Fields(htmlTag.ReplaceAllString(a.line, ""))
				n := len(words)
				if n >= 4 {
					item["modified"], item["size_label"] = strings.Join(words[n-3:n-1], " "), words[n-1]
				}
			}
		}
		entries = append(entries, item)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if (a["kind"] == "directory") != (b["kind"] == "directory") {
			return a["kind"] == "directory"
		}
		return strings.ToLower(a["name"].(string)) < strings.ToLower(b["name"].(string))
	})
	return entries[:min(1024, len(entries))]
}

type catalogKey struct {
	source   Source
	id, path string
}
type catalogPage struct {
	at      time.Time
	entries []Fields
}
type Catalog struct {
	mu    sync.Mutex
	pages map[catalogKey]catalogPage
	fifo  []catalogKey
}

func (c *Catalog) Page(ctx context.Context, sources map[string]Source, id, dir string, refresh bool, do Exchange) (Fields, error) {
	s, ok := sources[id]
	if !ok {
		if id == "internal" {
			return nil, errors.New("组织镜像源尚未配置")
		}
		return nil, errors.New("unknown image source")
	}
	dir, e := CatalogPath(dir)
	if e != nil {
		return nil, e
	}
	key := catalogKey{s, id, dir}
	c.mu.Lock()
	cached, hit := c.pages[key]
	c.mu.Unlock()
	if !hit || refresh || time.Since(cached.at) >= time.Minute {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if do == nil {
			do = Fetch
		}
		req := FetchRequest{URL: s.Browse + escaped(dir), Index: true, Organization: id == "internal"}
		resp, e := do(ctx, req)
		if e != nil {
			return nil, e
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 || !identityBytes(resp) {
			return nil, errors.New("镜像源暂不可访问")
		}
		data, e := io.ReadAll(io.LimitReader(resp.Body, maxIndex+1))
		if e != nil || len(data) > maxIndex {
			return nil, errors.New("镜像目录读取失败或过大")
		}
		cached = catalogPage{time.Now(), s.ParseIndex(dir, strings.ToValidUTF8(string(data), "�"))}
		c.mu.Lock()
		if c.pages == nil {
			c.pages = make(map[catalogKey]catalogPage)
		}
		if _, ok := c.pages[key]; !ok {
			if len(c.fifo) >= 128 {
				delete(c.pages, c.fifo[0])
				c.fifo = c.fifo[1:]
			}
			c.fifo = append(c.fifo, key)
		}
		c.pages[key] = cached
		c.mu.Unlock()
	}
	// Cache source metadata only. Artifact status belongs to a specific grant.
	entries := make([]Fields, len(cached.entries))
	for i, d := range cached.entries {
		entries[i] = maps.Clone(d)
	}
	choices := []Fields{}
	for _, k := range []string{"public", "internal"} {
		if v, ok := sources[k]; ok {
			choices = append(choices, Fields{"id": k, "name": v.Name})
		}
	}
	return Fields{"source": id, "source_name": s.Name, "path": dir, "entries": entries, "checked_at": float64(cached.at.UnixNano()) / 1e9, "sources": choices}, nil
}

func FleetDownload(sources map[string]Source, link string) bool {
	u, e := ImageURL(link)
	if e != nil || u.RawQuery != "" || Format(path.Base(u.Path)) == "" {
		return false
	}
	for _, s := range sources {
		if s.Contains(link) {
			return true
		}
	}
	return false
}
