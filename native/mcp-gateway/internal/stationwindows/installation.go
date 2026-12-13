//go:build decklab_registry_slice

package stationwindows

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/strictjson"
)

type Installation struct {
	Exe, Root, Internal, Base, Static, Version string
}

func metadata(file string, max int64) record {
	st, e := os.Lstat(file)
	if e != nil || !st.Mode().IsRegular() || st.Size() > max {
		return nil
	}
	f, e := os.Open(file)
	if e != nil {
		return nil
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, max+1))
	if e != nil || int64(len(raw)) > max {
		return nil
	}
	value, e := strictjson.Decode(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
	if e != nil {
		return nil
	}
	m, _ := value.(record)
	return m
}

func packagedDefaults(root string) map[string]string {
	edition, e := os.ReadFile(filepath.Join(root, "release-edition.txt"))
	if e != nil || strings.TrimSpace(string(edition)) != "internal" {
		return nil
	}
	file := filepath.Join(root, "station-defaults.json")
	values := metadata(file, 32<<10)
	defaults := map[string]string{}
	for k, v := range values {
		str, ok := v.(string)
		if k != "DECKLAB_DEVICE_AGENT_URL" && k != "DECKLAB_IMAGE_INTERNAL_BROWSE" || !ok || str == "" || strings.ContainsRune(str, 0) {
			return nil
		}
		defaults[k] = str
	}
	return defaults
}

func Locate(exe string) (Installation, error) {
	root := filepath.Dir(exe)
	internal := filepath.Join(root, "_internal")
	base, static := os.Getenv("DECKLAB_BASE"), os.Getenv("DECKLAB_STATIC")
	if base == "" {
		base = filepath.Join(root, "data")
	}
	if static == "" {
		static = internal
	}
	base, e := filepath.Abs(base)
	if e != nil {
		return Installation{}, e
	}
	static, e = filepath.Abs(static)
	if e != nil {
		return Installation{}, e
	}
	info := metadata(filepath.Join(root, "installation.json"), 1<<20)
	version, _ := info["version"].(string)
	if raw, e := os.ReadFile(filepath.Join(root, "package-version.txt")); e == nil && len(raw) <= 128 {
		version = strings.TrimSpace(string(raw))
	}
	return Installation{exe, root, internal, base, static, version}, nil
}

// Apply defaults only at the Windows station entry point, before settings
// are opened. Private link credentials are never added to the environment.
func (p Installation) Apply() error {
	for k, v := range packagedDefaults(p.Internal) {
		if _, exists := os.LookupEnv(k); !exists {
			if e := os.Setenv(k, v); e != nil {
				return e
			}
		}
	}
	return errors.Join(os.Setenv("DECKLAB_BASE", p.Base), os.Setenv("DECKLAB_STATIC", p.Static))
}

type Options struct {
	Bind      string
	Port      int
	NoBrowser bool
	Demo      bool
}

func Parse(role string, args []string, active map[string]string, saved func(string) bool) (Options, error) {
	var o Options
	fs := flag.NewFlagSet(role, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	prefix := ""
	if role == "backend" {
		prefix = "BACKEND_"
	}
	host, port := prefix+"BIND", prefix+"PORT"
	fs.StringVar(&o.Bind, "bind", active[host], "")
	value := fs.String("port", active[port], "")
	if role == "backend" {
		fs.BoolFunc("demo", "", func(value string) error {
			if value != "true" {
				return errors.New("expected --demo")
			}
			o.Demo = true
			return nil
		})
	} else {
		fs.BoolVar(&o.NoBrowser, "no-browser", false, "")
	}
	if role == "web" {
		// The standalone Web role always requires an authenticated remote
		// backend. Accept the historical explicit flag without relaxing this.
		fs.BoolFunc("require-backend", "", func(value string) error {
			if value != "true" {
				return errors.New("expected --require-backend")
			}
			return nil
		})
	}
	if e := fs.Parse(args); e != nil {
		return o, e
	}
	if saved(host) {
		o.Bind = active[host]
	}
	if saved(port) {
		*value = active[port]
	}
	var e error
	o.Port, e = strconv.Atoi(*value)
	if fs.NArg() != 0 || e != nil || o.Port < 0 || o.Port > 65535 || net.ParseIP(o.Bind) == nil {
		return o, errors.New("invalid station address or port")
	}
	if role == "web" && active["BACKEND_URL"] == "" || role != "web" && active["BACKEND_URL"] != "" {
		return o, errors.New("select the Web role only with a configured remote backend")
	}
	return o, nil
}

// Reserve all three ports simultaneously to avoid selecting the same one
// twice. Children re-bind before reporting ready. A race with another process
// is a startup error, never grounds to send it credentials.
func (o Options) Prepare() (Bootstrap, error) {
	ports := []int{}
	for _, addr := range []string{net.JoinHostPort(o.Bind, strconv.Itoa(o.Port)), "127.0.0.1:0", "127.0.0.1:0"} {
		l, e := net.Listen("tcp", addr)
		if e != nil {
			return Bootstrap{}, e
		}
		defer l.Close()
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	if ports[0] == ports[1] || ports[0] == ports[2] {
		return Bootstrap{}, errors.New("overlapping station ports")
	}
	return NewRun(o.Bind, ports[0], ports[1], ports[2])
}

// Existing registry and legacy audit settings still take precedence in OpenRegistry.
func (p Installation) PerBoardAudit() bool {
	return metadata(filepath.Join(p.Root, "installation.json"), 1<<20)["terminal_audit_default"] == "per-board-fresh"
}
