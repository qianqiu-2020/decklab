package stationtray

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLauncherArguments(t *testing.T) {
	for _, tc := range []struct {
		in, want []string
	}{
		{nil, []string{"station", "--tray", "--bind", "0.0.0.0", "--port", "8898"}},
		{[]string{"--no-browser", "--port", "0090", "--bind", "127.0.0.1"},
			[]string{"station", "--tray", "--bind", "127.0.0.1", "--port", "90", "--no-browser"}},
		{[]string{"--bind=0.0.0.0", "--port=65535"}, []string{"station", "--tray", "--bind", "0.0.0.0", "--port", "65535"}},
	} {
		got, err := arguments(tc.in)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%q gave %q, %v", tc.in, got, err)
		}
	}
	for _, in := range [][]string{
		{"--legacy-single-process"}, {"--tray"}, {"station-child", "backend"}, {"station-stop"},
		{"--port", "0"}, {"--port", "-1"}, {"--port", "65536"}, {"--port", "8898 --no-browser"},
		{"--bind", "http://example.test"}, {"--bind", "192.0.2.1"}, {"--no-browser", "--", "station"},
	} {
		if out, err := arguments(in); err == nil || out != nil {
			t.Errorf("accepted %q", in)
		}
	}
}

func TestTrayInstanceScopedToInstallAndLaunchDirectory(t *testing.T) {
	name := instance("DeckLab", "Local Data")
	if name != instance("decklab/.", "LOCAL DATA") || name == instance("other", "Local Data") ||
		name == instance("DeckLab", "other") || strings.Contains(name, "Local Data") {
		t.Fatal(name)
	}
}

func TestTrayIconName(t *testing.T) {
	root := t.TempDir()
	icon := "app-icon-012345abcdef.ico"
	path := filepath.Join(root, icon)
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{icon + "\r\n", "other.ico", "../" + icon, "app-icon-xxx345abcdef.ico", "app-icon-012345abcdef.exe", strings.Repeat(" ", 256) + icon} {
		if err := os.WriteFile(filepath.Join(root, "app-icon-name.txt"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		want := ""
		if name == icon+"\r\n" {
			want = path
		}
		if got := iconPath(root); got != want {
			t.Errorf("%q gave %q", name, got)
		}
	}
}

func TestTrayStopStates(t *testing.T) {
	for _, state := range []string{"running", "web-exited", "starting", "backend-restarting", "relocating", "stopping", "stopped", "stop-failed", ""} {
		if statusText(state) == "" || canStop(state) != (state == "running" || state == "web-exited") {
			t.Fatal(state)
		}
	}
}
