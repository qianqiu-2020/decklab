package stationupdate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationrelease"
)

func TestUpdateAgentIdle(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "a.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	responses := make(chan string, 1)
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/healthz" || len(r.Header.Values("Authorization")) != 0 {
			t.Error("unexpected agent check")
		}
		select {
		case body := <-responses:
			_, _ = io.WriteString(w, body)
		default:
			t.Error("unexpected agent check without PID")
		}
	})}
	go server.Serve(ln)
	defer server.Close()
	pid := "123"
	s := Service{run: func(_ context.Context, path string, args ...string) (string, error) {
		if path != "/usr/bin/systemctl" || !slices.Equal(args, []string{"show", "decklab-agent-runner.service", "-p", "MainPID", "--value"}) {
			t.Fatal("use the process identity, not a thread count")
		}
		if pid == "error" {
			return "0", errors.New("service unavailable")
		}
		return pid, nil
	}}
	const good = `{"ok":true,"role":"agent","pid":123,"idle":true}`
	for _, raw := range []string{
		good,
		strings.Replace(good, "123", "124", 1),
		strings.Replace(good, "agent", "web", 1),
		strings.Replace(good, `"idle":true`, `"idle":false`, 1),
		strings.Replace(good, `,"idle":true`, "", 1),
		strings.Replace(good, `"idle":true`, `"idle":false,"idle":true`, 1),
		strings.Repeat(" ", 1025) + good,
	} {
		responses <- raw
		if s.agentIdle(t.Context(), socket) != (raw == good) {
			t.Fatal("invalid idle decision", raw)
		}
	}
	for _, v := range []string{"error", "[not set]", "", "0", "-1"} {
		pid = v
		if s.agentIdle(t.Context(), socket) != (v == "0") {
			t.Fatal("invalid service check", v)
		}
	}
}

func TestUpdateAgentRunnerAcrossMigration(t *testing.T) {
	const previous = "/usr/bin/python3\x00-m\x00decklab_core.control_server\x00--serve-agent\x00/run/decklab-agent-runner/control.sock\x00"
	const current = "/usr/lib/decklab/decklab-mcp-gateway\x00station-agent\x00--socket\x00" + agentSocket + "\x00"
	for _, tc := range []struct {
		name, args, tasks, last string
		reply, want             bool
	}{
		{"legacy-idle", previous, "1", "843", false, true},
		{"legacy-busy", previous, "2", "843", true, false},
		{"legacy-unknown", previous, "[not set]", "843", false, false},
		{"legacy-replaced", previous, "1", "844", false, false},
		{"different-role", strings.Replace(previous, "--serve-agent", "--agent-socket", 1), "1", "843", false, false},
		{"different-socket", previous + "--other\x00", "1", "843", false, false},
		{"missing-process", "", "1", "843", true, false},
		{"native-busy", current, "1", "843", false, false},
		{"native-idle", current, "7", "843", true, true},
		{"native-replaced", current, "7", "844", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sampled := false
			run := func(_ context.Context, path string, args ...string) (string, error) {
				if path != "/usr/bin/systemctl" || len(args) != 5 || !slices.Equal(args[:3], []string{"show", "decklab-agent-runner.service", "-p"}) || args[4] != "--value" {
					t.Fatal("unexpected command")
				}
				switch args[3] {
				case "TasksCurrent":
					if tc.args != previous {
						t.Fatal("thread count may only be used for the old packaged runner")
					}
					return tc.tasks, nil
				case "MainPID":
					if sampled {
						return tc.last, nil
					}
					sampled = true
					return "843", nil
				}
				t.Fatal("unexpected service property")
				return "", nil
			}
			read := func(path string) ([]byte, error) {
				if path != "/proc/843/cmdline" || !sampled {
					t.Fatal("unexpected process")
				}
				if tc.args == "" {
					return nil, os.ErrNotExist
				}
				return []byte(tc.args), nil
			}
			probe := func(_ context.Context, socket string, pid int) bool {
				if tc.args == previous || socket != agentSocket || pid != 843 {
					t.Fatal("wrong private health probe")
				}
				return tc.reply
			}
			if serviceAgentIdle(t.Context(), 843, run, read, probe) != tc.want {
				t.Fatal("invalid idle decision")
			}
		})
	}
}

