//go:build decklab_registry_slice

package stationartifact

import (
	"context"
	"errors"
	"io"
	"os"
)

// Only a controller import or an edit can attach a directory origin. A plain
// upload with the same extension has no authority to select local paths.
func (s *Store) SetOrigin(ctx context.Context, id, task string, descriptor []byte) error {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, Owner{Actor: "web"})
	if e != nil {
		return e
	}
	if !matches(r, task) || r.State != "receiving" && r.State != "writing" || len(descriptor) == 0 || len(descriptor) > 8<<20 || int64(len(descriptor)) != r.Size || r.Received != r.Size {
		return problem(409, "invalid directory source record")
	}
	return s.writeOrigin(id+".directory.json", descriptor)
}

func (s *Store) writeOrigin(name string, descriptor []byte) error {
	f, e := s.root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL|extraFlags, 0600)
	if e != nil {
		return problem(409, "image source record already exists")
	}
	if _, e = f.Write(descriptor); e == nil {
		e = f.Sync()
	}
	if err := f.Close(); e == nil {
		e = err
	}
	if e != nil {
		_ = s.root.Remove(name)
		return problem(503, "cannot save image source descriptor")
	}
	return nil
}
func (s *Store) Origin(id string) ([]byte, error) {
	if !validID.MatchString(id) {
		return nil, problem(400, "invalid image")
	}
	l := s.lock(id)
	defer s.unlock(id, l)
	return s.readOrigin(id+".directory.json", 8<<20)
}
func (s *Store) readOrigin(name string, limit int64) ([]byte, error) {
	fi, e := s.root.Lstat(name)
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	bad := problem(409, "镜像来源记录无效")
	if e != nil || fi.Size() < 1 || fi.Size() > limit {
		return nil, bad
	}
	f, e := s.file(name, fi.Size(), false)
	if e != nil {
		return nil, bad
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, fi.Size()+1))
	if e != nil || int64(len(b)) != fi.Size() {
		return nil, bad
	}
	return b, nil
}
func (s *Store) RemoveFailed(ctx context.Context, id string) error {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, Owner{Actor: "web"})
	if e != nil {
		return e
	}
	if r.State != "failed" || l.readers != 0 {
		return problem(409, "artifact state changed")
	}
	return s.unlink(id)
}
