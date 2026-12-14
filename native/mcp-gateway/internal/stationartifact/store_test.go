//go:build decklab_registry_slice

package stationartifact

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationtask"
)

type faultJournal struct {
	Registry
	fail string
}

func (f *faultJournal) Artifact(c context.Context, q request) (stationtask.ArtifactReply, error) {
	if q.Action == "change" && f.fail == "refuse" {
		return stationtask.ArtifactReply{}, problem(409, "refused")
	}
	if q.Action == "change" && f.fail == "lost-before" {
		return stationtask.ArtifactReply{}, stationtask.ErrRegistryLost
	}
	v, e := f.Registry.Artifact(c, q)
	if q.Action == "change" && (f.fail == "lost-after" || f.fail == "lost-seal" && v.Artifact != nil && v.Artifact.State == "ready") {
		return stationtask.ArtifactReply{}, stationtask.ErrRegistryLost
	}
	return v, e
}
func fixture(t *testing.T) (*Store, *faultJournal, Owner) {
	base := t.TempDir()
	db, e := stationdb.OpenRegistry(t.Context(), filepath.Join(base, "registry.sqlite3"), stationdb.AuditPolicy{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	raw, e := stationtask.ConnectLocal(t.Context(), db.DB, base, false, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { raw.Close() })
	reg := &faultJournal{Registry: raw}
	s, e := Open(base, reg, Defaults(), func(string) (uint64, uint64, bool) { return 1 << 36, 1 << 35, true })
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	serial := "BOARD-1"
	return s, reg, Owner{Actor: "web", Serial: &serial}
}
func (s *Store) upload(t *testing.T, o Owner, data []byte) string {
	t.Helper()
	row, e := s.Create(t.Context(), o, "upload", "sample.dat", int64(len(data)), nil)
	if e != nil {
		t.Fatal(e)
	}
	return row.ID
}
func TestArtifactIndeterminateCommit(t *testing.T) {
	for _, mode := range []string{"refuse", "lost-before", "lost-after", "lost-seal"} {
		t.Run(mode, func(t *testing.T) {
			s, reg, o := fixture(t)
			data := []byte{0, 1, 0xff, 0x1a}
			id := s.upload(t, o, data)
			reg.fail = mode
			_, e := s.Append(t.Context(), id, o, "", 0, data)
			if mode == "lost-seal" {
				if e != nil {
					t.Fatal(e)
				}
				_, e = s.Seal(t.Context(), id, o, "", "")
			}
			if e == nil {
				t.Fatal("missing commit error")
			}
			reg.fail = ""
			if e = s.Recover(t.Context()); e != nil {
				t.Fatal(e)
			}
			row, e := s.Get(t.Context(), id, o)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "lost-before" {
				if row.State != "failed" {
					t.Fatal("accepted uncommitted data")
				}
				return
			}
			if mode == "lost-seal" {
				if row.State != "ready" {
					t.Fatal("lost published data")
				}
				return
			}
			if (mode == "refuse") != (row.Received == 0) {
				t.Fatal("incorrect byte count")
			}
			if _, e = s.Append(t.Context(), id, o, "", 0, data); e != nil {
				t.Fatal(e)
			}
			row, e = s.Seal(t.Context(), id, o, "", "")
			if e != nil || row.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
				t.Fatal("staged bytes changed", e)
			}
		})
	}
}
func TestArtifactConcurrentRangeAndDeletion(t *testing.T) {
	s, _, o := fixture(t)
	data := []byte("test")
	id := s.upload(t, o, data)
	ctx := t.Context()
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if _, e := s.Append(ctx, id, o, "", 0, data); e != nil {
				t.Error(e)
			}
		})
	}
	group.Wait()
	if _, e := s.Append(ctx, id, o, "", 0, []byte("test!")); e == nil {
		t.Fatal("oversize")
	}
	if _, e := s.Append(ctx, id, o, "", 0, []byte("no")); e == nil {
		t.Fatal("mismatched replay")
	}
	sealed, e := s.Seal(ctx, id, o, "", "")
	if e != nil {
		t.Fatal(e)
	}
	_, reader, e := s.Read(ctx, id, o, "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Remove(ctx, id, o); e == nil {
		t.Fatal("deleted active download")
	}
	if e = s.scan(ctx, "expire", sealed.Updated+9*86400); e != nil {
		t.Fatal(e)
	}
	if item, e := s.Get(ctx, id, o); e != nil || item.State != "ready" {
		t.Fatal("expired during use", e)
	}
	reader.Close()
	reader.Close()
	presets := filepath.Join(s.base, "fastboot-sequences.json")
	if e = os.WriteFile(presets, []byte(fmt.Sprintf("{\"sample\":{\"artifact_ids\":[%q]}}", id)), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Remove(ctx, id, o); e == nil {
		t.Fatal("removed preset source")
	}
	if e = s.scan(ctx, "expire", sealed.Updated+9*86400); e != nil {
		t.Fatal(e)
	}
	if item, e := s.Get(ctx, id, o); e != nil || item.State != "ready" {
		t.Fatal("expired preset source", e)
	}
	os.Remove(presets)
	if e = s.scan(ctx, "expire", sealed.Updated+9*86400); e != nil {
		t.Fatal(e)
	}
	if item, e := s.Get(ctx, id, o); e != nil || item.State != "expired" {
		t.Fatal("missing expiry", e)
	}
	if _, e = os.Stat(filepath.Join(s.root.Name(), id+".bin")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("data leak")
	}
	if len(s.locks) != 0 {
		t.Fatal("leaked file lock")
	}
}
func TestArtifactHardLinkAndScope(t *testing.T) {
	s, _, o := fixture(t)
	ctx := t.Context()
	raw := []byte("file")
	id := s.upload(t, o, raw)
	if _, e := s.Get(ctx, id, Owner{Actor: "shared-agent/0123456789abcdef"}); e == nil {
		t.Fatal("scope")
	}
	other := "BOARD-2"
	if _, e := s.Get(ctx, id, Owner{Actor: "web", Serial: &other}); e == nil {
		t.Fatal("cross-board")
	}
	part := filepath.Join(s.root.Name(), id+".part")
	another := filepath.Join(s.root.Name(), "unrelated")
	if e := os.Link(part, another); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Append(ctx, id, o, "", 0, raw); e == nil {
		t.Fatal("wrote hardlink")
	}
	os.Remove(another)
	if _, e := s.Append(ctx, id, o, "", 0, raw); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Seal(ctx, id, o, "", fmt.Sprintf("%064d", 1)); e == nil {
		t.Fatal("checksum mismatch")
	}
	if r, e := s.Get(ctx, id, o); e != nil || r.State != "failed" {
		t.Fatal(e)
	}
	s.policy.MaxFiles = 1
	id = s.upload(t, o, raw)
	if _, e := s.Create(ctx, o, "upload", "other", 1, nil); e == nil {
		t.Fatal("ignored quota")
	}
	if _, e := s.Remove(ctx, id, o); e != nil {
		t.Fatal(e)
	}
	s.policy.MinFree = 1 << 40
	if _, e := s.Create(ctx, o, "upload", "other", 1, nil); e == nil {
		t.Fatal("ignored reserve")
	}
}
