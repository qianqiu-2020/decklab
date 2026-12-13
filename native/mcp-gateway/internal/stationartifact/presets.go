//go:build decklab_registry_slice

package stationartifact

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"golang.org/x/text/cases"
)

type Preset struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Script    string            `json:"script"`
	Owner     string            `json:"owner,omitempty"`
	Files     map[string]string `json:"files,omitempty"`
	Artifacts []string          `json:"artifact_ids"`
	Revision  string            `json:"revision,omitempty"`
}

func (s *Store) loadLibrary() (map[string]Preset, error) {
	b, e := stationowner.ReadPrivate(filepath.Join(s.base, "fastboot-sequences.json"), 16<<20)
	if errors.Is(e, os.ErrNotExist) {
		return map[string]Preset{}, nil
	}
	var all map[string]Preset
	bad := problem(503, "Fastboot 命令库文件无效")
	if e != nil || json.Unmarshal(b, &all) != nil || all == nil {
		return nil, bad
	}
	for k, p := range all {
		if k != p.ID || !stationtask.ValidReceiptID(k) || !stationtask.ValidDigest(p.Revision) {
			return nil, bad
		}
	}
	return all, nil
}

func (s *Store) Presets(owner string) ([]Preset, error) {
	return s.workspacePresets(owner, nil)
}

// WorkspacePresets hides all sequence payloads from the flat image list.
// Only the caller's own sequence names and scripts are returned.
func (s *Store) WorkspacePresets(owner string, members map[string]bool) ([]Preset, error) {
	return s.workspacePresets(owner, members)
}
func (s *Store) workspacePresets(owner string, members map[string]bool) ([]Preset, error) {
	s.library.Lock()
	defer s.library.Unlock()
	all, e := s.loadLibrary()
	if e != nil {
		return nil, e
	}
	out := []Preset{}
	for _, p := range all {
		if members != nil {
			for _, id := range p.Artifacts {
				members[id] = true
			}
		}
		if p.Owner == owner {
			out = append(out, p)
		}
	}
	fold := cases.Fold()
	sort.Slice(out, func(i, j int) bool {
		a, b := fold.String(out[i].Name), fold.String(out[j].Name)
		if a == b {
			return out[i].ID < out[j].ID
		}
		return a < b
	})
	return out, nil
}

var stalePreset = problem(409, "命令序列已被修改或删除，请重新读取")

func (s *Store) Preset(owner, id, revision string) (Preset, error) {
	s.library.Lock()
	defer s.library.Unlock()
	all, e := s.loadLibrary()
	if e != nil {
		return Preset{}, e
	}
	p, ok := all[id]
	if !ok || p.Owner != owner || p.Revision != revision {
		return Preset{}, stalePreset
	}
	return p, nil
}

func (s *Store) EditPreset(ctx context.Context, actor string, p Preset, create, remove bool) (Preset, error) {
	s.library.Lock()
	defer s.library.Unlock()
	return s.edit(ctx, actor, p, create, remove)
}
func (s *Store) edit(ctx context.Context, actor string, p Preset, create, remove bool) (Preset, error) {
	all, e := s.loadLibrary()
	if e != nil {
		return Preset{}, e
	}
	prev, exists := all[p.ID]
	if exists == create || !create && (p.Owner != prev.Owner || p.Revision != prev.Revision) || !stationtask.ValidReceiptID(p.ID) {
		return Preset{}, stalePreset
	}
	if remove {
		if !exists {
			return Preset{}, stalePreset
		}
		delete(all, p.ID)
	} else {
		if !stationflash.SequenceName(p.Name) {
			return Preset{}, problem(400, "Fastboot 命令序列名称无效")
		}
		if create && len(all) >= 100 {
			return Preset{}, problem(409, "Fastboot 命令库已满")
		}
		if p.Files == nil {
			p.Files = prev.Files
		}
		steps, _, e := stationflash.ParseSequence(p.Script, p.Files)
		if e != nil {
			return Preset{}, problem(400, e.Error())
		}
		refs := []string{}
		for _, id := range p.Files {
			refs = append(refs, id)
		}
		for _, step := range steps {
			if step.File != "" {
				refs = append(refs, step.File)
			}
		}
		slices.Sort(refs)
		p.Name = strings.TrimSpace(p.Name)
		p.Artifacts = slices.Compact(refs)
		p.Revision = ""
		p.Revision = stationflash.CompactDigest(p)
		all[p.ID] = p
		// Hold upload locks in the same deterministic order as task admission.
		// Retention reads the atomic file without taking the library lock.
		for _, id := range p.Artifacts {
			l := s.lock(id)
			defer s.unlock(id, l)
			row, e := s.get(ctx, id, Owner{Actor: actor})
			if e != nil {
				return Preset{}, e
			}
			if row.State != "ready" && row.State != "claimed" || row.Direction != "upload" || row.Size <= 0 || row.Size > 1<<30 || !stationtask.ValidDigest(row.SHA256) {
				return Preset{}, problem(409, "请重新选取文件 "+id)
			}
		}
	}
	data, e := json.Marshal(all)
	if e != nil || len(data) > 16<<20 {
		return Preset{}, problem(413, "Fastboot 命令库过大")
	}
	if e = stationowner.ReplacePrivate(filepath.Join(s.base, "fastboot-sequences.json"), data, ctx.Err); e != nil {
		return Preset{}, problem(503, "Fastboot 命令库保存失败")
	}
	return p, nil
}
func (s *Store) CopyExample(ctx context.Context, actor, owner, serial, id string, ex stationflash.Example) (Preset, error) {
	s.library.Lock()
	defer s.library.Unlock()
	if actor != "web" && serial == "" {
		return Preset{}, problem(400, "请提供将运行此示例的板卡序列号")
	}
	if actor == "web" {
		serial = ""
	}
	o := Owner{Actor: actor, Serial: &serial}
	all, e := s.loadLibrary()
	if e != nil {
		return Preset{}, e
	}
	if len(ex.Files) != 1 {
		return Preset{}, problem(400, "invalid bundled example")
	}
	file := ex.Files[0]
	for _, p := range all {
		if p.Owner != owner || p.Name != ex.Name || p.Script != ex.Script || len(p.Files) != 1 || p.Files[file] == "" {
			continue
		}
		r, e := s.Get(ctx, p.Files[file], Owner{Actor: actor})
		if e != nil {
			return Preset{}, e
		}
		if r.SHA256 == ex.Digest && (actor == "web" || r.Serial == serial) {
			return p, nil
		}
	}
	r, e := s.Create(ctx, o, "upload", file, int64(len(ex.Data)), nil)
	if e != nil {
		return Preset{}, e
	}
	saved := false
	defer func() {
		if !saved {
			s.Remove(context.WithoutCancel(ctx), r.ID, o)
		}
	}()
	if _, e = s.Append(ctx, r.ID, o, "", 0, ex.Data); e != nil {
		return Preset{}, e
	}
	if _, e = s.Seal(ctx, r.ID, o, "", ex.Digest); e != nil {
		return Preset{}, e
	}
	p, e := s.edit(ctx, actor, Preset{ID: id, Name: ex.Name, Script: ex.Script, Owner: owner, Files: map[string]string{file: r.ID}}, true, false)
	saved = e == nil
	return p, e
}
