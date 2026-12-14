//go:build decklab_registry_slice

// Package stationartifact owns the bytes of files staged for transfers, jobs
// and firmware. The existing task journal owns all metadata and reservations.
package stationartifact

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
)

type Policy struct {
	MaxFiles, MaxFile, MaxTotal, MinFree int64
	IdleSeconds, ReadySeconds            int64
}

func Defaults() Policy { return Policy{128, 8 << 30, 32 << 30, 256 << 20, 3600, 7 * 86400} }
func (p Policy) valid() bool {
	return p.MaxFiles > 0 && p.MaxFile > 0 && p.MaxTotal >= p.MaxFile && p.MinFree >= 0 && p.IdleSeconds > 0 && p.ReadySeconds > 0
}
func Environment(lookup func(string) (string, bool)) (Policy, error) {
	p := Defaults()
	for _, v := range []struct {
		key   string
		value *int64
	}{
		{"MAX_FILES", &p.MaxFiles}, {"MAX_FILE_BYTES", &p.MaxFile}, {"MAX_TOTAL_BYTES", &p.MaxTotal}, {"MIN_FREE_BYTES", &p.MinFree}, {"IDLE_SECONDS", &p.IdleSeconds}, {"RETENTION_SECONDS", &p.ReadySeconds},
	} {
		name := "DECKLAB_TRANSFER_" + v.key
		if raw, ok := lookup(name); ok {
			n, e := strconv.ParseUint(raw, 10, 63)
			if e != nil {
				return Policy{}, errors.New("invalid setting: " + name)
			}
			*v.value = int64(n)
		}
	}
	if !p.valid() {
		return Policy{}, errors.New("invalid artifact limits")
	}
	return p, nil
}

type Record = stationtask.Artifact
type request = stationtask.ArtifactRequest
type changes = stationtask.ArtifactChange
type Registry interface {
	Artifact(context.Context, request) (stationtask.ArtifactReply, error)
}

type Owner struct {
	Actor  string
	Serial *string
}
type Store struct {
	library  sync.Mutex
	root     *os.Root
	base     string
	registry Registry
	policy   Policy
	disk     func(string) (uint64, uint64, bool)
	mu       sync.Mutex
	locks    map[string]*entry
}

type entry struct {
	sync.Mutex
	users, readers int
}

func Open(base string, db Registry, p Policy, disk func(string) (uint64, uint64, bool)) (*Store, error) {
	if p == (Policy{}) {
		p = Defaults()
	}
	if !p.valid() || db == nil || disk == nil {
		return nil, errors.New("invalid artifact store")
	}
	path := filepath.Join(base, "transfers")
	if e := os.MkdirAll(path, 0770); e != nil {
		return nil, e
	}
	fi, e := os.Lstat(path)
	if e != nil || !fi.IsDir() {
		return nil, errors.New("artifact directory is not a regular directory")
	}
	root, e := os.OpenRoot(path)
	if e != nil {
		return nil, e
	}
	return &Store{base: base, root: root, registry: db, policy: p, disk: disk, locks: make(map[string]*entry)}, nil
}
func (s *Store) Close() error { return s.root.Close() }

// Cached checks the file itself before an image-cache hit is advertised.
// A sealed file can be held by a preparation worker during this check.
func (s *Store) Cached(id string, size int64) bool {
	if !validID.MatchString(id) || size < 1 {
		return false
	}
	f, e := s.file(id+".bin", size, false)
	if e != nil {
		return false
	}
	return f.Close() == nil
}

func (s *Store) Limits() Policy { return s.policy }

func (s *Store) lock(id string) *entry {
	s.mu.Lock()
	l := s.locks[id]
	if l == nil {
		l = &entry{}
		s.locks[id] = l
	}
	l.users++
	s.mu.Unlock()
	l.Lock()
	return l
}
func (s *Store) unlock(id string, l *entry) {
	s.mu.Lock()
	l.users--
	if l.users == 0 && l.readers == 0 {
		delete(s.locks, id)
	}
	s.mu.Unlock()
	l.Unlock()
}

func problem(code int, msg string) error { return &stationtask.QueueFailure{Status: code, Detail: msg} }
func now() float64                       { return float64(time.Now().UnixNano()) / 1e9 }
func (s *Store) free() (int64, error) {
	_, n, ok := s.disk(s.root.Name())
	if !ok {
		return 0, problem(503, "artifact storage unavailable")
	}
	return int64(min(n, math.MaxInt64)), nil
}

var validID = regexp.MustCompile("^[0-9a-f]{24}$")

func (s *Store) row(ctx context.Context, q request) (*Record, error) {
	if !validID.MatchString(q.ID) {
		return nil, problem(404, "artifact not found")
	}
	res, e := s.registry.Artifact(ctx, q)
	if e != nil {
		return nil, e
	}
	if res.Artifact == nil || res.Artifact.ID != q.ID {
		return nil, stationtask.ErrRegistryLost
	}
	return res.Artifact, nil
}
func (s *Store) get(ctx context.Context, id string, o Owner) (*Record, error) {
	return s.row(ctx, request{Action: "read", ID: id, Actor: o.Actor, Serial: o.Serial})
}
func (s *Store) Get(ctx context.Context, id string, o Owner) (*Record, error) {
	l := s.lock(id)
	defer s.unlock(id, l)
	return s.get(ctx, id, o)
}

