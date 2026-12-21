//go:build decklab_registry_slice

package stationvisual

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVisualNativeMediaAndReadback(t *testing.T) {
	s := fixture(t)
	f := simulate(t)
	ctx := t.Context()
	root := filepath.Join(s.base, "visual-fixtures")
	if e := os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	required := map[string]bool{}
	files := map[string][]byte{}
	for _, name := range samples {
		required[name] = true
		files[name] = []byte("sample data " + name)
		if e := os.WriteFile(filepath.Join(root, name), files[name], 0600); e != nil {
			t.Fatal(e)
		}
	}
	const boot = "00000000-0000-0000-0000-000000000000"
	const folder = "/home/demo/Music/DeckLabReleaseSelftest"
	b, _ := f.bind(ctx)
	b.proof = f.proof
	var upload []byte
	installed := false
	b.Request = func(ctx context.Context, path string, params Object, post bool) (Object, error) {
		if !post || obj(params, "execution_lease")["token"] != f.proof["token"] {
			t.Error("media operation omitted lease")
		}
		switch path {
		case "/api/input-renew":
			return Object{"ok": true, "execution_lease": f.proof}, nil
		case "/api/artifact-create":
			return Object{"artifact": Object{"id": "artifact"}}, nil
		case "/api/artifact-append":
			raw, e := base64.StdEncoding.DecodeString(str(params, "data_b64"))
			if e != nil || integer(params["offset"]) != len(upload) {
				t.Fatal("invalid sample chunk")
			}
			upload = append(upload, raw...)
			return Object{"ok": true}, nil
		case "/api/artifact-seal":
			return Object{"artifact": Object{"sha256": digest(upload), "size": len(upload)}}, nil
		case "/api/task-start":
			result := Object{}
			switch params["kind"] {
			case "file-upload":
				result = Object{"ok": true, "sha256": digest(upload), "path": params["path"]}
			case "adb-command":
				command := str(params, "command")
				stdout := ""
				switch {
				case strings.Contains(command, "loginctl list-sessions"):
					stdout = boot + "\ng7\n"
				case strings.Contains(command, "xdg-user-dir"):
					stdout = folder + "\nrelease-document.pdf occupied\n"
					if installed {
						for _, name := range samples {
							if name != "release-document.pdf" {
								stdout += name + " " + digest(files[name]) + "\n"
							}
						}
						stdout += "indexed\n"
					}
				case strings.Contains(command, "tar -xOzf"):
					if !strings.Contains(command, digest(upload)) || !strings.Contains(command, "ln -T") || strings.Contains(command, "release-document.pdf") || !strings.Contains(command, boot) {
						t.Error("unsafe sample install")
					}
					installed = true
				default:
					t.Fatal("unexpected fixture command")
				}
				result = Object{"cleanup_confirmed": true, "adb_receipt": Object{"exit_code": 0, "stdout": stdout}}
			default:
				t.Fatal("unexpected media task")
			}
			return Object{"task": Object{"id": uid(), "request_id": params["request_id"], "result": result, "state": "completed"}}, nil
		}
		t.Fatal("unexpected request")
		return nil, nil
	}
	board := &fixtureBoard{backend: b, record: Object{}, checkpoint: func() error { return nil }}
	_, _, e := s.prepare(ctx, board, "demo", required, desktopIdentity{boot, "other"})
	if e == nil || len(upload) > 0 {
		t.Fatal("media uploaded to a different session")
	}
	paths, issues, e := s.prepare(ctx, board, "demo", required, desktopIdentity{boot, "g7"})
	if e != nil || len(paths) != 3 || len(issues) != 1 || issues["release-document.pdf"] == "" || paths["release-tone.ogg"] != folder+"/release-tone.ogg" {
		t.Fatal("sample verification", e)
	}
	delete(files, "release-document.pdf")
	repeat, e := pack(files)
	if e != nil || !bytes.Equal(repeat, upload) {
		t.Fatal("non-deterministic media archive")
	}
	reader, e := gzip.NewReader(bytes.NewReader(upload))
	if e != nil {
		t.Fatal(e)
	}
	defer reader.Close()
	archive := tar.NewReader(reader)
	for {
		item, e := archive.Next()
		if e == io.EOF {
			break
		}
		if e != nil || item.Typeflag != tar.TypeReg || files[item.Name] == nil {
			t.Fatal("unexpected archive member")
		}
		raw, e := io.ReadAll(archive)
		if e != nil || !bytes.Equal(raw, files[item.Name]) {
			t.Fatal("sample bytes changed")
		}
		delete(files, item.Name)
	}
	if len(files) != 0 {
		t.Fatal("missing samples")
	}
}

func TestVisualNativeFixtureUnknown(t *testing.T) {
	f := simulate(t)
	ctx := t.Context()
	b, _ := f.bind(ctx)
	b.proof = f.proof
	var posts, reads int
	var original any
	b.Request = func(ctx context.Context, path string, d Object, write bool) (Object, error) {
		switch path {
		case "/api/input-renew":
			return Object{"ok": true, "execution_lease": f.proof}, nil
		case "/api/task-start":
			posts++
			original = d["request_id"]
			return nil, problem(503, "unconfirmed")
		case "/api/task":
			reads++
			if write || original != d["request_id"] {
				t.Fatal("looked up wrong request")
			}
			return Object{"task": Object{"id": "fixture", "request_id": original, "state": "failed", "outcome": "unknown"}}, nil
		}
		t.Fatal("unexpected route")
		return nil, nil
	}
	board := &fixtureBoard{backend: b, record: Object{}, checkpoint: func() error { return nil }}
	if _, e := board.command(ctx, "true", "verify-media-desktop"); e == nil || !board.unknown || reads != 1 || posts != 1 || board.transport != "adb" {
		t.Fatal("unsafe retry after unknown command")
	}
}

func TestMediaCatalogueUsesExecutionDirectory(t *testing.T) {
	const name = "release-document.pdf"
	s := fixture(t, Object{"id": "GUI-20", "title": "文档", "steps": "打开 {sample}", "assertion": "显示正文", "session": "desktop", "desktop": "interact", "fixture": name})
	var revision any
	verify := func(want bool) {
		t.Helper()
		c, err := s.Catalogue()
		if err != nil || revision != nil && c["revision"] != revision || rows(c["cases"])[0]["fixture_available"] != want {
			t.Fatal(c, err)
		}
		revision = c["revision"]
	}
	verify(false)
	for _, dir := range []string{s.root, s.base} {
		root := filepath.Join(dir, "visual-fixtures")
		if e := os.Mkdir(root, 0700); e != nil {
			t.Fatal(e)
		}
		verify(false)
		for _, n := range []int{0, mediaByteLimit + 1, 36} {
			if e := os.WriteFile(filepath.Join(root, name), make([]byte, n), 0600); e != nil {
				t.Fatal(e)
			}
			verify(n == 36)
		}
	}
}
