package stationupdate

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/hostsetup"
	"decklab/mcp-gateway/internal/stationconfig"
	"golang.org/x/sys/unix"
)

func assetDirectory(string) (string, error) { return "/var/lib/decklab-web-assets", nil }
func trusted(path string, dir bool, owner int) error {
	fi, e := os.Lstat(path)
	if e != nil {
		return e
	}
	if dir != fi.IsDir() || !dir && !fi.Mode().IsRegular() || fi.Mode().Perm()&0022 != 0 || int(fi.Sys().(*syscall.Stat_t).Uid) != owner {
		return errSlot
	}
	return nil
}
func writable(path string) bool { return unix.Access(path, unix.W_OK) == nil }
func (s *Service) available() bool {
	fi, e := os.Lstat(s.socket)
	return e == nil && fi.Mode()&os.ModeSocket != 0 && fi.Sys().(*syscall.Stat_t).Uid == 0 && writable(s.socket)
}
func (s *Service) submit(ctx context.Context, r request) error { return s.submitLinux(ctx, r) }
func (s *Service) installWindows(context.Context, request, packages, func() error, bool) error {
	return errUnavailable
}
func (s *Service) WebStatus() string {
	if s.Available() && s.WebSupported() {
		return "ready"
	}
	return "unavailable"
}
func (s *Service) PackageAllowed() bool { return s != nil && s.Available() }
func privileged() bool                  { return os.Geteuid() == 0 }

