//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/json"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func (s *Station) sources() (map[string]stationimage.Source, error) {
	v, e := stationimage.Sources(s.config.ImageBrowse, s.config.ImageDownload)
	if e != nil {
		return nil, problem(400, "请检查组织镜像源设置")
	}
	return v, nil
}
func downloadName(source string) string {
	u, _ := url.Parse(source)
	path := u.EscapedPath()
	name, _ := url.PathUnescape(path[strings.LastIndexByte(path, '/')+1:])
	if name == "" {
		return "image.bin"
	}
	return name
}
func downloadDigests(link string, name, sha any, serial string) []string {
	digest := func(n any) string {
		return fingerprint(stationconfig.ASCIIJSON(object{"kind": "image-download", "url": link, "name": n, "sha256": sha, "serial": serial}))
	}
	keys := []string{digest(name)}
	if basename := downloadName(link); name == nil {
		keys = append(keys, digest(basename))
	} else if name == basename {
		keys = append(keys, digest(nil))
	}
	return keys
}
func (s *Station) downloadMatches(r request, keys []string) (map[string]stationtask.DownloadMatch, error) {
	rows := map[string]stationtask.DownloadMatch{}
	for chunk := range slices.Chunk(keys, 100) {
		res, e := s.registry.ImageDownload(r.ctx, stationtask.ImageDownload{Action: "matches", Actor: r.actor, Digests: chunk})
		if e != nil {
			return nil, e
		}
		for _, v := range *res.Matches {
			if _, ok := rows[v.Digest]; ok {
				continue
			}
			if v.ArtifactID != nil && (v.Size == nil || !s.artifacts.Cached(*v.ArtifactID, *v.Size)) {
				continue
			}
			rows[v.Digest] = v
		}
	}
	return rows, nil
}
func preferredDownload(rows map[string]stationtask.DownloadMatch, keys []string) stationtask.DownloadMatch {
	var best stationtask.DownloadMatch
	for _, key := range keys {
		if row, ok := rows[key]; ok {
			if row.ArtifactID != nil {
				return row
			}
			if best.TaskID == "" {
				best = row
			}
		}
	}
	return best
}
func (s *Station) imageIndex(r request) (object, error) {
	if r.connection != "" {
		return nil, problem(403, "image library requires board access")
	}
	if r.path == "image-library" {
		return s.imageLibrary(r)
	}
	sources, e := s.sources()
	if e != nil {
		return nil, e
	}
	id := r.q.Get("source")
	if !r.q.Has("source") {
		id = "public"
	}
	path := r.q.Get("path")
	if _, ok := sources[id]; !ok {
		if id == "internal" {
			return nil, problem(503, "组织镜像源尚未配置")
		}
		return nil, problem(400, "unknown image source")
	}
	if _, e = stationimage.CatalogPath(path); e != nil {
		return nil, problem(400, e.Error())
	}
	page, e := s.catalog.Page(r.ctx, sources, id, path, r.q.Get("refresh") == "1", s.config.FetchImage)
	if e != nil {
		message := "公开镜像源暂不可访问，请检查控制机网络"
		if id == "internal" {
			message = "内部镜像源暂不可访问，请检查控制机内网连接"
		}
		if strings.Contains(e.Error(), "TLS certificate") {
			message = "镜像源 HTTPS 证书不受信任，请由管理员在控制机配置组织 CA 或更新系统证书"
		}
		return nil, problem(502, message)
	}
	serial := r.q.Get("serial")
	if r.actor == "web" {
		serial = ""
	}
	entries := page["entries"].([]object)
	var all []string
	group := make([][]string, len(entries))
	for i, item := range entries {
		if link := text(item, "url"); link != "" {
			group[i] = downloadDigests(link, item["name"], nil, serial)
			all = append(all, group[i]...)
		}
	}
	matches, e := s.downloadMatches(r, all)
	if e != nil {
		return nil, e
	}
	for i, item := range entries {
		if row := preferredDownload(matches, group[i]); row.TaskID != "" {
			state := "downloading"
			if row.ArtifactID != nil {
				state = "cached"
			}
			item["download_state"] = state
		}
	}
	return page, nil
}
func (s *Station) latestPreparation(r request, id string) (*stationtask.TaskReceipt, error) {
	q := stationtask.ImagePrepare{Action: "latest", ArtifactID: id, LibraryOwner: r.owner}
	q.Actor = r.actor
	latest, e := s.registry.ImagePrepare(r.ctx, q)
	if e != nil || latest.TaskID == nil {
		return nil, e
	}
	m, e := s.readJob(r, *latest.TaskID)
	if e != nil {
		return nil, e
	}
	task := m["task"].(*stationtask.TaskReceipt)
	if task.State == "completed" {
		var result object
		if json.Unmarshal(task.Result, &result) == nil {
			digest := text(child(result, "artifact"), "sha256")
			if stationtask.ValidDigest(digest) {
				dir := s.imageDir(digest)
				if !stationflash.OwnedWorkspace(s.flashRoot(), dir) {
					return nil, nil
				}
				if f, e := os.Lstat(filepath.Join(dir, "prepared-"+digest+".json")); e != nil || !f.Mode().IsRegular() {
					return nil, nil
				}
			}
		}
	}
	return task, nil
}
func (s *Station) imageLibrary(r request) (object, error) {
	history := r.q.Get("history") == "1"
	var serial *string
	if r.q.Has("serial") {
		sn := r.q.Get("serial")
		serial = &sn
	}
	res, e := s.registry.ImageDownload(r.ctx, stationtask.ImageDownload{Action: "library", Actor: r.actor, Serial: serial, History: history})
	if e != nil {
		return nil, e
	}
	tasks := []any{}
	for _, id := range *res.Tasks {
		doc, e := s.readJob(r, id)
		if e != nil {
			return nil, e
		}
		tasks = append(tasks, doc["task"])
	}
	result := object{"tasks": tasks}
	if history {
		return result, nil
	}
	members := map[string]bool{}
	if r.q.Get("group") == "fastboot-sequences" {
		owner, visible := r.sequenceOwner()
		presets, e := s.artifacts.WorkspacePresets(owner, members)
		if e != nil {
			return nil, e
		}
		dirs := []object{}
		if visible {
			for _, p := range presets {
				legacy := map[string]bool{}
				for _, id := range p.Artifacts {
					legacy[id] = true
				}
				for _, id := range p.Files {
					delete(legacy, id)
				}
				names := slices.Sorted(maps.Keys(p.Files))
				if names == nil {
					names = []string{}
				}
				dirs = append(dirs, object{"id": p.ID, "name": p.Name, "script": p.Script, "revision": p.Revision, "files": names, "legacy_files": len(legacy)})
			}
		}
		result["sequences"] = dirs
	}
	items := []object{}
	owner := stationartifact.Owner{Actor: r.actor}
	if r.actor != "web" {
		owner.Serial = serial
	}
	for _, id := range *res.Artifacts {
		if members[id] {
			continue
		}
		row, e := s.artifacts.Get(r.ctx, id, owner)
		if e != nil {
			return nil, e
		}
		item := cachedImage(row)
		s.directoryInfo(row, item)
		item["updated"] = row.Updated
		prep, e := s.latestPreparation(r, id)
		if e != nil {
			return nil, e
		}
		if prep != nil {
			item["preparation_task"] = prep
		}
		items = append(items, item)
	}
	result["artifacts"] = items
	return result, nil
}
func cachedImage(r *stationartifact.Record) object {
	return object{"id": r.ID, "name": r.Name, "size": r.Size, "sha256": r.SHA256, "serial": r.Serial, "state": r.State}
}