func (s *Store) change(ctx context.Context, r *Record, c changes) (*Record, error) {
	stamp := now()
	c.Updated = &stamp
	v := &stationtask.ArtifactVersion{Serial: r.Serial, Size: r.Size, Received: r.Received, State: r.State, TaskID: r.TaskID, Updated: r.Updated}
	return s.row(ctx, request{Action: "change", ID: r.ID, Expected: v, Change: &c})
}
func (s *Store) state(ctx context.Context, r *Record, value string) (*Record, error) {
	return s.change(ctx, r, changes{State: &value})
}

func (s *Store) Create(ctx context.Context, o Owner, direction, name string, size int64, task *string) (*Record, error) {
	return s.create(ctx, o, direction, name, size, task, 0660, false)
}

// CreatePrivate protects hardware readbacks from the first byte onward.
func (s *Store) CreatePrivate(ctx context.Context, o Owner, name string, size int64, task string) (*Record, error) {
	return s.create(ctx, o, "download", name, size, &task, 0600, false)
}

func (s *Store) create(ctx context.Context, o Owner, direction, name string, size int64, task *string, mode os.FileMode, localArchive bool) (*Record, error) {
	free, e := s.free()
	if e != nil {
		return nil, e
	}
	var nonce [12]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	l := s.lock(id)
	defer s.unlock(id, l)
	p := s.policy
	r, e := s.row(ctx, request{Action: "reserve", ID: id, Actor: o.Actor, Serial: o.Serial, Reserve: &stationtask.Reservation{
		Direction: direction, Name: name, Size: size, TaskID: task, LocalArchive: localArchive,
		MaxFile: p.MaxFile, MaxFiles: p.MaxFiles, MaxTotal: p.MaxTotal, MinFree: p.MinFree, Free: free,
	}})
	if e != nil || localArchive {
		return r, e
	}
	f, e := s.root.OpenFile(id+".part", os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
	if e == nil {
		e = f.Close()
	}
	if e != nil {
		if _, mark := s.state(context.WithoutCancel(ctx), r, "failed"); mark != nil {
			return nil, mark
		}
		return nil, problem(503, "artifact storage unavailable")
	}
	return r, nil
}

// Files are selected solely by a journal-issued ID. Refuse even links within
// the transfer directory, and validate the opened object again before use.
func (s *Store) file(name string, size int64, write bool) (*os.File, error) {
	bad := problem(409, "artifact file changed")
	before, e := s.root.Lstat(name)
	if e != nil || !before.Mode().IsRegular() || before.Size() != size {
		return nil, bad
	}
	flags := os.O_RDONLY
	if write {
		flags = os.O_RDWR
	}
	f, e := s.root.OpenFile(name, flags|extraFlags, 0)
	if e != nil {
		return nil, bad
	}
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() != size || !os.SameFile(before, info) || !privateFile(f, info) {
		f.Close()
		return nil, bad
	}
	return f, nil
}
func matches(r *Record, task string) bool {
	return r.TaskID == nil && task == "" || r.TaskID != nil && *r.TaskID == task
}
func (s *Store) unlink(id string) error {
	if !validID.MatchString(id) {
		return problem(400, "invalid artifact")
	}
	for _, ext := range []string{".part", ".bin", ".directory.json", ".archive.json"} {
		name := id + ext
		fi, e := s.root.Lstat(name)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil || fi.IsDir() || s.root.Remove(name) != nil {
			return problem(503, "cannot remove staged file")
		}
	}
	return nil
}

type Reader struct {
	*os.File
	release      func()
	checkArchive func() error
	closeOnce    sync.Once
	err          error
}

func (r *Reader) Close() error {
	r.closeOnce.Do(func() { r.err = r.File.Close(); r.release() })
	return r.err
}
func (s *Store) Read(ctx context.Context, id string, o Owner, task string) (*Record, *Reader, error) {
	return s.read(ctx, id, o, task, false)
}
func (s *Store) read(ctx context.Context, id string, o Owner, task string, allowArchive bool) (*Record, *Reader, error) {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, o)
	if e != nil {
		return nil, nil, e
	}
	if r.State != "available" && r.State != "ready" && (r.State != "claimed" || task == "" || !matches(r, task)) {
		return nil, nil, problem(409, "artifact is unavailable")
	}
	var ref *archiveRef
	if allowArchive {
		ref, e = s.archive(r)
		if e != nil {
			return nil, nil, e
		}
	}
	reader := &Reader{}
	if ref == nil {
		reader.File, e = s.file(id+".bin", r.Size, false)
	} else {
		reader.File, e = ref.open(r)
		reader.checkArchive = func() error { return ref.check(reader.File, r.Size) }
	}
	if e != nil {
		return nil, nil, e
	}
	l.readers++
	reader.release = func() {
		l := s.lock(id)
		l.readers--
		s.unlock(id, l)
	}
	return r, reader, nil
}

// Copy never reads ahead of a cancelled transfer.
func Copy(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 1<<20)
	var total int64
	for {
		if e := ctx.Err(); e != nil {
			return total, e
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			wrote, e := dst.Write(buf[:n])
			total += int64(wrote)
			if e != nil {
				return total, e
			}
			if wrote != n {
				return total, io.ErrShortWrite
			}
		}
		if readErr == io.EOF {
			return total, ctx.Err()
		}
		if readErr != nil {
			return total, readErr
		}
	}
}
