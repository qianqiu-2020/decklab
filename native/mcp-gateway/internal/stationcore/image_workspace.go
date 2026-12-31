//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationtask"
)

type imageWorkspace struct {
	owner    stationartifact.Owner
	row      *stationartifact.Record
	files    *stationimage.Tree
	editable bool
}

func (s *Station) locateImage(ctx context.Context, o stationartifact.Owner, id string) (imageWorkspace, error) {
	var w imageWorkspace
	row, e := s.artifacts.Get(ctx, id, o)
	if e != nil {
		return w, e
	}
	if row.Direction != "upload" || row.State != "ready" && row.State != "claimed" || !stationtask.ValidDigest(row.SHA256) {
		return w, problem(409, "请先上传并准备镜像")
	}
	w.owner, w.row = o, row
	origin, e := s.imageOrigin(row)
	if e != nil {
		return w, e
	}
	var path string
	if origin != nil {
		path, w.editable = origin.Root, true
	} else {
		dir := s.imageDir(row.SHA256)
		stale := problem(409, "镜像尚未准备或准备记录已变化")
		if !stationflash.OwnedWorkspace(s.flashRoot(), dir) {
			return w, stale
		}
		doc, e := stationflash.ReadReceipt(dir, "prepared-"+row.SHA256+".json", 16<<20)
		if e != nil || doc["artifact_sha256"] != row.SHA256 {
			return w, stale
		}
		path = text(doc, "root_path")
		rel, e := filepath.Rel(dir, path)
		if e != nil || !filepath.IsLocal(rel) || !stationpath.Physical(path) {
			return w, stale
		}
	}
	w.files, e = scanImageTree(ctx, path)
	return w, e
}
func (s *Station) imageWorkspace(r request) (int, object, error) {
	m := r.data
	for k := range m {
		switch k {
		case "action", "id", "directory", "name", "size", "path", "text", "replacement_id", "table_id", "table", "revision", "actor", "client_id", "request_id", "lookup_only", "archive_only", "serial":
		default:
			return 400, nil, problem(400, "invalid image workspace request")
		}
	}
	action := "list"
	if v, ok := m["action"]; ok {
		action, _ = v.(string)
	}
	scoped := r.actor != "web"
	serial := ""
	if scoped {
		serial = text(m, "serial")
	}
	if r.connection != "" || scoped && (!r.boardMaintainer() || r.maintainLabel && serial == "" || !slices.Contains([]string{"list", "read", "stage", "save", "replace", "fork", "select-table"}, action)) || !scoped && !r.owner && !(r.flashMaintainer && action == "stage") {
		return 403, nil, problem(403, "镜像工作目录需要工位管理员或板卡维护授权")
	}
	id, requestID := text(m, "id"), text(m, "request_id")
	o := stationartifact.Owner{Actor: r.actor}
	if scoped {
		// An all-device grant must keep the artifact's original board scope,
		// including staged replacements, edits and request reconciliation.
		if r.maintainerScope == "all" && action == "stage" && id == "" {
			return 400, nil, problem(400, "暂存替换文件需要原镜像的 artifact_id")
		}
		if r.maintainerScope == "all" && id != "" {
			source, err := s.artifacts.Get(r.ctx, id, o)
			if err != nil {
				return 0, nil, err
			}
			if serial != "" && serial != source.Serial {
				return 403, nil, problem(403, "板号与原镜像的授权范围不符")
			}
			serial = source.Serial
		}
		o.Serial = &serial
	}
	if _, ok := m["archive_only"]; ok && action != "import-status" {
		return 400, nil, problem(400, "archive_only applies to import-status")
	}
	if v, ok := m["text"]; ok {
		if _, ok := v.(string); !ok {
			return 400, nil, problem(400, "无效的文本文件内容")
		}
	}
	revision := text(m, "revision")
	if scoped && revision == "" && (action == "read" || action == "save" || action == "fork" || action == "replace") {
		return 409, nil, problem(409, "请先刷新镜像工作目录，取得当前版本")
	}
	edit := slices.Contains([]string{"save", "replace", "fork", "select-table"}, action)
	lookup, ok := m["lookup_only"].(bool)
	if _, given := m["lookup_only"]; given && (!ok || lookup && (!edit || requestID == "")) {
		return 400, nil, problem(400, "invalid image workspace lookup")
	}
	q := stationtask.ImagePrepare{Action: "match-workspace", ArtifactID: id}
	if edit {
		doc := maps.Clone(m)
		delete(doc, "lookup_only")
		delete(doc, "text")
		doc["text_sha256"] = fingerprint(text(m, "text"))
		digest, e := s.registry.Digest(r.ctx, doc)
		if e != nil {
			return 0, nil, e
		}
		q.Actor, q.ClientID, q.Serial, q.InputDigest, q.RequestID = r.actor, r.client, serial, digest, requestID
		if requestID != "" {
			prior, e := s.registry.ImagePrepare(r.ctx, q)
			if e != nil {
				return 0, nil, e
			}
			if prior.TaskID != nil {
				result, e := s.readJob(r, *prior.TaskID)
				if lookup {
					return 200, result, e
				}
				return 202, result, e
			}
		} else if m["request_id"] != nil {
			return 400, nil, problem(400, "invalid request ID")
		} else {
			q.RequestID = "image-workspace-" + randomID()
		}
		if lookup {
			return 404, nil, problem(404, "找不到与镜像编辑参数和请求编号匹配的任务")
		}
	}
	switch action {
	case "usage", "clear-cache":
		return s.imageStorage(r, action)
	case "directories":
		path := text(m, "directory")
		if path == "" {
			path = s.config.Base
		}
		if !absolutePath(path) {
			return 400, nil, problem(400, controllerAbsolutePath)
		}
		result, e := stationimage.Browse(r.ctx, filepath.Clean(path))
		if e != nil {
			return 400, nil, controllerAccessError(filepath.Clean(path))
		}
		return 200, result, nil
	case "stage":
		size, e := intField(m, "size", -1, 0, 1<<62)
		if e != nil || size < 0 {
			return 413, nil, problem(413, "invalid artifact size")
		}
		o.Serial = &serial
		row, e := s.artifacts.Create(r.ctx, o, "upload", text(m, "name"), size, nil)
		return 200, object{"artifact": row}, e
	case "import", "import-status", "import-archive":
		return s.importImage(r, action)
	case "list", "read", "save", "fork", "replace", "select-table":
	default:
		return 400, nil, problem(400, "invalid image workspace action")
	}
	w, e := s.locateImage(r.ctx, o, id)
	if e != nil {
		return 0, nil, e
	}
	tree := w.files
	if action == "list" {
		path := tree.Root
		if scoped {
			path = ""
		}
		return 200, object{"files": tree.Files, "directory": path, "revision": tree.Revision, "editable": w.editable && !scoped}, nil
	}
	if revision != "" && revision != tree.Revision {
		return 409, nil, problem(409, "目录已变化，请刷新文件列表后重试")
	}
	x := imageEdit{w: w, action: action}
	if action != "fork" {
		path := text(m, "path")
		x.member, e = tree.Select(path)
		if e != nil {
			return 409, nil, problem(409, "镜像文件不存在或已变化")
		}
	}
	switch action {
	case "read":
		data, e := tree.ReadText(x.member)
		if errors.Is(e, stationimage.ErrCapacity) {
			return 413, nil, problem(413, "文件过大，请下载或通过控制机检查")
		}
		if errors.Is(e, stationimage.ErrNotText) {
			return 415, nil, problem(415, stationimage.ErrNotText.Error())
		}
		if e != nil {
			return 409, nil, problem(409, "镜像文件不存在或已变化")
		}
		return 200, object{"text": data}, nil
	case "save":
		var valid bool
		x.content, valid = m["text"].(string)
		if !valid || len(x.content) > 1<<20 {
			return 413, nil, problem(413, "无效的文本文件内容")
		}
		if strings.HasSuffix(x.member.Name, ".json") && !json.Valid([]byte(x.content)) {
			return 400, nil, problem(400, "无效的 JSON 文件内容")
		}
	case "replace":
		replacement, e := s.artifacts.Get(r.ctx, text(m, "replacement_id"), o)
		if e != nil {
			return 0, nil, e
		}
		if replacement.State != "ready" || replacement.Direction != "upload" || !stationtask.ValidDigest(replacement.SHA256) {
			return 409, nil, problem(409, "替换文件尚未上传完成")
		}
		x.replacement = replacement
	case "select-table":
		if e = s.selectTable(r, &x); e != nil {
			return 0, nil, e
		}
	}
	prior, e := s.latestPreparation(r, id)
	if e != nil {
		return 0, nil, e
	}
	if prior != nil && (prior.State == "queued" || prior.State == "running" || pendingRecovery(prior)) {
		return 423, nil, problem(423, "镜像正在准备或等待恢复，请先完成原任务")
	}
	q.Action = "accept-workspace"
	return s.submitImage(r, q, x.run)
}

