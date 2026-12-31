//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/strictjson"
)

type imageOrigin struct {
	Version int                   `json:"version"`
	Root    string                `json:"directory"`
	Files   []stationimage.Member `json:"files"`
	Choice  object                `json:"table_choice,omitempty"`
}

func (s *Station) imageOrigin(row *stationartifact.Record) (*imageOrigin, error) {
	b, e := s.artifacts.Origin(row.ID)
	if e != nil {
		return nil, e
	}
	if b == nil {
		if strings.HasSuffix(row.Name, ".directory") {
			return nil, problem(409, "目录来源记录缺失，请重新选择控制机目录")
		}
		return nil, nil
	}
	var origin imageOrigin
	doc, e := strictjson.Decode(b)
	if e != nil || fingerprint(stationconfig.CompactASCII(doc)) != row.SHA256 || json.Unmarshal(b, &origin) != nil || origin.Version != 1 || len(origin.Files) == 0 {
		return nil, problem(409, "镜像目录来源记录无效")
	}
	return &origin, nil
}
func (s *Station) directoryInfo(row *stationartifact.Record, info object) {
	if row.Direction != "upload" || !strings.HasSuffix(row.Name, ".directory") {
		return
	}
	o, e := s.imageOrigin(row)
	if e != nil || o == nil {
		return
	}
	var total int64
	for _, f := range o.Files {
		if f.Size < 0 || f.Size > 32<<30-total {
			return
		}
		total += f.Size
	}
	info["directory"], info["directory_bytes"] = true, total
}
func scanImageTree(ctx context.Context, dir string) (*stationimage.Tree, error) {
	tree, e := stationimage.ScanTree(ctx, dir)
	if e == nil || ctx.Err() != nil {
		return tree, e
	}
	if errors.Is(e, stationimage.ErrCapacity) {
		return nil, problem(413, e.Error())
	}
	if errors.Is(e, os.ErrPermission) {
		return nil, controllerAccessError(dir)
	}
	return nil, problem(409, "镜像目录已变化或包含非普通文件，请重新读取")
}
func (s *Station) controllerOrigin(ctx context.Context, row *stationartifact.Record) (*imageOrigin, error) {
	o, e := s.imageOrigin(row)
	if e != nil || o == nil {
		return nil, e
	}
	curr, e := scanImageTree(ctx, o.Root)
	if e != nil {
		return nil, e
	}
	if !slices.Equal(curr.Files, o.Files) {
		return nil, problem(409, "目录内容已修改，请重新读取目录生成新版本")
	}
	return o, nil
}
func absolutePath(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	return !slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..")
}

const controllerAbsolutePath = "请输入控制机上的绝对路径，不支持 ~ 或 ..。"

// Keep the physical path checks for both browsing and import. In a packaged
// Linux service a private home can look missing even when it exists on disk.
func controllerAccessError(path string) error {
	path = stationpath.StoragePath(path)
	if runtime.GOOS == "linux" {
		for _, base := range []string{"/home", "/root", "/run/user"} {
			if path == base || strings.HasPrefix(path, base+"/") {
				return problem(400, "DeckLab 服务无法访问此路径。Linux 工位可能隔离了家目录。文件在浏览器所在电脑上时，请用「上传镜像文件」，或放到服务可读的共享目录。")
			}
		}
	}
	// Do not open an unchecked Windows device path to diagnose a rejection.
	if runtime.GOOS != "windows" {
		resolved, err := filepath.EvalSymlinks(path)
		switch {
		case os.IsNotExist(err):
			return problem(400, "控制机上不存在这个路径，请检查文件名和目录。")
		case err == nil && resolved != path:
			return problem(400, "控制机导入不支持符号链接，请使用实际路径。")
		}
	}
	return problem(400, "请确认控制机路径存在、没有链接，且 DeckLab 服务有读取权限。也可使用「上传镜像文件」。")
}

