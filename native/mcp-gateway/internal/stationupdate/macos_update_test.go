package stationupdate

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func macFile(t *testing.T, root, name string, raw []byte, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, mode); err != nil {
		t.Fatal(err)
	}
}

func macTestChannel(t *testing.T, root, address string, certificate []byte) {
	t.Helper()
	config, _ := json.Marshal(object{"nexus_base": address, "nexus_ca": true})
	macFile(t, root, "release-edition.txt", []byte("internal"), 0600)
	macFile(t, root, "update-channel.json", config, 0600)
	macFile(t, root, "update-nexus-ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}), 0600)
}

func TestMacChannel(t *testing.T) {
	root := t.TempDir()
	service := func(arch string) *Service {
		return (&Service{Root: root, Base: root, Platform: "darwin", setupErr: errInstallation}).configure(arch)
	}
	metadata := func(profile, platform string) {
		b, _ := json.Marshal(object{"version": "1.0.0", "profile": profile, "platform": platform, "titanx_worker": profile == "macos-complete"})
		macFile(t, root, "installation.json", b, 0600)
	}
	metadata("macos-complete", "darwin-amd64")
	if service("arm64").setupErr == nil {
		t.Fatal("wrong architecture accepted")
	}
	for _, profile := range []string{"macos-preview", "macos-usb-preview", "macos-complete"} {
		metadata(profile, "darwin-arm64")
		s := service("arm64")
		offer, err := s.Check(t.Context(), true)
		if err != nil || offer["channel"] != "offline" || offer["available"] != false || offer["local_install"] != false || s.Available() || service("amd64").setupErr != errInstallation {
			t.Fatal(profile, offer, err)
		}
	}
	macFile(t, root, "update-channel.json", []byte("{}"), 0600)
	if _, err := service("arm64").Check(t.Context(), true); err == nil {
		t.Fatal("partial channel recognized as local package")
	}
	const name = "decklab-1.0.1-macos-arm64.dmg"
	asset := object{"name": name, "sha256": strings.Repeat("a", 64), "size": 100}
	packages := object{"darwin": asset}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repository/test/releases/latest.json" {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(object{"schema": 1, "version": "1.0.1", "edition": "internal", "packages": packages})
	}))
	defer server.Close()
	macTestChannel(t, root, server.URL+"/repository/test/releases", server.Certificate().Raw)
	s := service("arm64")
	s.cache = root
	for _, local := range []bool{true, false} {
		offer, err := s.Check(t.Context(), local)
		if err != nil || offer["available"] != true || offer["platform"] != "darwin" || child(offer, "package")["name"] != name || offer["local_install"] != local || (offer["local_prepare"] == true) != local {
			t.Fatal(offer, err)
		}
	}
	if _, err := s.resolveInstall(t.Context(), request{version: "1.0.2"}); err == nil {
		t.Fatal("accepted a version not advertised by the channel")
	}
	for _, bad := range []string{"decklab-1.0.1-macos-arm64-complete.zip", "decklab-1.0.1-macos-arm64-complete.dmg",
		"decklab-1.0.1-macos-arm64-preview.zip", "decklab-1.0.1-macos-amd64.dmg", "decklab-1.0.1-windows-x64-setup.exe"} {
		asset["name"] = bad
		offer, err := s.Check(t.Context(), true)
		if err != nil || offer["available"] != false || offer["local_install"] != false || child(offer, "package") != nil {
			t.Fatal(offer, err)
		}
		if _, err = s.resolveInstall(t.Context(), request{version: "1.0.1"}); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestMacEditionDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, profile, edition                string
		team, offline, channel, center, valid bool
	}{
		{"offline-internal", "macos-complete", "internal", true, true, false, true, true},
		{"offline-community", "macos-complete", "community", false, true, false, false, true},
		{"online-internal", "macos-complete", "internal", true, false, true, true, true},
		{"online-no-center", "macos-complete", "internal", true, false, true, false, true},
		{"missing-source", "macos-complete", "internal", true, false, false, false, false},
		{"offline-with-source", "macos-complete", "internal", true, true, true, false, false},
		{"community-with-center", "macos-complete", "community", false, true, false, true, false},
		{"wrong-edition", "macos-complete", "community", true, true, false, false, false},
		{"missing-worker", "macos-complete", "internal", false, true, false, true, false},
		{"missing-marker", "macos-complete", "", true, true, false, false, false},
		{"serial-preview", "macos-preview", "internal", true, true, false, true, false},
		{"usb-preview", "macos-usb-preview", "internal", true, true, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			b, _ := json.Marshal(object{"version": "1.0.0", "profile": tc.profile, "platform": "darwin-arm64", "titanx_worker": tc.team, "offline_updates": tc.offline})
			macFile(t, root, "installation.json", b, 0600)
			if tc.edition != "" {
				macFile(t, root, "release-edition.txt", []byte(tc.edition+"\n"), 0600)
			}
			if tc.channel {
				macFile(t, root, "update-channel.json", []byte(`{"nexus_base":"https://mirror.example.test/repository/releases/workstation"}`), 0600)
			}
			if tc.center {
				macFile(t, root, "fleet-center.json", []byte(`{"url":"https://center.example.test"}`), 0600)
			}
			s := (&Service{Root: root, Base: root, Platform: "darwin", setupErr: errInstallation}).configure("arm64")
			if (s.setupErr == nil || s.setupErr == errOfflineMac) != tc.valid || s.InternalEdition() != (tc.valid && tc.team) {
				t.Fatal("edition", s.InternalEdition(), "error", s.setupErr)
			}
			if tc.valid && tc.offline {
				offer, err := s.Check(t.Context(), true)
				if err != nil || offer["channel"] != "offline" || s.Available() {
					t.Fatal(offer, err)
				}
			}
		})
	}
}
