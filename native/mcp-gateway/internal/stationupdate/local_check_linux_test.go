//go:build amd64

package stationupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationrelease"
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
	return New(root, root, running, map[string]bool{"index.html": true})
}

func TestLocalBuildCheckOnly(t *testing.T) {
	for _, hash := range []string{"abc12345", strings.Repeat("f", 40)} {
		version := "1.2.3+local.g" + hash
		s := localBuild(t, version, "", "community")
		if s.Version != version || s.checkOnly == nil || s.channel != nil || s.setupErr == nil ||
			s.PackageAllowed() || s.WebSupported() || s.Needed("desktop") || s.Needed("titanx") {
			t.Fatal("local build must retain its exact identity and only permit release checks")
		}
		s.checkOnly = func(context.Context) (*stationrelease.Release, error) {
			return &stationrelease.Release{Version: "1.2.4", Notes: "sample"}, nil
		}
		m, err := s.Check(t.Context(), true, true)
		if _, offered := m["package"]; offered || err != nil || m["current"] != "1.2.3" || m["available"] != true || m["notes"] != "sample" ||
			m["local_install"] != false || m["web_component"] != nil || s.Version != version {
			t.Fatalf("unexpected read-only check: %v %v", m, err)
		}
		var out bytes.Buffer
		if err := s.cli(t.Context(), nil, &out); err != nil || !strings.Contains(out.String(), `"current":"1.2.3"`) {
			t.Fatalf("status command: %v %s", err, out.String())
		}
		for _, kind := range []string{"", "web", "desktop", "titanx"} {
			if err := s.Request(t.Context(), kind, "1.2.4", ""); err != errUnavailable {
				t.Fatalf("allowed %q install: %v", kind, err)
			}
		}
	}
}

func TestLocalBuildRejectsOtherIdentities(t *testing.T) {
	const version = "1.2.3+local.g1234abcd"
	for _, bad := range []string{"1.2+local.g1234abcd", "1.2.3+local.g1234abc", version + "X",
		"1.2.3+local.g" + strings.Repeat("a", 41), "1.2.3+local.t1234abcd", version + ".dirty"} {
		s := localBuild(t, bad, bad, "community")
		if s.checkOnly != nil || s.setupErr == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	for _, s := range []*Service{localBuild(t, version, version, "internal"), localBuild(t, version, "1.2.3", "community"),
		localBuild(t, version, "1.2.3+local.gaaaa1111", "community")} {
		if s.checkOnly != nil || s.setupErr == nil {
			t.Fatal("missing channel configuration or mismatched installation accepted")
		}
	}
	s := localBuild(t, "1.2.3", "1.2.3", "community")
	if s.checkOnly != nil || s.setupErr != nil || s.channel == nil {
		t.Fatal("regular release did not use the installed channel")
	}
}