func TestUpdateSocketProtocolAndInterruption(t *testing.T) {
	token := strings.Repeat("a", 64)
	for _, line := range []string{"1.2.3", "desktop 1.2.3", "titanx 1.2.3"} {
		if r, e := parse(line); e != nil || r.line() != line {
			t.Errorf("valid command %q", line)
		}
	}
	for _, line := range []string{"", "latest", "web 1.2.3", "web-rollback 1.2.3 " + token, "desktop 2.0.1 --force", "web-rollback 1.2.3", "web-rollback 1.2.3 " + strings.ToUpper(token), "web 1.2.3\n", "agent 1.0.0", "0.2.0;echo"} {
		if _, e := parse(line); e == nil {
			t.Errorf("accepted %q", line)
		}
	}
	s := &Service{statusPath: filepath.Join(t.TempDir(), "status.json"), setupErr: errInstallation}
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan error)
	go func() { done <- s.serve(t.Context(), server) }()
	client.SetDeadline(time.Now().Add(2 * time.Second))
	if _, e := io.WriteString(client, "desktop 1.2.3\n"); e != nil {
		t.Fatal(e)
	}
	r := bufio.NewReader(client)
	if _, e := os.Stat(s.statusPath); e == nil {
		// The status may already have been written even before reading the ack.
		if child(s.Receipt(false), "update_install_status")["state"] != "downloading" {
			t.Fatal("unexpected pre-ack state")
		}
	}
	ack, e := r.ReadString('\n')
	if e != nil || ack != "accepted\n" {
		t.Fatal("missing ack", e)
	}
	if e = <-done; !errors.Is(e, errInstallation) {
		t.Fatal(e)
	}
	if child(s.Receipt(false), "update_install_failure")["error"] != nil || child(s.Receipt(true), "update_install_failure")["component"] != "desktop" {
		t.Fatal("receipt privacy or component")
	}
	for _, kind := range []string{"web", "web-rollback"} {
		if e = s.Request(t.Context(), kind, "1.2.4"); e != errInput {
			t.Fatal("retired request", e)
		}
		if e = s.record(request{kind: kind, version: "1.2.4"}, "installing", nil); e != nil {
			t.Fatal(e)
		}
		if s.interrupted() != nil || len(s.Receipt(true)) != 0 || readObject(s.statusPath, 4096)["state"] != "installing" {
			t.Fatal("retired receipt must be ignored and left intact")
		}
	}
	req := request{version: "1.2.4"}
	if s.record(req, "installing", nil) != nil || s.interrupted() != nil {
		t.Fatal("failed to record interruption")
	}
	failure := child(s.Receipt(true), "update_install_failure")
	if failure["version"] != "1.2.4" || failure["error"] != errInterrupted.Error() {
		t.Fatal(failure)
	}
	if s.record(req, "installed", nil) != nil || s.interrupted() != nil || child(s.Receipt(false), "update_install_status")["state"] != "installed" {
		t.Fatal("post-stop overwrote success")
	}
}

type mockChannel struct{ internal bool }

