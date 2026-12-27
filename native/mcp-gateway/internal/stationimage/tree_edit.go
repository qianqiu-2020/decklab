package stationimage

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationpath"
)

// Copy into the task's new directory only. Try a copy-on-write clone before
// falling back to a cancellable sparse copy. Never hardlink editable payloads.
func (t *Tree) Fork(ctx context.Context, target string, report func(int64) error) error {
	dest, e := directoryRoot(target)
	if e != nil {
		return e
	}
	defer dest.Close()
	// Reuse only the exact directories created by this fork. MkdirAll can
	// merge different source names on a case- or normalization-insensitive volume.
	made := map[string]bool{".": true}
	var parents []string
	done := int64(0)
	buf, zero := make([]byte, 1<<20), make([]byte, 1<<20)
	for _, m := range t.Files {
		if e := ctx.Err(); e != nil {
			return e
		}
		name := filepath.FromSlash(m.Name)
		if !filepath.IsLocal(name) {
			return ErrMember
		}
		parents = parents[:0]
		for d := filepath.Dir(name); !made[d]; d = filepath.Dir(d) {
			parents = append(parents, d)
		}
		for _, d := range slices.Backward(parents) {
			if e = dest.Mkdir(d, 0770); e != nil {
				return e
			}
			if e = dest.Chmod(d, 0770); e != nil {
				return e
			}
			made[d] = true
		}
		e = func() error {
			src, e := t.Open(m)
			if e != nil {
				return e
			}
			defer src.Close()
			dst, cloned, e := forkFile(src, dest, name)
			if e != nil {
				return e
			}
			defer dst.Close()
			if !cloned {
				for n := int64(0); n < m.Size; {
					if e = ctx.Err(); e != nil {
						return e
					}
					chunk := buf[:min(int64(len(buf)), m.Size-n)]
					if _, e = io.ReadFull(src, chunk); e != nil {
						return ErrChanged
					}
					if !bytes.Equal(chunk, zero[:len(chunk)]) {
						if _, e = dst.WriteAt(chunk, n); e != nil {
							return e
						}
					}
					n += int64(len(chunk))
					if e = report(done + n); e != nil {
						return e
					}
				}
				if e = dst.Truncate(m.Size); e != nil {
					return e
				}
			}
			if info, e := src.Stat(); e != nil || !m.Matches(info) {
				return ErrChanged
			}
			if info, e := dst.Stat(); e != nil || info.Size() != m.Size {
				return ErrChanged
			}
			if e = dst.Chmod(0660); e != nil {
				return e
			}
			if e = dst.Sync(); e != nil {
				return e
			}
			return dst.Close()
		}()
		if e != nil {
			return e
		}
		done += m.Size
		if e = report(done); e != nil {
			return e
		}
	}
	return t.Match(ctx)
}

func createFork(dest *os.Root, name string) (*os.File, bool, error) {
	file, err := dest.OpenFile(name, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0660)
	return file, false, err
}

func (t *Tree) checksumList(data []byte, member, relative, sum string) ([]byte, error) {
	rows := strings.Split(string(data), "\n")
	for i, line := range rows {
		entry, escaped := strings.CutPrefix(line, "\\")
		if len(entry) < 66 || entry[64] != ' ' && entry[64] != '\t' && entry[64] != '*' {
			continue
		}
		// Consume at most one text/binary marker. Any further spaces
		// or asterisks belong to the file name.
		path := entry[65:]
		if entry[64] == ' ' && (path[0] == ' ' || path[0] == '*') {
			path = path[1:]
		}
		path = strings.TrimPrefix(path, "./")
		if escaped {
			// ScanTree excludes literal backslashes from member names.
			path = strings.ReplaceAll(strings.ReplaceAll(path, "\\n", "\n"), "\\r", "\r")
		}
		rawCR := strings.HasSuffix(entry, "\r")
		if path != relative && (!rawCR || path != relative+"\r") {
			continue
		}
		// Older sha256sum versions write a literal CR, indistinguishable
		// from a CRLF line ending if both names exist.
		if rawCR {
			other := member + "\r"
			if path == relative {
				other = strings.TrimSuffix(member, "\r")
			}
			if _, err := t.Select(other); err == nil {
				return nil, ErrMember
			}
		}
		rows[i] = line[:len(line)-len(entry)] + sum + entry[64:]
	}
	return []byte(strings.Join(rows, "\n")), nil
}