var tableName = regexp.MustCompile("^partition_[a-zA-Z0-9_-]+\\.json$")

func (s *Station) selectTable(r request, x *imageEdit) error {
	id, name, dest := text(r.data, "table_id"), text(r.data, "table"), x.member.Name
	format := map[string]string{"partition_universal.json": "gpt", "partition_nor.json": "mtd"}[dest]
	if format == "" || !tableName.MatchString(name) || strings.EqualFold(name, "partition_flash.json") {
		return problem(400, "请选择 NOR 或系统盘的分区表")
	}
	source, e := s.locateImage(r.ctx, x.w.owner, id)
	if e != nil {
		return e
	}
	type selection struct {
		table, choice object
		family        []string
	}
	selectFrom := func(id, key string) (selection, error) {
		var sel selection
		task, e := s.latestPreparation(r, id)
		if e != nil {
			return sel, e
		}
		var result object
		if task == nil || task.State != "completed" || json.Unmarshal(task.Result, &result) != nil {
			return sel, problem(409, "请先完成镜像准备")
		}
		prep := child(result, "preparation")
		sel.choice = child(prep, "table_choice")
		families, _ := prep["chip_families"].([]any)
		for _, v := range families {
			if name, ok := v.(string); ok {
				sel.family = append(sel.family, name)
			}
		}
		tables, _ := prep["catalogue"].([]any)
		for _, item := range tables {
			t, _ := item.(object)
			if t["name"] == key && t["format"] == format {
				sel.table = t
				break
			}
		}
		return sel, nil
	}
	from, e := selectFrom(id, name)
	if e != nil {
		return e
	}
	to, e := selectFrom(x.w.row.ID, dest)
	if e != nil {
		return e
	}
	if len(from.family) > 0 && len(to.family) > 0 && !slices.ContainsFunc(from.family, func(chip string) bool { return slices.Contains(to.family, chip) }) {
		return problem(409, "分区表与目标镜像芯片不匹配")
	}
	if !stationtask.ValidDigest(text(from.table, "sha256")) || to.table["selected"] != true {
		return problem(409, "所选分区表不适用于此刷机配置")
	}
	m, e := source.files.Select(name)
	if e != nil {
		return problem(409, "无效的镜像配置文件")
	}
	data, e := source.files.ReadText(m)
	if e != nil || fingerprint(data) != from.table["sha256"] {
		return problem(409, "分区表或刷机配置已变化，请重新准备镜像")
	}
	parts, _ := from.table["partitions"].([]any)
	for _, raw := range parts {
		part, _ := raw.(object)
		if path := text(part, "payload"); path != "" {
			if _, e = x.w.files.Select(path); e != nil {
				return problem(409, "镜像文件不存在或已变化")
			}
		}
	}
	original := text(to.choice, "original_id")
	if original == "" {
		original = x.w.row.ID
	}
	x.content, x.choice = data, object{"name": name, "destination": dest, "original_id": original}
	return nil
}