func (s *Station) importImage(r request, action string) (int, object, error) {
	m := r.data
	path := text(m, "path")
	if path == "" {
		path = text(m, "directory")
	}
	if !absolutePath(path) {
		return 400, nil, problem(400, controllerAbsolutePath)
	}
	path = filepath.Clean(path)
	lookup, archive := action == "import-status", action == "import-archive"
	if v, provided := m["archive_only"]; provided {
		b, ok := v.(bool)
		if !ok || !lookup {
			return 400, nil, problem(400, "无效的镜像导入方式")
		}
		archive = b
	}
	doc := object{"operation": "controller-image-import", "path": path}
	if name := text(m, "name"); name != "" {
		doc["name"] = name
	}
	if archive {
		doc["archive_only"] = true
	}
	digest, e := s.registry.Digest(r.ctx, doc)
	if e != nil {
		return 0, nil, e
	}
	q := stationtask.ImagePrepare{Action: "match-import"}
	q.Actor, q.ClientID, q.RequestID, q.InputDigest = "web", r.client, text(m, "request_id"), digest
	if m["request_id"] != nil {
		prev, e := s.registry.ImagePrepare(r.ctx, q)
		if e != nil {
			return 0, nil, e
		}
		if prev.TaskID != nil {
			out, err := s.readJob(r, *prev.TaskID)
			if lookup {
				return 200, out, err
			}
			return 202, out, err
		}
	}
	if lookup {
		return 404, nil, problem(404, "找不到与路径和请求编号匹配的镜像导入")
	}
	path = stationpath.StoragePath(path)
	if !stationpath.Physical(path) {
		return 400, nil, controllerAccessError(path)
	}
	initial, e := os.Lstat(path)
	if e != nil {
		return 400, nil, controllerAccessError(path)
	}
	if !initial.IsDir() && !initial.Mode().IsRegular() {
		return 400, nil, problem(400, "镜像文件或目录不可用")
	}
	directory := !archive && initial.IsDir()
	if !directory && (!stationimage.Archive(path) || !initial.Mode().IsRegular() || initial.Size() <= 0) {
		return 400, nil, problem(400, "请选择控制机上的普通镜像包（tar.gz、tgz、tar 或 zip）")
	}
	// An unsealed workspace can be removed before extraction or by cache
	// maintenance. Never use a file inside it as the persistent input.
	if rel, err := filepath.Rel(s.imageDir(""), path); !directory && err == nil && filepath.IsLocal(rel) {
		return 400, nil, problem(400, "请选择镜像工作区缓存目录以外的原文件")
	}
	if q.RequestID == "" && directory {
		// The synchronous directory import has no task to protect its source
		// until registration is complete. Fence it against cache eviction.
		if imagePathsOverlap(s.imageDir(""), path) {
			s.flashCache.reclaim.Lock()
			defer s.flashCache.reclaim.Unlock()
		}
		out, err := s.registerDirectory(r, nil, path, text(m, "name"), nil, false)
		return 202, out, err
	}
	if q.RequestID == "" {
		q.RequestID = "image-import-" + randomID()
	}
	q.Action = "accept-import"
	return s.submitImage(r, q, func(j *job) error {
		if started, err := j.startHostedImage(); err != nil || !started {
			return err
		}
		var output object
		var err error
		if directory {
			if err = j.prepStage("importing-image", 0, 0); err == nil {
				if current, e := os.Lstat(path); e != nil || !os.SameFile(initial, current) {
					err = problem(409, "目录已变化，请重新读取")
				} else {
					output, err = s.registerDirectory(j.r, j, path, text(m, "name"), nil, true)
				}
			}
		} else {
			output, err = j.importArchive(path, initial, archive)
		}
		return j.finishHostedImage(output, err, true)
	})
}

func (j *job) importArchive(path string, initial os.FileInfo, archiveOnly bool) (object, error) {
	if e := j.hostedImageCheck(); e != nil {
		return nil, e
	}
	bad := problem(409, "控制机镜像包已变化")
	member := stationimage.Member{Name: filepath.Base(path), Size: initial.Size(), ModifiedNS: initial.ModTime().UnixNano()}
	tree := stationimage.Tree{Root: filepath.Dir(path)}
	f, e := tree.Open(member)
	if errors.Is(e, os.ErrPermission) {
		return nil, controllerAccessError(path)
	}
	if e != nil {
		return nil, bad
	}
	defer f.Close()
	s := j.s
	row, e := s.artifacts.CreateArchive(j.ctx, member.Name, initial.Size(), j.id)
	if e != nil {
		return nil, e
	}
	id := row.ID
	defer func() {
		if row != nil && !s.registry.Lost() {
			_ = s.artifacts.Fail(context.WithoutCancel(j.ctx), id, j.id)
		}
	}()
	if e = j.bindImageOutput(id, true); e != nil {
		return nil, e
	}
	if e = j.prepStage("importing-image", 0, initial.Size()); e != nil {
		return nil, e
	}
	last := time.Now()
	ready, e := s.artifacts.FinishArchive(j.ctx, id, j.id, f, initial, func(done int64) error {
		if err := j.hostedImageCheck(); err != nil {
			return err
		}
		if done < initial.Size() && time.Since(last) < 200*time.Millisecond {
			return nil
		}
		last = time.Now()
		return j.prepStage("importing-image", done, initial.Size())
	})
	if e != nil {
		return nil, e
	}
	row = nil
	result := object{"artifact": ready, "preparation_task": nil}
	// RAM boot extracts its own inputs from the verified archive. A later
	// flash preview can still prepare the regular workspace on demand.
	if !archiveOnly {
		s.prepareAfterUpload(j.r, ready, result)
	}
	return result, nil
}

