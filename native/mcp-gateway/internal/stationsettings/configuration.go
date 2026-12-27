package stationsettings

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
)

func str(m Object, key string) string       { s, _ := m[key].(string); return s }
func child(m Object, keys ...string) Object { return stationconfig.ObjectAt(m, keys...) }
func has(m Object, key string) bool         { _, ok := m[key]; return ok }

func hidden() Object { return Object{"$redacted": true} }
func mask(value any, key string) any {
	lower := strings.ToLower(key)
	if (strings.Contains(lower, "password") || strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "private_key")) && value != nil && value != "" && value != false {
		return hidden()
	}
	switch v := value.(type) {
	case Object:
		out := Object{}
		for k, x := range v {
			out[k] = mask(x, k)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = mask(x, "")
		}
		return out
	}
	return value
}

// A redacted value can only refer to a value at the same path in the
// revision the user edited. A missing credential is never invented.
func restore(value, old any) (any, error) {
	switch v := value.(type) {
	case Object:
		if len(v) == 1 && v["$redacted"] == true {
			if old == nil {
				return nil, invalid("隐藏字段没有现有值，请填写后再导入")
			}
			return old, nil
		}
		prior, _ := old.(Object)
		out := Object{}
		for k, x := range v {
			y, e := restore(x, prior[k])
			if e != nil {
				return nil, e
			}
			out[k] = y
		}
		return out, nil
	case []any:
		prior, _ := old.([]any)
		out := make([]any, len(v))
		for i, x := range v {
			var before any
			if i < len(prior) {
				before = prior[i]
			}
			y, e := restore(x, before)
			if e != nil {
				return nil, e
			}
			out[i] = y
		}
		return out, nil
	}
	return value, nil
}

func restartRevision(snapshot *stationconfig.Snapshot) string {
	return snapshot.RevisionWithout(live)
}

func (s *Service) snapshot(snapshot *stationconfig.Snapshot, secrets bool) Object {
	environment := s.effective(snapshot)
	env, documents := Object{}, Object{}
	definitions := []Object{}
	for _, field := range fields {
		k := field.name
		info := metadata(k)
		if s.MacPaths != nil {
			// Keep values in backups, but don't offer switches that have no effect on a Mac.
			if k == "TRUST_LOOPBACK" || k == "RESCUE_BIN" {
				info["hidden"] = true
			}
			if k == "BASE" && s.MacPaths.Managed {
				info["read_only"] = true
			}
			if k == "SOCKET" {
				info["max_bytes"] = MacSocketLimit
			}
		}
		definitions = append(definitions, info)
		env[k] = environment[k]
		if !secrets && secret[k] && environment[k] != "" {
			env[k] = hidden()
		}
	}
	for _, k := range docs {
		raw, ok := snapshot.Documents[k]
		if !ok {
			continue
		}
		if secrets {
			documents[k] = stationconfig.Clone(raw)
		} else if k == "agent_tokens" {
			masked := Object{}
			for actor := range child(snapshot.Documents, k) {
				masked[actor] = hidden()
			}
			documents[k] = masked
		} else {
			documents[k] = mask(raw, "")
		}
	}
	result := Object{"revision": snapshot.Revision, "restart_revision": restartRevision(snapshot),
		"configuration": Object{"version": json.Number("1"), "environment": env, "documents": documents},
		"fields":        definitions, "apply": "restart-required"}
	return result
}

func (s *Service) patch(before *stationconfig.Snapshot, incoming Object, policy Policy) (*stationconfig.Snapshot, error) {
	if !only(incoming, "version", "environment", "documents") || incoming["version"] != json.Number("1") && incoming["version"] != 1 {
		return nil, invalid("配置格式必须为 version 1")
	}
	for _, section := range []string{"environment", "documents"} {
		if has(incoming, section) && child(incoming, section) == nil {
			return nil, invalid("配置字段必须为对象")
		}
	}
	rawEnv := child(incoming, "environment")
	current := s.effective(before)
	if policy.RequireLogin && rawEnv["AUTH_TOKEN"] == "" {
		return nil, invalid("此工位需要管理员密码。请填写新密码或保留现有密码。")
	}
	if has(rawEnv, "PUBLIC_ORIGIN") && rawEnv["PUBLIC_ORIGIN"] != current["PUBLIC_ORIGIN"] && !policy.Private {
		return nil, &Failure{Status: 403, Message: "请从工位本机或使用主访问凭证设置工位对外地址"}
	}
	proposed := stationconfig.Clone(before.Saved)
	for name, value := range rawEnv {
		prior, known := current[name]
		if !known {
			return nil, invalid("配置包含未知字段")
		}
		restored, e := restore(value, prior)
		if e != nil {
			return nil, e
		}
		child(proposed, "environment")[name] = restored
	}
	for name, value := range child(incoming, "documents") {
		if !documentAllowed(name) {
			return nil, invalid("配置包含未知文档")
		}
		restored, e := restore(value, before.Documents[name])
		if e != nil {
			return nil, e
		}
		child(proposed, "documents")[name] = restored
	}
	if e := shape(proposed, true); e != nil {
		return nil, e
	}
	next, e := stationconfig.Proposed(proposed)
	if e != nil {
		return nil, invalid("无法读取配置文档，请检查路径、格式及大小")
	}
	if e = s.validate(next); e != nil {
		return nil, e
	}
	if has(child(incoming, "documents"), "hardware") && stationboard.ExternalProgramIsDirectory(child(next.Documents, "hardware")) {
		return nil, invalid("外置板控驱动清单的 argv[0] 指向目录，请填写可执行文件的绝对路径。macOS 应用请选择 Contents/MacOS 中的程序。")
	}
	return next, nil
}

func (s *Service) changes(before, after *stationconfig.Snapshot) []string {
	old, next := s.effective(before), s.effective(after)
	changed := []string{}
	for _, f := range fields {
		if old[f.name] != next[f.name] {
			changed = append(changed, f.name)
		}
	}
	for _, name := range docs {
		if !reflect.DeepEqual(before.Documents[name], after.Documents[name]) {
			changed = append(changed, "document:"+name)
		}
	}
	return changed
}

func diskError(e error) error {
	if errors.Is(e, stationconfig.ErrRevision) || errors.Is(e, stationowner.ErrBusy) {
		return conflict()
	}
	return invalid("配置校验或读写失败，请检查字段和配置文档")
}
func (s *Service) save(body Object, p Policy, preview bool) (Object, error) {
	rev := str(body, "revision")
	if rev == "" {
		return nil, conflict()
	}
	tx, e := stationconfig.Begin(s.path, rev)
	if e != nil {
		return nil, diskError(e)
	}
	defer tx.Close()
	next, e := s.patch(tx.Snapshot, child(body, "configuration"), p)
	if e != nil {
		return nil, e
	}
	changes := s.changes(tx.Snapshot, next)
	if !preview {
		if e = tx.Commit(next.Saved, func() error {
			check, e := stationconfig.Proposed(next.Saved)
			if e != nil || check.Revision != next.Revision {
				return stationconfig.ErrRevision
			}
			return nil
		}); e != nil {
			return nil, diskError(e)
		}
		rev = next.Revision
	}
	return Object{"ok": true, "changes": changes, "apply": "restart-required", "preview": preview, "revision": rev}, nil
}
