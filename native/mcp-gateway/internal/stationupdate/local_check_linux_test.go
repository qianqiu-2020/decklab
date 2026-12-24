//go:build amd64

package stationupdate

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func localBuild(t *testing.T, version, running, edition string) *Service {
	t.Helper()
	root := t.TempDir()
	meta, err := json.Marshal(object{"profile": "complete", "version": version})
	if err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string][]byte{"installation.json": meta, "release-edition.txt": []byte(edition)} {
		if err := os.WriteFile(filepath.Join(root, file), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return New(root, root, running)
}

func TestLocalBuildPreservesInstalledIdentity(t *testing.T) {
	for _, hash := range []string{"abc12345", strings.Repeat("f", 40)} {
		version := "1.2.3+local.g" + hash
		s := localBuild(t, version, "", "community")
		s.thin = true
		if s.Version != version || s.releaseVersion() != "1.2.3" || s.channel == nil || s.setupErr != nil ||
			s.Needed("desktop") || s.Needed("titanx") {
			t.Fatal("local build must keep its exact identity and cannot mix in same-version components")
		}
		if err := s.cli(t.Context(), []string{"--install-titanx"}, &bytes.Buffer{}); err != errComponent {
			t.Fatal("local build enabled component installation")
		}
	}
}

func TestLocalBuildRejectsOtherIdentities(t *testing.T) {
	const version = "1.2.3+local.g1234abcd"
	for _, bad := range []string{"1.2+local.g1234abcd", "1.2.3+local.g1234abc", version + "X",
		"1.2.3+local.g" + strings.Repeat("a", 41), "1.2.3+local.t1234abcd", version + ".dirty"} {
		s := localBuild(t, bad, bad, "community")
		if s.channel != nil || s.setupErr == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	for _, s := range []*Service{localBuild(t, version, version, "internal"), localBuild(t, version, "1.2.3", "community"),
		localBuild(t, version, "1.2.3+local.gaaaa1111", "community")} {
		if s.channel != nil || s.setupErr == nil {
			t.Fatal("missing channel configuration or mismatched installation accepted")
		}
	}
	s := localBuild(t, "1.2.3", "1.2.3", "community")
	if s.localBase != "" || s.setupErr != nil || s.channel == nil {
		t.Fatal("regular release did not use the installed channel")
	}
}

// The release service is a TLS fixture. No real install or package manager is used.
func TestLocalBuildNewerWholePackage(t *testing.T) {
	const base = "/repository/example/updates"
	const version = "1.19.206+local.g0123456789abcdef0123456789abcdef01234567"
	const next = "1.19.207"
	var latest atomic.Value
	latest.Store(next)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != base+"/latest.json" {
			t.Error("unexpected channel request")
			w.WriteHeader(404)
			return
		}
		v := latest.Load().(string)
		item := object{"name": filename("linux", "", v), "size": 1234, "sha256": strings.Repeat("a", 64)}
		_ = json.NewEncoder(w).Encode(object{"schema": 1, "version": v, "edition": "internal", "notes": "sample", "packages": object{"linux": item}})
	}))
	defer server.Close()
	root := localBuild(t, version, version, "internal").Root
	setupFile(t, filepath.Join(root, "update-nexus-ca.pem"), string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))
	if err := write(filepath.Join(root, "update-channel.json"), object{"nexus_base": server.URL + base, "nexus_ca": true}); err != nil {
		t.Fatal(err)
	}
	for _, running := range []string{version, ""} {
		s := New(root, root, running)
		for _, local := range []bool{false, true} {
			m, err := s.Check(t.Context(), local)
			p := child(m, "package")
			if err != nil || m["current"] != "1.19.206" || m["available"] != true || s.Version != version || m["local_install"] != local || (m["local_prepare"] == true) != local || p["url"] != server.URL+base+"/v"+next+"/"+filename("linux", "", next) {
				t.Fatalf("expected verified upgrade for local=%t, got %v (%v)", local, m, err)
			}
		}
		if p, err := s.resolveInstall(t.Context(), request{version: next}); err != nil || p.main.Name != filename("linux", "", next) {
			t.Fatalf("worker rejected pinned release: %v", err)
		}
		var out bytes.Buffer
		if err := s.cli(t.Context(), nil, &out); err != nil || child(decode(out.Bytes()), "package")["size"] != json.Number("1234") {
			t.Fatal(err, out.String())
		}
		for _, v := range []string{"1.19.205", "1.19.206", "1.19.208"} {
			latest.Store(v)
			if _, err := s.resolveInstall(t.Context(), request{version: next}); err != errVersion {
				t.Fatalf("accepted replaced target %s", v)
			}
			if v != "1.19.208" {
				if _, err := s.resolveInstall(t.Context(), request{version: v}); err != errVersion {
					t.Fatalf("accepted downgrade %s", v)
				}
			}
		}
		latest.Store(next)
	}
}
