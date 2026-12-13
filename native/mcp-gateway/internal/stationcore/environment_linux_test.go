//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCollectorRescueEnvironment(t *testing.T) {
	const name = "DECKLAB_RESCUE_BIN"
	const custom = "/opt/example/rescue"
	const source = "/usr/local/sbin/decklab-rescue.sh"
	for _, tc := range []struct{ startup, saved, want string }{
		{"unset", "unset", packagedRescue},
		{custom, "unset", custom},
		{custom, custom, custom},
		{"unset", source, source},
		{custom, packagedRescue, packagedRescue},
		{"unset", custom, ""},
		{custom, "/usr/bin/env", ""},
		{"", packagedRescue, ""},
		{custom, "", ""},
	} {
		t.Setenv(name, tc.startup)
		if tc.startup == "unset" {
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
		base := t.TempDir()
		if tc.saved != "unset" {
			data, err := json.Marshal(object{"version": 1, "environment": object{"RESCUE_BIN": tc.saved}, "documents": object{}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "web-settings.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		s := Station{config: Options{Settings: NewSettings(base, "backend")}}
		if err := s.config.Settings.Err(); err != nil {
			t.Fatal(err)
		}
		if got := s.rescuePath(); got != tc.want {
			t.Fatalf("%+v: got %q", tc, got)
		}
	}
}

func TestCollectorRescueOwnership(t *testing.T) {
	const path = "/opt/example/rescue"
	for _, tc := range []struct {
		change    string
		mode, uid uint32
	}{
		{"", 0, 0},
		{path, unix.S_IFREG | 0755, 1000},
		{path, unix.S_IFREG | 0775, 0},
		{path, unix.S_IFREG | 0644, 0},
		{path, unix.S_IFLNK | 0755, 0},
		{"/opt/example", unix.S_IFLNK | 0755, 0},
		{"/opt", unix.S_IFDIR | 0755, 1000},
		{"/opt", unix.S_IFDIR | 0757, 0},
	} {
		stat := func(p string, st *unix.Stat_t) error {
			st.Mode = unix.S_IFDIR | 0755
			if p == path {
				st.Mode = unix.S_IFREG | 0755
			}
			if p == tc.change {
				st.Mode, st.Uid = tc.mode, tc.uid
			}
			return nil
		}
		if protectedRescue(path, stat) != (tc.change == "") {
			t.Fatalf("unexpected protection decision: %+v", tc)
		}
	}
	for _, invalid := range []string{"", "/", "relative", "/opt/../example", "/opt//example", "/opt/example/"} {
		if protectedRescue(invalid, nil) {
			t.Fatalf("accepted %q", invalid)
		}
	}
}
