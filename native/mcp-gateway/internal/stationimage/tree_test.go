package stationimage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadExtensionlessText(t *testing.T) {
	dir := t.TempDir()
	for _, test := range []struct {
		name, content string
		want          error
	}{
		{"README", "\ufeff说明\r\n\tA\fB", nil},
		{"LICENSE", strings.Repeat("x", 1<<20), nil},
		{"empty", "", nil},
		{"oversize", strings.Repeat("x", 1<<20+1), ErrCapacity},
		{"payload", strings.Repeat("a", 1<<19) + "\x00", ErrNotText},
		{"encoding", "bad\xff", ErrNotText},
		{"binary", "\x7fELF", ErrNotText},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, test.name), []byte(test.content), 0600); err != nil {
				t.Fatal(err)
			}
			tree, err := ScanTree(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			item, err := tree.Select(test.name)
			if err != nil {
				t.Fatal(err)
			}
			got, err := tree.ReadText(item)
			if !errors.Is(err, test.want) || err == nil && got != test.content || err != nil && got != "" {
				t.Fatalf("ReadText got %d bytes and %v, want %v", len(got), err, test.want)
			}
		})
	}
}

func TestTreeSealAndReplacement(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	const doc = "note.txt"
	for name, b := range map[string]string{"fastboot.yaml": "{}", "sub/file": strings.Repeat("\x00", 2<<20) + ".", "note.txt": "123", "SHA256SUMS": strings.Repeat("a", 64) + "  ./note.txt\n"} {
		path := filepath.Join(dir, name)
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(path, []byte(b), 0600); e != nil {
			t.Fatal(e)
		}
	}
	tree, e := ScanTree(ctx, dir)
	if e != nil {
		t.Fatal(e)
	}
	descriptor, e := tree.Descriptor(nil)
	if e != nil || !json.Valid(descriptor) {
		t.Fatal(e)
	}
	for _, bad := range []string{".", "/file", "sub/../note.txt", "sub\\file", "./note.txt", "sub//file"} {
		if _, e = tree.Select(bad); e == nil {
			t.Fatal(bad)
		}
	}
	dst := t.TempDir()
	if e = tree.Fork(ctx, dst, func(n int64) error { return nil }); e != nil {
		t.Fatal(e)
	}
	copy, e := ScanTree(ctx, dst)
	if e != nil || tree.Bytes != copy.Bytes {
		t.Fatal(e)
	}
	item, _ := copy.Select(doc)
	if e = copy.Replace(ctx, item, strings.NewReader("bad"), "wrong", true); e == nil {
		t.Fatal("unverified replacement")
	}
	if e = copy.Match(ctx); e != nil {
		t.Fatal(e)
	}
	if e = copy.Replace(ctx, item, strings.NewReader("new value"), "", true); e != nil {
		t.Fatal(e)
	}
	if copy.Match(ctx) == nil {
		t.Fatal("old revision")
	}
	if e = tree.Match(ctx); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(filepath.Join(dst, "SHA256SUMS"))
	if e != nil || string(b) != fmt.Sprintf("%x  ./note.txt\n", sha256.Sum256([]byte("new value"))) {
		t.Fatal(string(b), e)
	}
	if e = copy.Replace(ctx, item, strings.NewReader("overwrite"), "", true); e == nil {
		t.Fatal("stale overwrite")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = ScanTree(ctx, dir); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
func TestTreeLegacyRevision(t *testing.T) {
	tree := Tree{Root: "/example", Files: []Member{{"fastboot.yaml", 10, 100}, {"说明 🚀", 12, 345}}}
	data, e := tree.Descriptor(nil)
	if e != nil || string(data) != `{"directory":"/example","files":[{"modified_ns":100,"name":"fastboot.yaml","size":10},{"modified_ns":345,"name":"\u8bf4\u660e \ud83d\ude80","size":12}],"version":1}` {
		t.Fatal(string(data), e)
	}
}

func TestForkNeverLinksOrOverwritesOriginal(t *testing.T) {
	ctx := context.Background()
	src, target := t.TempDir(), t.TempDir()
	const name = "image"
	const content = "original"
	original := filepath.Join(src, name)
	if err := os.WriteFile(original, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	tree, err := ScanTree(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	var last int64
	report := func(done int64) error {
		if done < last || done > tree.Bytes {
			t.Fatalf("invalid progress %d", done)
		}
		last = done
		return nil
	}
	if err := tree.Fork(ctx, target, report); err != nil || last != tree.Bytes {
		t.Fatalf("copy ended at %d: %v", last, err)
	}
	copy := filepath.Join(target, name)
	if err := os.WriteFile(copy, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := tree.Fork(ctx, target, report); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing destination: %v", err)
	}
	for path, expected := range map[string]string{original: content, copy: "changed"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != expected {
			t.Fatalf("found %q, wanted %q: %v", data, expected, err)
		}
	}
}

func TestForkKeepsDistinctDirectoryNames(t *testing.T) {
	for _, tc := range []struct{ label, first, second string }{
		{"existing", "boot", "boot"},
		{"case", "Boot", "boot"},
		{"unicode", "café", "cafe\u0301"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			src, dst := t.TempDir(), t.TempDir()
			write := func(root, folder, name string) {
				t.Helper()
				dir := filepath.Join(root, folder)
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// A case-sensitive source can supply distinct parent names that
			// resolve to a single directory on the destination volume.
			write(dst, tc.first, "first")
			_, err := os.Stat(filepath.Join(dst, tc.second))
			collides := err == nil
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			write(src, filepath.Join(tc.second, "nested"), "second")
			write(src, filepath.Join(tc.second, "nested"), "third")
			tree, err := ScanTree(t.Context(), src)
			if err != nil {
				t.Fatal(err)
			}
			err = tree.Fork(t.Context(), dst, func(int64) error { return nil })
			if collides {
				if !errors.Is(err, os.ErrExist) {
					t.Fatalf("merged two directories: %v", err)
				}
				if _, err := os.Stat(filepath.Join(dst, tc.first, "nested")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("wrote into an existing directory")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"second", "third"} {
					if data, err := os.ReadFile(filepath.Join(dst, tc.second, "nested", name)); err != nil || string(data) != name {
						t.Fatalf("wrong copy for %q: %v", name, err)
					}
				}
			}
			if data, err := os.ReadFile(filepath.Join(dst, tc.first, "first")); err != nil || string(data) != "first" {
				t.Fatal("changed an existing file")
			}
			if err := tree.Match(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestChecksumListMatchesExactName(t *testing.T) {
	old, sum := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, tc := range []struct{ name, marker, listed string }{
		{"note", "", "  ./note"}, {"note", "", " *note"}, {"note", "", "\tnote"},
		{"note", "", " note"}, {"note", "", "*note"},
		{"note ", "", "  note "}, {" note", "", "   note"}, {"*note", "", "  *note"},
		{"note\u3000", "", "  note\u3000"}, {"note\n", "\\", "  note\\n"},
		{"note\r", "\\", "  note\\r"}, {"note\rtext", "", "  note\rtext"},
	} {
		for _, ending := range []string{"\n", "\r\n"} {
			line := tc.marker + old + tc.listed + ending
			changed := tc.marker + sum + tc.listed + ending
			for _, name := range []string{"note", tc.name} {
				want := line
				if name == tc.name {
					want = changed
				}
				tree := Tree{Files: []Member{{Name: name}}}
				if got, err := tree.checksumList([]byte(line), name, name, sum); err != nil || string(got) != want {
					t.Errorf("selecting %q in %q produced %q: %v", name, line, got, err)
				}
			}
		}
	}
	tree := Tree{Files: []Member{{Name: "dir/note"}, {Name: "dir/note\r"}}}
	for _, member := range tree.Files {
		line := []byte(old + "  note\r\n")
		if _, err := tree.checksumList(line, member.Name, filepath.Base(member.Name), sum); !errors.Is(err, ErrMember) {
			t.Errorf("ambiguous entry for %q: %v", member.Name, err)
		}
	}
}
