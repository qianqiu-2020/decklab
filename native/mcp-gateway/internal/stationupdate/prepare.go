package stationupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Only release metadata from the current channel selects a cached blob. Never
// execute a file in the cache or use a receipt as authority to install it.
const blobPrefix = "package-v1-"

func copyPackage(src, dst string, item artifact) error {
	if item.Size <= 0 || item.Size > 512<<20 || !digestPattern.MatchString(item.SHA256) {
		return errVersion
	}
	if err := trusted(src, false, os.Getuid()); err != nil {
		return err
	}
	input, err := os.Open(src)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(output, h), io.LimitReader(input, item.Size+1))
	if err == nil && (n != item.Size || hex.EncodeToString(h.Sum(nil)) != item.SHA256) {
		err = errVersion
	}
	if err == nil {
		err = output.Sync()
	}
	if closeErr := output.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

func (s *Service) downloadPackage(ctx context.Context, dir string, p packages, item artifact, reuse bool) (string, error) {
	if !reuse || s.cache == "" || !digestPattern.MatchString(item.SHA256) || trusted(s.cache, true, os.Getuid()) != nil {
		return p.download(ctx, dir, item)
	}
	if !validPackageName(item.Name) {
		return "", errVersion
	}
	path := filepath.Join(dir, item.Name)
	err := copyPackage(filepath.Join(s.cache, blobPrefix+item.SHA256), path, item)
	if errors.Is(err, os.ErrNotExist) {
		return p.download(ctx, dir, item)
	}
	return path, err
}

func (s *Service) savePrepared(dir string, items []artifact) error {
	if !filepath.IsAbs(s.cache) {
		return errUnavailable
	}
	if err := os.Mkdir(s.cache, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := trusted(s.cache, true, os.Getuid()); err != nil {
		return err
	}
	// Publish only complete blobs. An interruption during copying must not
	// leave a truncated file under a trusted release's digest.
	tmp, err := os.MkdirTemp(s.cache, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	keep := make(map[string]bool)
	var added []string
	defer func() {
		for _, hash := range added {
			s.removePrepared(hash)
		}
	}()
	for _, item := range items {
		if !validPackageName(item.Name) || !digestPattern.MatchString(item.SHA256) {
			return errVersion
		}
		dst := filepath.Join(s.cache, blobPrefix+item.SHA256)
		if trusted(dst, false, os.Getuid()) == nil {
			if hash, e := fileHash(dst, item.Size); e == nil && hash == item.SHA256 {
				keep[item.SHA256] = true
				continue
			}
			return errVersion
		}
		path := filepath.Join(tmp, item.Name)
		if err := copyPackage(filepath.Join(dir, item.Name), path, item); err != nil {
			return err
		}
		err := os.Link(path, dst)
		_ = os.Remove(path)
		if err != nil {
			return err
		}
		added = append(added, item.SHA256)
		keep[item.SHA256] = true
	}
	added = nil
	s.prunePrepared(keep)
	return nil
}

// Retire only verified update blobs. Never remove a directory tree, changed
// file, symlink, manually downloaded installer or rollback package.
func (s *Service) prunePrepared(keep map[string]bool) {
	if s.cache == "" || trusted(s.cache, true, os.Getuid()) != nil {
		return
	}
	files, err := os.ReadDir(s.cache)
	if err != nil {
		return
	}
	for _, file := range files {
		hash, ok := strings.CutPrefix(file.Name(), blobPrefix)
		if !ok || !digestPattern.MatchString(hash) || keep[hash] {
			continue
		}
		s.removePrepared(hash)
	}
}

func (s *Service) removePrepared(hash string) {
	if s.cache == "" || !digestPattern.MatchString(hash) || trusted(s.cache, true, os.Getuid()) != nil {
		return
	}
	path := filepath.Join(s.cache, blobPrefix+hash)
	if trusted(path, false, os.Getuid()) != nil {
		return
	}
	before, err := os.Lstat(path)
	if err != nil {
		return
	}
	sum, err := fileHash(path, 512<<20)
	after, statErr := os.Lstat(path)
	if err == nil && sum == hash && statErr == nil && os.SameFile(before, after) {
		_ = os.Remove(path)
	}
}

func (s *Service) prepareWindows(ctx context.Context, req request, p packages) error {
	if !req.prepare || req.kind != "" || (p.main.Name != filename("windows", "", req.version) && p.main.Name != filename("windows", "station", req.version)) {
		return errVersion
	}
	dir, err := os.MkdirTemp(s.temporary, "decklab-update-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	path, err := s.downloadPackage(ctx, dir, p, p.main, true)
	if err != nil {
		if path != "" {
			_ = os.Remove(path)
		}
		return err
	}
	defer os.Remove(path)
	return s.savePrepared(dir, []artifact{p.main})
}