func (s *Service) pid(ctx context.Context, unit string) (int, error) {
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, e := s.run(check, "/usr/bin/systemctl", "show", "-p", "MainPID", "--value", unit)
	if e != nil {
		return 0, e
	}
	if out == "" {
		return 0, nil
	}
	return strconv.Atoi(out)
}
func procAddr(addr *net.TCPAddr, v6 bool) string {
	ip := addr.IP.To4()
	if v6 {
		ip = addr.IP.To16()
	}
	if ip == nil {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(ip); i += 4 {
		fmt.Fprintf(&b, "%08X", binary.NativeEndian.Uint32(ip[i:i+4]))
	}
	fmt.Fprintf(&b, ":%04X", addr.Port)
	return b.String()
}

// Check the exact accepted socket before sending any local authorization.
// A listener on the same port after a restart is not sufficient.
func peerAccepted(proc string, c net.Conn) bool {
	for _, table := range []string{"tcp", "tcp6"} {
		remote, local := procAddr(c.RemoteAddr().(*net.TCPAddr), table == "tcp6"), procAddr(c.LocalAddr().(*net.TCPAddr), table == "tcp6")
		if remote == "" || local == "" {
			continue
		}
		f, e := os.Open(filepath.Join(proc, "net", table))
		if e != nil {
			continue
		}
		lines := bufio.NewScanner(f)
		inode := ""
		for lines.Scan() {
			fields := strings.Fields(lines.Text())
			if len(fields) > 9 && fields[1] == remote && fields[2] == local && fields[3] == "01" && fields[9] != "0" {
				inode = fields[9]
				break
			}
		}
		f.Close()
		if inode == "" {
			continue
		}
		dir := filepath.Join(proc, "fd")
		entries, _ := os.ReadDir(dir)
		for _, fd := range entries {
			link, e := os.Readlink(filepath.Join(dir, fd.Name()))
			if e == nil && link == "socket:["+inode+"]" {
				return true
			}
		}
	}
	return false
}

type webProbe struct{ addr, token string }

func localProbe() (webProbe, error) {
	env, e := hostsetup.ReadEnvironment("/etc/decklab/decklab.env")
	if e != nil {
		return webProbe{}, errInstallation
	}
	base := env["BASE"]
	if base == "" {
		base = "/data/decklab-data"
	}
	record, e := stationconfig.Saved(stationconfig.Path(base))
	if e != nil {
		return webProbe{}, errInstallation
	}
	for k, v := range child(record, "environment") {
		if value, ok := v.(string); ok {
			env[k] = value
		}
	}
	bind, port := env["BIND"], env["PORT"]
	switch bind {
	case "", "0.0.0.0", "localhost":
		bind = "127.0.0.1"
	case "::":
		bind = "::1"
	}
	if port == "" {
		port = "8898"
	}
	p, e := strconv.Atoi(port)
	addr := net.ParseIP(bind)
	if addr == nil || e != nil || p < 1 || p > 65535 {
		return webProbe{}, errInstallation
	}
	l, e := net.ListenTCP("tcp", &net.TCPAddr{IP: addr})
	if e != nil {
		return webProbe{}, errInstallation
	}
	l.Close()
	return webProbe{net.JoinHostPort(bind, port), env["AUTH_TOKEN"]}, nil
}

type probeResponse struct {
	body       []byte
	redirected bool
	etag       string
}

func (p webProbe) read(ctx context.Context, pid int, method, path string, max int64) probeResponse {
	if pid <= 0 {
		return probeResponse{}
	}
	d := net.Dialer{Timeout: time.Second}
	c, e := d.DialContext(ctx, "tcp", p.addr)
	if e != nil {
		return probeResponse{}
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	end := time.Now().Add(500 * time.Millisecond)
	for !peerAccepted("/proc/"+strconv.Itoa(pid), c) {
		if time.Now().After(end) || ctx.Err() != nil {
			return probeResponse{}
		}
		time.Sleep(20 * time.Millisecond)
	}
	req, e := http.NewRequestWithContext(ctx, method, "http://"+p.addr+path, nil)
	if e != nil {
		return probeResponse{}
	}
	req.Header.Set("Accept-Encoding", "identity")
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	req.Close = true
	if req.Write(c) != nil {
		return probeResponse{}
	}
	res, e := http.ReadResponse(bufio.NewReader(c), req)
	if e != nil {
		return probeResponse{}
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusSeeOther {
		location := res.Header.Get("Location")
		return probeResponse{redirected: strings.HasPrefix(location, "https://") && strings.HasSuffix(location, "/index.html")}
	}
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Encoding") != "" {
		return probeResponse{}
	}
	if method == http.MethodHead {
		if res.ContentLength <= 0 || res.ContentLength > max || len(res.Header.Values("ETag")) != 1 {
			return probeResponse{}
		}
		return probeResponse{etag: res.Header.Get("ETag")}
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, max+1))
	if e != nil || int64(len(b)) > max {
		return probeResponse{}
	}
	return probeResponse{body: b}
}
func (p webProbe) healthy(ctx context.Context, pid int, target *slot, page string) bool {
	m := decode(p.read(ctx, pid, http.MethodGet, "/healthz", 16384).body)
	observed, ok := m["web_assets"]
	if !ok || m["ok"] != true || m["role"] != "control" || m["pid"] != json.Number(strconv.Itoa(pid)) || m["web_assets_supported"] != true || m["web_runtime"] != target.runtimeHash() || target.runtimeHash() != nil && m["web_runtime_supported"] != true || !reflect.DeepEqual(observed, target.component()) {
		return false
	}
	if page == "" {
		return true
	}
	index := p.read(ctx, pid, http.MethodGet, "/index.html", 2<<20)
	if !index.redirected {
		return len(index.body) > 0 && digest(index.body) == page
	}
	// A managed station redirects browser GETs to HTTPS. Never replay the
	// credential there. HEAD on the same verified listener authenticates and
	// hashes the whole file via stationweb.assetCache.serve.
	head := p.read(ctx, pid, http.MethodHead, "/index.html", 2<<20)
	return head.etag == `W/"`+page+`-identity"`
}
func (s *Service) restart(ctx context.Context) (reload, error) {
	unit := ""
	pid := 0
	for _, u := range []string{"decklab.service", "decklab-web.service"} {
		n, e := s.pid(ctx, u)
		if e != nil || n > 0 && unit != "" {
			return nil, errReady
		}
		if n > 0 {
			unit = u
			pid = n
		}
	}
	if unit == "" {
		return nil, errReady
	}
	p, e := localProbe()
	if e != nil || !p.healthy(ctx, pid, s.active, "") {
		return nil, errReady
	}
	match := func() bool {
		identity, e := Compatibility(s.Root, s.Platform)
		return e == nil && maps.Equal(identity, s.assets.identity)
	}
	return func(target *slot) error {
		if !match() {
			return errVersion
		}
		dir := s.Root
		if target != nil {
			dir = target.path
		}
		page, e := read(filepath.Join(dir, "index.html"), 2<<20)
		if e != nil || len(page) == 0 {
			return errSlot
		}
		want := digest(page)
		old, e := s.pid(ctx, unit)
		if e != nil {
			return errReady
		}
		if old > 0 && p.healthy(ctx, old, target, want) {
			return nil
		}
		run, cancel := context.WithTimeout(ctx, 25*time.Second)
		_, e = s.run(run, "/usr/bin/systemctl", "restart", unit)
		cancel()
		if e != nil {
			return errors.New("网页服务重启失败")
		}
		check, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		for check.Err() == nil {
			n, e := s.pid(check, unit)
			if e == nil && n > 0 && n != old && p.healthy(check, n, target, want) && match() {
				return nil
			}
			time.Sleep(200 * time.Millisecond)
		}
		return errReady
	}, nil
}
func quietInput() error {
	f, e := os.Open(os.DevNull)
	if e != nil {
		return e
	}
	defer f.Close()
	return unix.Dup2(int(f.Fd()), 0)
}

func launchRuntime(path string) error {
	if privileged() || os.Getuid() == 0 {
		return errRuntimeUser
	}
	return unix.Exec(path, os.Args, os.Environ())
}