func (c mockChannel) Internal() bool { return c.internal }
func (c mockChannel) Download(_ context.Context, p artifact, dst io.Writer) error {
	_, e := io.WriteString(dst, p.Name)
	return e
}
func TestUpdateDebValidation(t *testing.T) {
	s := &Service{Platform: "linux", Root: t.TempDir(), temporary: t.TempDir(), Version: "1.9.0", thin: true}
	expected := map[string]string{"Package": "decklab-desktop", "Version": "1.9.0", "Architecture": "amd64", "DeckLab-Edition": "community"}
	calls := 0
	s.run = func(_ context.Context, path string, args ...string) (string, error) {
		switch path {
		case "/usr/bin/dpkg-query":
			if args[2] != "decklab-station" {
				t.Fatal("wrong profile")
			}
			return s.Version, nil
		case "/usr/bin/dpkg-deb":
			if args[0] != "-f" || !strings.HasPrefix(args[1], s.temporary+string(filepath.Separator)) {
				t.Fatal("unexpected package inspection")
			}
			return expected[args[2]], nil
		case "/usr/bin/apt-get":
			if !slices.Contains(args, "--no-remove") || !regular(args[len(args)-1]) {
				t.Fatal("unsafe install")
			}
			calls++
			return "", nil
		}
		t.Fatalf("unexpected %s", path)
		return "", errUnavailable
	}
	r := request{kind: "desktop", version: s.Version}
	p := packages{source: mockChannel{}, main: artifact{Name: "decklab-desktop_1.9.0_amd64.deb"}}
	install := func() error { return s.installDeb(t.Context(), r, p, func() error { return nil }, true) }
	for key, value := range expected {
		expected[key] = "mismatch"
		if !errors.Is(install(), errVersion) || calls != 0 {
			t.Fatal("unsafe package accepted", key)
		}
		expected[key] = value
	}
	if install() != nil || calls != 1 {
		t.Fatal("verified addon failed")
	}
	if entries, e := os.ReadDir(s.temporary); e != nil || len(entries) != 0 {
		t.Fatal("stale downloads")
	}
	if !stationrelease.Newer("1.10.0", "1.9.0") || stationrelease.Newer("1.2.3a", "1.2.3") {
		t.Fatal("release ordering")
	}
}
func TestUpdateAptMigration(t *testing.T) {
	for _, trial := range []struct {
		plan  string
		allow bool
	}{
		{"Remv decklab-station:amd64 [1.0.0]\nRemv decklab-desktop", true},
		{"Remv decklab-desktop", false},
		{"Remv decklab-station\nPurg decklab-desktop", false},
		{"Remv decklab-station\nRemv unrelated", false},
	} {
		installed := false
		s := Service{run: func(_ context.Context, path string, args ...string) (string, error) {
			if path != "/usr/bin/apt-get" || !slices.Contains(args, "--no-purge") {
				t.Fatal("unexpected command")
			}
			if slices.Contains(args, "-s") {
				return trial.plan, nil
			}
			installed = true
			return "", nil
		}}
		e := s.applyDeb(t.Context(), []string{"fixture.deb"}, true)
		if installed != trial.allow || (e == nil) != trial.allow {
			t.Fatal(trial, e)
		}
	}
}
func TestUpdateCLIRejectsInvalidInput(t *testing.T) {
	if err := Run([]string{"update-web", "--help"}, "", ""); err != errInput {
		t.Fatal("accepted retired command", err)
	}
	for _, name := range []string{"bad", "1.0", "1.2.3; echo", "v1.2.3"} {
		if e := (&Service{}).cli(t.Context(), []string{name}, io.Discard); e == nil {
			t.Fatal("accepted bad version")
		}
	}
}

func TestPackageFailureReceipt(t *testing.T) {
	s := &Service{statusPath: filepath.Join(t.TempDir(), "status.json")}
	for _, tt := range []struct{ option, err, want, phase string }{
		{"--download-only", "Could not get lock", "被占用", "准备依赖"},
		{"--download-only", "Temporary failure resolving", "DNS", "准备依赖"},
		{"-s", "Unmet dependencies", "依赖未满足", "模拟安装"},
		{"Dir::Bin::Methods=/private-fixture/", "The method driver /private-fixture/http could not be found.", "本地依赖缓存", "从缓存安装"},
		{"Dir::Bin::Methods=/private-fixture/", "dpkg was interrupted", "dpkg --audit", "从缓存安装"},
		{"install", "No space left on device", "磁盘空间不足", "安装"},
		{"install", "Sub-process /usr/bin/dpkg returned an error code", "term.log", "安装"},
		{"install", "unknown", "本机软件包日志", "安装"},
	} {
		err := packageError("apt-get", []string{tt.option, "private-fixture"}, 100, []byte("private-fixture"), []byte(tt.err+" private-fixture"))
		if !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), tt.phase) || strings.Contains(err.Error(), "private-fixture") {
			t.Fatal(tt, err)
		}
		if e := s.record(request{version: "1.2.3"}, "failed", err); e != nil {
			t.Fatal(e)
		}
		failed := child(s.Receipt(true), "update_install_failure")
		if failed["error"] != err.Error() || failed["exit_code"] != json.Number("100") || child(s.Receipt(false), "update_install_failure")["error"] != nil {
			t.Fatal(failed)
		}
	}
	// Invalid flags fail during option parsing, without reading or changing packages.
	if _, statErr := os.Stat("/usr/bin/apt-get"); os.IsNotExist(statErr) {
		return
	}
	_, err := execute(t.Context(), "/usr/bin/apt-get", "--decklab-invalid-option")
	var f *packageFailure
	if !errors.As(err, &f) || f.code != 100 || strings.Contains(err.Error(), "--decklab") {
		t.Fatal(err)
	}
}
