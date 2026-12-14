//go:build decklab_registry_slice

package stationartifact

import (
	"context"
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
)

// A Fastboot preset references staged uploads directly. Be conservative if
// its backing file cannot be read, rather than invalidating a saved sequence.
func (s *Store) retained(id string) (bool, error) {
	path := filepath.Join(s.base, "fastboot-sequences.json")
	info, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return false, nil
	}
	bad := problem(503, "Fastboot 命令库文件无效")
	if e != nil || !info.Mode().IsRegular() || info.Size() > 16<<20 {
		return false, bad
	}
	data, e := os.ReadFile(path)
	var saved map[string]struct {
		Files []string `json:"artifact_ids"`
	}
	if e != nil || json.Unmarshal(data, &saved) != nil || saved == nil {
		return false, bad
	}
	for _, v := range saved {
		if slices.Contains(v.Files, id) {
			return true, nil
		}
	}
	return false, nil
}
func (s *Store) Remove(ctx context.Context, id string, o Owner) (*Record, error) {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, o)
	if e != nil {
		return nil, e
	}
	if l.readers != 0 || r.State == "claimed" || r.State == "writing" || r.State == "sealing" {
		return nil, problem(409, "artifact is owned by an active task")
	}
	if r.State == "ready" {
		keep, e := s.retained(id)
		if e != nil {
			return nil, e
		}
		if keep {
			return nil, problem(409, "此文件用于已保存的 Fastboot 命令序列")
		}
	}
	if r, e = s.state(ctx, r, "deleted"); e != nil {
		return nil, e
	}
	return r, s.unlink(id)
}

func (s *Store) maintain(ctx context.Context, id string, recovering, temporary bool, at float64) error {
	l := s.lock(id)
	defer s.unlock(id, l)
	if l.readers != 0 {
		return nil
	}
	r, e := s.get(ctx, id, Owner{Actor: "web"})
	if e != nil {
		return e
	}
	task := ""
	if r.TaskID != nil {
		status, e := s.registry.Artifact(ctx, request{Action: "task", ID: *r.TaskID})
		if e != nil {
			return e
		}
		if status.Task == nil {
			return stationtask.ErrRegistryLost
		}
		if status.Task.Protected {
			return nil
		}
		task = status.Task.State
	}
	if recovering {
		switch r.State {
		case "claimed":
			r, e = s.finish(ctx, r, task == "completed")
			if e != nil {
				return e
			}
		case "writing", "sealing":
			if _, e = s.state(ctx, r, "failed"); e != nil {
				return e
			}
			return s.unlink(id)
		case "deleted", "consumed", "failed", "expired":
			return s.unlink(id)
		}
	}
	if r.State != "ready" && r.State != "available" && r.State != "receiving" {
		return nil
	}
	if recovering {
		// The controller path may be on a removable drive. Validate the
		// private reference here and reopen the source only on explicit use.
		if r.State == "ready" {
			if ref, err := s.archive(r); err == nil && ref != nil {
				return nil
			}
		}
		suffix := ".bin"
		if r.State == "receiving" {
			suffix = ".part"
		}
		f, e := s.file(id+suffix, r.Received, false)
		if e == nil {
			return f.Close()
		}
		if _, e = s.state(ctx, r, "failed"); e != nil {
			return e
		}
		return s.unlink(id)
	}
	ttl := s.policy.ReadySeconds
	if r.State == "receiving" {
		ttl = s.policy.IdleSeconds
	}
	if !temporary && at < r.Updated+float64(ttl) || r.State == "available" && (task == "running" || task == "queued") {
		return nil
	}
	if r.State == "ready" {
		keep, e := s.retained(id)
		if e != nil || keep {
			return e
		}
	}
	if _, e = s.state(ctx, r, "expired"); e != nil {
		return e
	}
	return s.unlink(id)
}
func (s *Store) scan(ctx context.Context, mode string, at float64) error {
	after := ""
	for {
		reply, e := s.registry.Artifact(ctx, request{Action: "scan", Scan: mode, After: after})
		if e != nil {
			return e
		}
		if reply.Rows == nil {
			return stationtask.ErrRegistryLost
		}
		for _, item := range *reply.Rows {
			id := item.Artifact.ID
			if id <= after || !validID.MatchString(id) {
				return stationtask.ErrRegistryLost
			}
			after = id
			if e = s.maintain(ctx, id, mode == "recover", item.Temporary, at); e != nil {
				return e
			}
		}
		if len(*reply.Rows) < 128 {
			return nil
		}
	}
}

func (s *Store) Recover(ctx context.Context) error {
	if e := s.scan(ctx, "recover", now()); e != nil {
		return e
	}
	return s.Expire(ctx)
}
func (s *Store) Expire(ctx context.Context) error { return s.scan(ctx, "expire", now()) }

// Imports reserve an upper bound before streaming. Only their original
// runner can shrink the reservation and turn it into an ordinary upload.
func (s *Store) FinishImport(ctx context.Context, id, task, expected string) (*Record, error) {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, Owner{Actor: "web"})
	if e != nil {
		return nil, e
	}
	if r.Direction != "upload" || r.State != "writing" || !matches(r, task) || task == "" || r.Received == 0 {
		return nil, problem(409, "image download is incomplete or changed")
	}
	r, e = s.change(ctx, r, changes{Size: &r.Received})
	if e != nil {
		return nil, e
	}
	r, e = s.seal(ctx, r, task, expected)
	if e != nil {
		return nil, e
	}
	empty := ""
	return s.change(ctx, r, changes{TaskID: &empty})
}

func (s *Store) BeginImport(ctx context.Context, id, task string) (*Record, error) {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, Owner{Actor: "web"})
	if e != nil {
		return nil, e
	}
	if r.Direction != "upload" || r.State != "receiving" || !matches(r, task) || task == "" {
		return nil, problem(409, "invalid image download")
	}
	return s.state(ctx, r, "writing")
}