func (j *job) bindImageOutput(id string, importing bool) error {
	if !importing {
		return j.prepChange(stationtask.ImagePrepare{Event: "bind-workspace-output", ArtifactID: id})
	}
	if e := j.prepChange(stationtask.ImagePrepare{Event: "bind-import-output", ArtifactID: id}); e != nil {
		return e
	}
	_, e := j.s.artifacts.BeginImport(j.ctx, id, j.id)
	return e
}

const directoryLabelLimit = 220

// Only generated labels need fitting. The origin keeps the exact path, while
// the journal limits the complete artifact name to 255 bytes, including
// ".directory". Keep both ends and distinguish otherwise identical labels.
func imageDirectoryLabel(name string) string {
	clean := strings.Map(func(c rune) rune {
		if c < 32 || c == 127 || c == '/' || c == '\\' {
			return '_'
		}
		return c
	}, name)
	if clean == name && len(name)+len(".directory") <= 255 && utf8.RuneCountInString(name) <= directoryLabelLimit {
		return name
	}
	tag := fingerprint(name)[:8]
	marker := "…" + tag + "…"
	edge := (directoryLabelLimit - len(marker)) / 2
	if len(clean) <= 2*edge {
		return tag + "-" + clean
	}
	return strings.ToValidUTF8(clean[:edge], "") + marker + strings.ToValidUTF8(clean[len(clean)-edge:], "")
}

func (s *Station) registerDirectory(r request, j *job, path, name string, choice object, importing bool) (object, error) {
	tree, e := scanImageTree(r.ctx, path)
	if e != nil {
		return nil, e
	}
	descriptor, e := tree.Descriptor(choice)
	if errors.Is(e, stationimage.ErrCapacity) {
		return nil, problem(413, e.Error())
	}
	if e != nil {
		return nil, problem(409, e.Error())
	}
	if name == "" {
		name = imageDirectoryLabel(filepath.Base(path))
	} else {
		name = clipped(name, directoryLabelLimit)
	}
	var task *string
	id := ""
	if j != nil {
		task = &j.id
		id = j.id
	}
	serial := ""
	if r.actor != "web" {
		serial = text(r.data, "serial")
	}
	o := stationartifact.Owner{Actor: r.actor, Serial: &serial}
	store := s.artifacts
	row, e := store.Create(r.ctx, o, "upload", name+".directory", int64(len(descriptor)), task)
	if e != nil {
		return nil, e
	}
	file := row.ID
	defer func() {
		if row == nil || s.registry.Lost() {
			return
		}
		ctx := context.WithoutCancel(r.ctx)
		if j == nil {
			_, _ = store.Remove(ctx, file, o)
		} else if importing {
			_ = store.Fail(ctx, file, id)
		} else if j.prepChange(stationtask.ImagePrepare{Event: "discard-workspace-output", ArtifactID: file}) == nil {
			_ = store.RemoveFailed(ctx, file)
		}
	}()
	if j != nil {
		if e = j.bindImageOutput(file, importing); e != nil {
			return nil, e
		}
	}
	for off := 0; off < len(descriptor); off += 1 << 20 {
		if e = r.ctx.Err(); e != nil {
			return nil, e
		}
		if _, e = store.Append(r.ctx, file, o, id, int64(off), descriptor[off:min(off+1<<20, len(descriptor))]); e != nil {
			return nil, e
		}
	}
	if e = store.SetOrigin(r.ctx, file, id, descriptor); e != nil {
		return nil, e
	}
	var ready *stationartifact.Record
	hash := fingerprint(string(descriptor))
	if importing {
		ready, e = store.FinishImport(r.ctx, file, id, hash)
	} else {
		ready, e = store.Seal(r.ctx, file, o, id, hash)
	}
	if e != nil {
		return nil, e
	}
	row = nil
	raw, _ := json.Marshal(ready)
	metadata := object{}
	if e = json.Unmarshal(raw, &metadata); e != nil {
		return nil, e
	}
	metadata["directory"], metadata["directory_bytes"] = true, tree.Bytes
	out := object{"artifact": metadata, "preparation_task": nil}
	s.prepareAfterUpload(r, ready, out)
	return out, nil
}