// The member must still be the same one that the user reviewed. Serialize
// competing edits in the caller, and replace files by same-directory rename.
func (t *Tree) Replace(ctx context.Context, m Member, src io.Reader, want string, shared bool) error {
	root, e := directoryRoot(t.Root)
	if e != nil {
		return e
	}
	defer root.Close()
	name := filepath.FromSlash(m.Name)
	if !filepath.IsLocal(name) {
		return ErrMember
	}
	digest := sha256.New()
	temp, e := stageMember(ctx, root, name, io.TeeReader(src, digest), shared)
	if e != nil {
		return e
	}
	defer root.Remove(temp)
	sum := hex.EncodeToString(digest.Sum(nil))
	if want != "" && sum != want {
		return ErrChanged
	}
	var checksumFile, checksumTemp string
	for folder := filepath.Dir(name); ; folder = filepath.Dir(folder) {
		dest := filepath.Join(folder, "SHA256SUMS")
		if dest == name {
			break
		}
		if existing, e := t.Select(filepath.ToSlash(dest)); e == nil {
			if existing.Size > 16<<20 {
				return ErrCapacity
			}
			f, e := t.Open(existing)
			if e != nil {
				return e
			}
			b, e := io.ReadAll(io.LimitReader(f, existing.Size+1))
			f.Close()
			if e != nil || int64(len(b)) != existing.Size || !utf8.Valid(b) {
				return ErrMember
			}
			rel, e := filepath.Rel(folder, name)
			if e != nil {
				return ErrMember
			}
			modified, e := t.checksumList(b, m.Name, filepath.ToSlash(rel), sum)
			if e != nil {
				return e
			}
			checksumTemp, e = stageMember(ctx, root, dest, bytes.NewReader(modified), shared)
			if e != nil {
				return e
			}
			defer root.Remove(checksumTemp)
			checksumFile = dest
			break
		}
		if folder == "." {
			break
		}
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if info, e := root.Lstat(name); e != nil || !m.Matches(info) || !stationpath.Physical(filepath.Join(t.Root, name)) {
		return ErrChanged
	}
	if checksumFile != "" {
		if info, e := root.Lstat(checksumFile); e != nil || !info.Mode().IsRegular() {
			return ErrChanged
		} else if old, e := t.Select(filepath.ToSlash(checksumFile)); e != nil || !old.Matches(info) {
			return ErrChanged
		}
	}
	if e = root.Rename(temp, name); e != nil {
		return e
	}
	if checksumFile != "" {
		return root.Rename(checksumTemp, checksumFile)
	}
	return nil
}
func stageMember(ctx context.Context, root *os.Root, name string, src io.Reader, shared bool) (string, error) {
	var id [12]byte
	rand.Read(id[:])
	tmp := filepath.Join(filepath.Dir(name), ".replacing-"+hex.EncodeToString(id[:]))
	dst, e := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return "", e
	}
	good := false
	defer func() {
		if !good {
			_ = dst.Close()
			_ = root.Remove(tmp)
		}
	}()
	buf := make([]byte, 1<<20)
	for {
		if e = ctx.Err(); e != nil {
			return "", e
		}
		n, err := src.Read(buf)
		if n > 0 {
			if _, e = dst.Write(buf[:n]); e != nil {
				return "", e
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if shared {
		if e = dst.Chmod(0660); e != nil {
			return "", e
		}
	}
	if e = dst.Sync(); e != nil {
		return "", e
	}
	if e = dst.Close(); e != nil {
		return "", e
	}
	good = true
	return tmp, nil
}
