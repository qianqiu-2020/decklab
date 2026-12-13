package stationupdate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationrelease"
)

type request struct{ kind, version, token string }

func parse(line string) (request, error) {
	var r request
	parts := strings.Split(line, " ")
	switch len(parts) {
	case 1:
		r.version = line
	case 2:
		r.kind, r.version = parts[0], parts[1]
		switch r.kind {
		case "desktop", "titanx", "web":
		default:
			return request{}, errInput
		}
	case 3:
		r.kind, r.version, r.token = parts[0], parts[1], parts[2]
		if r.kind != "web-rollback" || !digestPattern.MatchString(r.token) {
			return request{}, errInput
		}
	default:
		return request{}, errInput
	}
	if !stationrelease.ValidVersion(r.version) {
		return request{}, errInput
	}
	return r, nil
}
func (r request) line() string {
	text := r.version
	if r.kind != "" {
		text = r.kind + " " + text
	}
	if r.token != "" {
		text += " " + r.token
	}
	return text
}
func (s *Service) Request(ctx context.Context, kind, version, token string) error {
	req := request{kind, version, token}
	if parsed, e := parse(req.line()); e != nil || parsed != req {
		return errInput
	}
	if !s.Available() {
		return errUnavailable
	}
	m := child(s.Receipt(false), "update_install_status")
	if m["state"] == "downloading" || m["state"] == "installing" {
		return errBusy
	}
	switch kind {
	case "desktop", "titanx":
		if version != s.Version || !s.Needed(kind) {
			return errComponent
		}
	case "web-rollback":
		offer := s.Rollback()
		if offer["version"] != version || offer["token"] != token {
			return errVersion
		}
	case "web":
		if !s.WebSupported() {
			return errVersion
		}
	}
	return s.submit(ctx, req)
}

func connect(ctx context.Context, path string) (net.Conn, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, e := d.DialContext(ctx, "unix", path)
	if e != nil {
		return nil, errUnavailable
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	return c, nil
}
func (s *Service) submitLinux(ctx context.Context, req request) error {
	c, e := connect(ctx, s.socket)
	if e != nil {
		return e
	}
	defer c.Close()
	if _, e = io.WriteString(c, req.line()+"\n"); e != nil {
		return errUnavailable
	}
	reply, e := bufio.NewReader(io.LimitReader(c, 32)).ReadString('\n')
	if e != nil || reply != "accepted\n" {
		return errors.New("未收到更新回执，请先检查安装状态")
	}
	return nil
}
func (s *Service) serve(ctx context.Context, c net.Conn) error {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	line, e := bufio.NewReader(io.LimitReader(c, 112)).ReadString('\n')
	if e != nil {
		return errInput
	}
	req, e := parse(strings.TrimSuffix(line, "\n"))
	if e != nil {
		return e
	}
	return s.install(ctx, req, func() {
		// The installer survives a lost acknowledgement or Web restart.
		_, _ = io.WriteString(c, "accepted\n")
		_ = c.Close()
	})
}
func (s *Service) install(ctx context.Context, req request, ack func()) error {
	state := "downloading"
	if req.kind == "web-rollback" {
		state = "installing"
	}
	if e := s.record(req, state, nil); e != nil {
		return e
	}
	ack()
	mark := func() error { return s.record(req, "installing", nil) }
	var e error
	if req.kind == "web" || req.kind == "web-rollback" {
		_, e = s.activateWeb(ctx, req, "", "", mark)
	} else {
		e = s.installPackages(ctx, req, mark, true)
	}
	if e != nil {
		return errors.Join(e, s.record(req, "failed", e))
	}
	return s.record(req, "installed", nil)
}

type command func(context.Context, string, ...string) (string, error)

func execute(ctx context.Context, path string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "DEBIAN_FRONTEND=noninteractive", "LC_ALL=C"}
	output, e := cmd.Output()
	if e != nil {
		return "", fmt.Errorf("系统更新命令 %s 失败，请查看本机日志", filepath.Base(path))
	}
	return strings.TrimSpace(string(output)), nil
}

const agentSocket = "/run/decklab-agent-runner/control.sock"

// A busy .185 runner can survive installation until the next safe restart.
// Only that package's exact Unix launch command may use the old thread count.
func CheckAgentIdle(socket string, pid int) bool {
	return checkAgentIdle(context.Background(), socket, pid, execute)
}

func checkAgentIdle(parent context.Context, socket string, pid int, run command) bool {
	if pid < 1 || !filepath.IsAbs(socket) {
		return false
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	if socket != agentSocket {
		return nativeAgentIdle(ctx, socket, pid)
	}
	return serviceAgentIdle(ctx, pid, run, os.ReadFile, nativeAgentIdle)
}

func serviceAgentIdle(ctx context.Context, pid int, run command, readFile func(string) ([]byte, error), native func(context.Context, string, int) bool) bool {
	property := func(name, want string) bool {
		value, err := run(ctx, "/usr/bin/systemctl", "show", "decklab-agent-runner.service", "-p", name, "--value")
		return err == nil && value == want
	}
	id := strconv.Itoa(pid)
	if !property("MainPID", id) {
		return false
	}
	args, err := readFile("/proc/" + id + "/cmdline")
	if err != nil || len(args) == 0 {
		return false
	}
	const legacy = "/usr/bin/python3\x00-m\x00decklab_core.control_server\x00--serve-agent\x00" + agentSocket + "\x00"
	if string(args) == legacy {
		return property("TasksCurrent", "1") && property("MainPID", id)
	}
	return native(ctx, agentSocket, pid) && property("MainPID", id)
}

func nativeAgentIdle(ctx context.Context, socket string, pid int) bool {
	tr := &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 4096,
		DialContext: func(c context.Context, _, _ string) (net.Conn, error) { return connect(c, socket) }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1025))
	if err != nil || len(b) > 1024 || resp.StatusCode != http.StatusOK {
		return false
	}
	data := decode(b)
	return data["ok"] == true && data["role"] == "agent" &&
		data["pid"] == json.Number(strconv.Itoa(pid)) && data["idle"] == true
}

