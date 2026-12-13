//go:build decklab_registry_slice

package stationartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"regexp"

	"decklab/mcp-gateway/internal/stationtask"
)

const ChunkLimit = 1 << 20

var checksum = regexp.MustCompile("^[0-9a-f]{64}$")

func (s *Store) Append(ctx context.Context, id string, o Owner, task string, offset int64, data []byte) (*Record, error) {
	if offset < 0 || len(data) == 0 || len(data) > ChunkLimit {
		return nil, problem(400, "invalid artifact chunk")
	}
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, o)
	if e != nil {
		return nil, e
	}
	if r.State != "receiving" && r.State != "writing" || !matches(r, task) {
		return nil, problem(409, "artifact is not writable")
	}
	count := int64(len(data))
	if offset > r.Received || count > r.Size-offset {
		return nil, problem(409, "artifact offset or size mismatch")
	}
	f, e := s.file(id+".part", r.Received, true)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	if offset < r.Received {
		saved := make([]byte, len(data))
		if _, e = f.ReadAt(saved, offset); e != nil || !bytes.Equal(data, saved) {
			return nil, problem(409, "artifact retry differs from committed bytes")
		}
		return r, nil
	}
	free, e := s.free()
	if e != nil || free-count < s.policy.MinFree {
		return nil, problem(503, "insufficient free space for artifact")
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	rollback := func() error {
		if f.Truncate(offset) != nil || f.Sync() != nil {
			return problem(503, "artifact file could not be restored")
		}
		return nil
	}
	if n, e := f.WriteAt(data, offset); e != nil || n != len(data) || f.Sync() != nil {
		if err := rollback(); err != nil {
			return nil, err
		}
		return nil, problem(503, "cannot commit staged bytes")
	}
	end := offset + count
	// Only a definitive refusal allows truncation. The next owner reconciles
	// a durable extent after an interrupted commit, without appending it twice.
	next, e := s.change(context.WithoutCancel(ctx), r, changes{Received: &end})
	var refused *stationtask.QueueFailure
	if errors.As(e, &refused) {
		if err := rollback(); err != nil {
			return nil, err
		}
	}
	return next, e
}
func (s *Store) Seal(ctx context.Context, id string, o Owner, task, expected string) (*Record, error) {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, o)
	if e != nil {
		return nil, e
	}
	return s.seal(ctx, r, task, expected)
}
func (s *Store) seal(ctx context.Context, r *Record, task, expected string) (*Record, error) {
	if expected != "" && !checksum.MatchString(expected) {
		return nil, problem(400, "invalid expected artifact checksum")
	}
	if (r.State == "ready" || r.State == "available") && matches(r, task) {
		if expected != "" && r.SHA256 != expected {
			return nil, problem(502, "artifact checksum mismatch")
		}
		return r, nil
	}
	if (r.State != "receiving" && r.State != "writing") || !matches(r, task) || r.Size != r.Received {
		return nil, problem(409, "artifact is incomplete or already claimed")
	}
	src, dst := r.ID+".part", r.ID+".bin"
	if _, e := s.root.Lstat(dst); !errors.Is(e, os.ErrNotExist) {
		return nil, problem(409, "sealed artifact path already exists")
	}
	sealing, e := s.state(ctx, r, "sealing")
	if e != nil {
		return nil, e
	}
	durable := context.WithoutCancel(ctx)
	fail := func(e error) (*Record, error) {
		if _, err := s.state(durable, sealing, "failed"); err != nil {
			return nil, err
		}
		// Never delete a destination we did not create.
		_ = s.root.Remove(src)
		return nil, e
	}
	f, e := s.file(src, r.Size, false)
	if e != nil {
		return fail(e)
	}
	h := sha256.New()
	before, statErr := f.Stat()
	n, readErr := Copy(ctx, h, f)
	after, finalErr := s.root.Lstat(src)
	closeErr := f.Close()
	if readErr != nil || closeErr != nil || statErr != nil || finalErr != nil || n != r.Size || !after.Mode().IsRegular() || !os.SameFile(after, before) || !after.ModTime().Equal(before.ModTime()) || after.Size() != r.Size {
		return fail(problem(409, "artifact file changed while sealing"))
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if expected != "" && expected != digest {
		return fail(problem(502, "artifact checksum mismatch"))
	}
	if e = ctx.Err(); e != nil {
		return fail(e)
	}
	if e = s.root.Link(src, dst); e != nil {
		return fail(problem(503, "cannot publish staged file"))
	}
	if s.root.Remove(src) != nil {
		return fail(problem(503, "cannot finalize staged file"))
	}
	f, e = s.file(dst, r.Size, false)
	if e != nil {
		return fail(e)
	}
	final, statErr := f.Stat()
	f.Close()
	if statErr != nil || !os.SameFile(before, final) {
		return fail(problem(409, "artifact file changed while sealing"))
	}
	next := "ready"
	if r.Direction == "download" {
		next = "available"
	}
	// A missing reply can mean that publication has already committed.
	return s.change(durable, sealing, changes{State: &next, SHA256: &digest})
}

func (s *Store) Claim(ctx context.Context, id string, o Owner, task string) (*Record, error) {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, o)
	if e != nil {
		return nil, e
	}
	if r.State != "ready" || r.Direction != "upload" || task == "" {
		return nil, problem(409, "artifact is not ready for use")
	}
	state := "claimed"
	return s.change(ctx, r, changes{State: &state, TaskID: &task})
}
func (s *Store) Finish(ctx context.Context, id, task string, consumed bool) error {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, Owner{Actor: "web"})
	if e != nil {
		return e
	}
	if l.readers != 0 || r.State != "claimed" || !matches(r, task) {
		return problem(409, "artifact task changed or reader is still active")
	}
	_, e = s.finish(ctx, r, consumed)
	return e
}
func (s *Store) finish(ctx context.Context, r *Record, consumed bool) (*Record, error) {
	if consumed {
		next, e := s.state(ctx, r, "consumed")
		if e != nil {
			return nil, e
		}
		return next, s.unlink(r.ID)
	}
	next, empty := "ready", ""
	return s.change(ctx, r, changes{State: &next, TaskID: &empty})
}
func (s *Store) Fail(ctx context.Context, id, task string) error {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, Owner{Actor: "web"})
	if e != nil {
		return e
	}
	if l.readers != 0 || !matches(r, task) || task == "" {
		return problem(409, "artifact task changed or reader is still active")
	}
	if _, e = s.state(ctx, r, "failed"); e != nil {
		return e
	}
	return s.unlink(id)
}
