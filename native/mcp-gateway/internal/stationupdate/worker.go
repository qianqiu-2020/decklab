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
	"slices"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationrelease"
)

type request struct {
	kind, version string
	prepare       bool
}

func inProgress(state string) bool {
	return state == "preparing" || state == "downloading" || state == "installing"
}
func (r request) initial() string {
	if r.prepare {
		return "preparing"
	}
	return "downloading"
}

func parse(line string) (request, error) {
	var r request
	parts := strings.Split(line, " ")
	switch len(parts) {
	case 1:
		r.version = line
	case 2:
		r.kind, r.version = parts[0], parts[1]
		switch r.kind {
		case "prepare":
			r.kind, r.prepare = "", true
		case "desktop", "titanx":
		default:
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
	} else if r.prepare {
		text = "prepare " + text
	}
	return text
}
func (s *Service) Request(ctx context.Context, kind, version string) error {
	return s.request(ctx, request{kind: kind, version: version})
}
func (s *Service) Prepare(ctx context.Context, version string) error {
	if s.cache == "" {
		return errUnavailable
	}
	return s.request(ctx, request{version: version, prepare: true})
}
func (s *Service) request(ctx context.Context, req request) error {
	if parsed, e := parse(req.line()); e != nil || parsed != req {
		return errInput
	}
	if !s.Available() {
		return errUnavailable
	}
	m := child(s.Receipt(false), "update_install_status")
	if inProgress(get(m, "state")) {
		return errBusy
	}
	if req.kind != "" && (req.version != s.Version || !s.Needed(req.kind)) {
		return errComponent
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
	if n, err := io.WriteString(c, req.line()+"\n"); err != nil {
		if n > 0 {
			return ErrUnconfirmed
		}
		return errUnavailable
	}
	reply, e := bufio.NewReader(io.LimitReader(c, 32)).ReadString('\n')
	if e != nil || reply != "accepted\n" {
		return ErrUnconfirmed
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
	if e := s.record(req, req.initial(), nil); e != nil {
		return e
	}
	ack()
	return s.finish(ctx, req)
}

func (s *Service) finish(ctx context.Context, req request) error {
	mark := func() error { return s.record(req, "installing", nil) }
	if e := s.installPackages(ctx, req, mark, true); e != nil {
		return errors.Join(e, s.record(req, "failed", e))
	}
	if req.prepare {
		return s.record(req, "prepared", nil)
	}
	err := s.record(req, "installed", nil)
	if req.kind == "" {
		s.prunePrepared(nil)
	}
	return err
}

type command func(context.Context, string, ...string) (string, error)

type packageFailure struct {
	code    int
	message string
}

func (e *packageFailure) Error() string { return e.message }

// The worker error goes both to the journal and to the owner's receipt.
// Neither may contain repository URLs, credentials or maintainer script output.
func packageError(name string, args []string, code int, stdout, stderr []byte) error {
	cached := slices.ContainsFunc(args, func(s string) bool { return strings.HasPrefix(s, aptMethodsOption) })
	phase := "安装"
	switch {
	case slices.Contains(args, "-s"):
		phase = "模拟安装"
	case slices.Contains(args, "--download-only"):
		phase = "准备依赖"
	case cached:
		phase = "从缓存安装"
	}
	log := strings.ToLower(string(stderr) + "\n" + string(stdout))
	has := func(part string) bool { return strings.Contains(log, part) }
	reason := "请查看本机软件包日志"
	switch {
	case has("could not get lock"), has("unable to acquire the dpkg frontend lock"), has("unable to lock"), has("database lock was locked"):
		reason = "软件包管理器被占用，请等其他安装或更新结束"
	case has("dpkg was interrupted"):
		reason = "上次安装中断，请在本机运行 sudo dpkg --audit 检查"
	case has("no space left"), has("not enough free space"):
		reason = "磁盘空间不足，请检查系统盘和软件包缓存"
	case has("read-only file system"):
		reason = "文件系统为只读，请检查系统盘"
	case cached && (has("method driver") || has("failed to fetch") || has("unable to fetch some archives") || has("archives missing")):
		reason = "本地依赖缓存不完整，请重新准备更新"
	case has("could not resolve"), has("temporary failure resolving"):
		reason = "无法解析软件源地址，请检查本机 DNS"
	case has("certificate verification failed"), has("certificate verify failed"):
		reason = "软件源证书校验失败，请检查系统时间和证书"
	case has("failed to fetch"), has("unable to fetch some archives"):
		reason = "无法下载依赖，请检查软件源和网络"
	case has("packages need to be removed"):
		reason = "升级需要移除其他软件包，已停止安装"
	case has("unmet dependencies"), has("held broken packages"), has("dependency problems"), has("dependencies prevent"):
		reason = "软件包依赖未满足，请检查本机软件源和依赖版本"
	case has("post-installation script"), has("pre-installation script"), has("sub-process /usr/bin/dpkg"):
		reason = "软件包安装出错，请查看 /var/log/apt/term.log 和 /var/log/dpkg.log"
	}
	return &packageFailure{code, fmt.Sprintf("%s %s失败（退出码 %d），%s", name, phase, code, reason)}
}

func execute(ctx context.Context, path string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "DEBIAN_FRONTEND=noninteractive", "LC_ALL=C"}
	output, e := cmd.Output()
	if e != nil {
		if path == "/usr/bin/apt-get" || path == "/usr/bin/dpkg" && slices.Contains(args, "-i") {
			if ex, ok := e.(*exec.ExitError); ok && ex.ExitCode() > 0 {
				return "", packageError(filepath.Base(path), args, ex.ExitCode(), output, ex.Stderr)
			}
		}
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
	return AgentIdleReply(resp, pid)
}

// The Linux updater and Windows supervisor must both confirm the expected
// Agent process. An old or incomplete health response cannot authorize a stop.
func AgentIdleReply(resp *http.Response, pid int) bool {
	if pid <= 0 {
		return false
	}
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
	return s.acquireLease(ctx, func(check context.Context) bool { return s.agentIdle(check, agentSocket) })
}

func (s *Service) acquireLease(ctx context.Context, idle func(context.Context) bool) (net.Conn, error) {
	c, e := connect(ctx, s.collector)
	if e != nil {
		return nil, e
	}
	denied := UpdateBlocker(nil)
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
	result := decode(b)
	if e != nil || reply.StatusCode != 200 || result["ok"] != true {
		c.Close()
		if e == nil && reply.StatusCode == http.StatusLocked {
			return nil, UpdateBlocker(result)
		}
		return nil, denied
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !idle(check) {
		c.Close()
		return nil, errors.New("设备助手或图形用例仍在运行，请结束后再升级")
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}
func (s *Service) installPackages(ctx context.Context, req request, mark func() error, online bool) error {
	if s.Platform == "darwin" {
		// macOS swaps the complete user installation via its own lifecycle.
		return errUnavailable
	}
	p, e := s.resolveInstall(ctx, req)
	if e != nil {
		return e
	}
	if s.Platform == "windows" {
		if req.prepare {
			return s.prepareWindows(ctx, req, p)
		}
		return s.installWindows(ctx, req, p, mark, online)
	}
	if s.pacman {
		return s.installPacman(ctx, req, p, mark, online)
	}
	return s.installDeb(ctx, req, p, mark, online)
}

func (s *Service) installDeb(ctx context.Context, req request, p packages, mark func() error, lease bool) error {
	if req.prepare && (!lease || req.kind != "") {
		return errInput
	}
	onlinePackage := lease && req.kind == ""
	base := "decklab"
	if s.thin {
		base += "-station"
	}
	current, e := s.run(ctx, "/usr/bin/dpkg-query", "-W", "-f=${Version}", base)
	if e != nil {
		return e
	}
	if s.localBase != "" && current != s.Version {
		return errVersion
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
		path, e := s.downloadPackage(ctx, dir, p, item, onlinePackage)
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
	if onlinePackage && len(files) == 1 {
		// Keep dependency downloads outside the collector and Agent gates.
		// A changed migration plan must pass the same checks at cutover.
		if e = s.aptDeb(ctx, files[0], migrate, "--download-only"); e != nil {
			return e
		}
	}
	if req.prepare {
		return s.savePrepared(dir, items)
	}
	// The Agent checks this state before admitting writes. Publish it before
	// probing for idle so the probe cannot race another Agent request.
	if e = mark(); e != nil {
		return e
	}
	if onlinePackage {
		c, e := s.lease(ctx)
		if e != nil {
			return e
		}
		defer c.Close()
		if len(files) == 1 {
			return s.installCachedDeb(ctx, files[0], migrate)
		}
	}
	return s.applyDeb(ctx, files, migrate)
}

const aptMethodsOption = "Dir::Bin::Methods="

// --no-download also disables APT's acquisition of the verified local .deb.
// Allow local files and already cached dependencies during the cutover, but
// never fetch a missing dependency over the network while holding the lease.
func (s *Service) installCachedDeb(ctx context.Context, file string, migrate bool) error {
	// installDeb owns this private temporary directory and removes it on return.
	methods := filepath.Join(filepath.Dir(file), "methods")
	if err := os.Mkdir(methods, 0700); err != nil {
		return errors.New("无法创建 APT 本地安装目录")
	}
	for _, name := range []string{"file", "copy"} {
		if err := os.Symlink("/usr/lib/apt/methods/"+name, filepath.Join(methods, name)); err != nil {
			return errors.New("无法配置 APT 本地安装方式")
		}
	}
	return s.aptDeb(ctx, file, migrate, "-o", aptMethodsOption+methods+"/")
}

func (s *Service) applyDeb(ctx context.Context, files []string, migrate bool) error {
	if len(files) > 1 {
		_, e := s.run(ctx, "/usr/bin/dpkg", append([]string{"-i"}, files...)...)
		return e
	}
	return s.aptDeb(ctx, files[0], migrate)
}

func (s *Service) aptDeb(ctx context.Context, file string, migrate bool, options ...string) error {
	apt := []string{"-y", "--no-remove", "--no-install-recommends", "-o", "Dpkg::Options::=--force-confold"}
	if migrate {
		apt[1] = "--no-purge"
		plan, e := s.run(ctx, "/usr/bin/apt-get", append(apt, "-s", "install", file)...)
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
	apt = append(apt, options...)
	_, e := s.run(ctx, "/usr/bin/apt-get", append(apt, "install", file)...)
	return e
}