func (s *Service) agentIdle(ctx context.Context, socket string) bool {
	value, err := s.run(ctx, "/usr/bin/systemctl", "show", "decklab-agent-runner.service", "-p", "MainPID", "--value")
	pid, parseErr := strconv.Atoi(value)
	return err == nil && parseErr == nil && (pid == 0 || checkAgentIdle(ctx, socket, pid, s.run))
}

func (s *Service) lease(ctx context.Context) (net.Conn, error) {
	c, e := connect(ctx, s.collector)
	if e != nil {
		return nil, e
	}
	denied := errors.New("采集器仍在使用，请结束任务或释放占用后重试")
	if _, e = io.WriteString(c, "GET /api/local-update-lease HTTP/1.0\r\n\r\n"); e != nil {
		c.Close()
		return nil, denied
	}
	reply, e := http.ReadResponse(bufio.NewReader(io.LimitReader(c, 8192)), nil)
	if e != nil {
		c.Close()
		return nil, denied
	}
	b, e := io.ReadAll(io.LimitReader(reply.Body, 4096))
	reply.Body.Close()
	if e != nil || reply.StatusCode != 200 || decode(b)["ok"] != true {
		c.Close()
		return nil, denied
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !s.agentIdle(check, agentSocket) {
		c.Close()
		return nil, errors.New("设备助手或图形用例仍在运行，请结束后再升级")
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}
func (s *Service) installPackages(ctx context.Context, req request, mark func() error, online bool) error {
	p, e := s.resolveInstall(ctx, req)
	if e != nil {
		return e
	}
	if s.Platform == "windows" {
		return s.installWindows(ctx, req, p, mark, online)
	}
	return s.installDeb(ctx, req, p, mark, online)
}

func (s *Service) installDeb(ctx context.Context, req request, p packages, mark func() error, lease bool) error {
	base := "decklab"
	if s.thin {
		base += "-station"
	}
	current, e := s.run(ctx, "/usr/bin/dpkg-query", "-W", "-f=${Version}", base)
	if e != nil {
		return e
	}
	migrate := s.thin && req.kind == "" && p.main.Name == filename("linux", "", req.version)
	items := []artifact{p.main}
	names := []string{base}
	if req.kind != "" {
		if req.kind != "desktop" && req.kind != "titanx" || !s.thin || current != req.version || s.Version != req.version {
			return errVersion
		}
		names[0] = "decklab-" + req.kind
	} else {
		if _, e = s.run(ctx, "/usr/bin/dpkg", "--compare-versions", req.version, "gt", current); e != nil {
			return errVersion
		}
		if migrate {
			names[0] = "decklab"
		} else if s.thin {
			if s.Installed("titanx") {
				items = append([]artifact{p.titanx}, items...)
				names = append([]string{"decklab-titanx"}, names...)
			}
			if s.Installed("desktop") {
				items = append(items, p.desktop)
				names = append(names, "decklab-desktop")
			}
		}
	}
	edition := "community"
	if p.source.Internal() {
		edition = "internal"
	}
	dir, e := os.MkdirTemp(s.temporary, "decklab-update-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	files := []string{}
	for i, item := range items {
		name := names[i]
		if item.Name != name+"_"+req.version+"_amd64.deb" || name == "decklab-titanx" && edition != "internal" {
			return errVersion
		}
		path, e := p.download(ctx, dir, item)
		if e != nil {
			return e
		}
		for _, field := range [][2]string{{"Package", name}, {"Version", req.version}, {"Architecture", "amd64"}, {"DeckLab-Edition", edition}} {
			actual, e := s.run(ctx, "/usr/bin/dpkg-deb", "-f", path, field[0])
			if e != nil || actual != field[1] {
				return errVersion
			}
		}
		files = append(files, path)
	}
	if e = mark(); e != nil {
		return e
	}
	if lease && req.kind == "" {
		c, e := s.lease(ctx)
		if e != nil {
			return e
		}
		defer c.Close()
	}
	return s.applyDeb(ctx, files, migrate)
}
func (s *Service) applyDeb(ctx context.Context, files []string, migrate bool) error {
	if len(files) > 1 {
		_, e := s.run(ctx, "/usr/bin/dpkg", append([]string{"-i"}, files...)...)
		return e
	}
	apt := []string{"-y", "--no-remove", "--no-install-recommends", "-o", "Dpkg::Options::=--force-confold"}
	if migrate {
		apt[1] = "--no-purge"
		plan, e := s.run(ctx, "/usr/bin/apt-get", append(apt, "-s", "install", files[0])...)
		if e != nil {
			return e
		}
		unsafe := errors.New("APT 迁移计划与预期不同，请检查待移除的软件包")
		station := false
		for line := range strings.SplitSeq(plan, "\n") {
			parts := strings.Fields(line)
			if len(parts) == 0 {
				continue
			}
			if parts[0] == "Purg" {
				return unsafe
			}
			if parts[0] != "Remv" {
				continue
			}
			if len(parts) < 2 {
				return unsafe
			}
			pkg, _, _ := strings.Cut(parts[1], ":")
			switch pkg {
			case "decklab-station":
				station = true
			case "decklab-desktop", "decklab-titanx":
			default:
				return unsafe
			}
		}
		if !station {
			return unsafe
		}
	}
	_, e := s.run(ctx, "/usr/bin/apt-get", append(apt, "install", files[0])...)
	return e
}
