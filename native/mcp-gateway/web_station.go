//go:build decklab_registry_slice

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/hostsetup"
	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationweb"
	"decklab/mcp-gateway/internal/strictjson"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func init() {
	if runtime.GOOS == "windows" {
		return
	} // Only the local supervisor starts Web and Agent children.
	stationWebCommand = runStationWeb
	if runtime.GOOS != "linux" {
		return
	}
	stationUpdateCommand = func(args []string) error {
		return stationweb.RunUpdate(args, "/usr/lib/decklab", os.Getenv("DECKLAB_BASE"))
	}
	stationTitanXCommand = stationweb.TitanXCommand
}

func nativeTool(name string) bool {
	if boardQueries[name] != nil || stationapi.ChannelTool(name) || stationapi.IsAction(name) || stationapi.TitanXTool(name) || stationapi.CaseTool(name) || stationapi.AgentTool(name) || stationapi.VisualTool(name) || stationapi.DesktopTool(name) || stationapi.FlashTool(name) {
		return true
	}
	switch name {
	case "list_devices", "get_capabilities", "compare_boots", "get_usb_diagnostics", "get_task", "list_tasks", "list_control_slots", "scan_home_assistant_slots", "enter_bound_board_download", "verify_control_slot", "control_serial_slot", "identify_board_at_control_slot", "identify_boards_at_control_slots":
		return true
	}
	return false
}

// Only expose tools implemented by this version of the station.
func nativeCatalog(file string) (catalog, error) {
	var c catalog
	invalid := errors.New("invalid station MCP catalogue")
	f, e := os.Open(file)
	if e != nil {
		return c, e
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, (4<<20)+1))
	if e != nil || len(raw) > 4<<20 {
		return c, invalid
	}
	if _, e := strictjson.Decode(raw); e != nil || json.Unmarshal(raw, &c) != nil || c.StationURL != "" || len(c.OwnerTools) == 0 || len(c.ToolExclusions) == 0 {
		return catalog{}, invalid
	}
	for _, scope := range []string{"all", "device", "connection"} {
		for _, role := range []string{"observer", "operator", "maintainer"} {
			if _, ok := c.ToolExclusions[scope+":"+role]; !ok {
				return catalog{}, invalid
			}
		}
	}
	seen := map[string]bool{}
	var tools []*mcp.Tool
	for _, t := range c.Tools {
		if t == nil || seen[t.Name] || t.Name == "" {
			return catalog{}, invalid
		}
		seen[t.Name] = true
		if nativeTool(t.Name) {
			tools = append(tools, t)
		}
	}
	for _, name := range []string{"list_devices", "get_capabilities", "get_task", "list_tasks"} {
		if !seen[name] || slices.Contains(c.OwnerTools, name) {
			return catalog{}, invalid
		}
	}
	c.Tools = tools
	return c, nil
}

func nativeWeb(cfg stationweb.Config, c catalog) (*stationweb.Server, error) {
	var handler http.Handler
	var tasks *stationTasks
	if len(c.Tools) > 0 {
		cfg.CloseMCP = func() { tasks.close() }
		cfg.MCP = func(w http.ResponseWriter, r *http.Request, caller stationweb.Caller) {
			// The public origin was checked by the same authenticated Web handler.
			// The SDK sees a private authority, for local dispatch.
			r.Host = "127.0.0.1"
			handler.ServeHTTP(w, r)
		}
	}
	s, e := stationweb.New(cfg)
	if e != nil || len(c.Tools) == 0 {
		return s, e
	}
	c.api = stationapi.InProcess(s)
	tasks = newStationTasks(c, cfg.Store.MCPTasks())
	c.tasks = tasks
	handler, e = serveCatalog(c)
	if e != nil {
		return nil, e
	}
	return s, nil
}

// Restart only once all listeners, readers and database handles of the
// previous instance have closed. A signal shutdown must not reopen them.
func serveConfigured(start func(func()) error) error {
	for {
		var restart atomic.Bool
		err := start(func() { restart.Store(true) })
		if err != nil || !restart.Load() {
			return err
		}
	}
}
func stationBindAddress(bind string) string {
	if strings.EqualFold(bind, "localhost") {
		return "127.0.0.1"
	}
	return bind
}

func runStationWeb(args []string) error {
	return serveConfigured(func(restart func()) error { return serveStationWeb(args, restart) })
}
func serveStationWeb(args []string, restart func()) error {
	return serveStationWebWith(context.Background(), args, restart, nil, nil)
}

func serveStationWebWith(parent context.Context, args []string, restart func(), configure func(*stationweb.Config) error, ready func(stationweb.Config, string) error) error {
	return serveStationWebFrom(parent, args, restart, configure, ready, stationweb.ReadConfig)
}

func serveStationWebFrom(parent context.Context, args []string, restart func(), configure func(*stationweb.Config) error, ready func(stationweb.Config, string) error, load func(string, string) (stationweb.Config, error)) error {
	flags := flag.NewFlagSet("station-web", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	base := flags.String("base", os.Getenv("DECKLAB_BASE"), "station data directory")
	root := flags.String("static", os.Getenv("DECKLAB_STATIC"), "Web assets directory")
	agentSocket := flags.String("agent-socket", "", "private agent socket")
	path := flags.String("catalog", "", "verified tool catalogue")
	bind := flags.String("bind", "127.0.0.1", "local listener address")
	port := flags.Int("port", 8898, "listener port")
	cert := flags.String("tls-cert", "", "HTTPS certificate")
	key := flags.String("tls-key", "", "HTTPS private key")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *port < 0 || *port > 65535 || *root == "" || *base == "" || (*cert == "") != (*key == "") || net.ParseIP(stationBindAddress(*bind)) == nil {
		return errors.New("invalid station-web options")
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Windows already holds the supervisor lock across all Web child restarts.
	if runtime.GOOS != "windows" {
		lock, err := stationowner.AcquireWeb(*base)
		if err != nil {
			return errors.New("cannot lock station Web settings. Check the launch directory and any running Web service or password reset")
		}
		defer lock.Close()
	}
	cfg, e := load(*base, *root)
	if e != nil {
		return e
	}
	if configure != nil {
		if e = configure(&cfg); e != nil {
			return e
		}
	}
	cfg.Settings.ValidateProfiles = stationcore.ValidateProfiles
	cfg.Settings.Restart = func() {
		if ctx.Err() == nil {
			restart()
			stop()
		}
	}
	defaults := map[string]string{}
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "port" {
			defaults["PORT"] = strconv.Itoa(*port)
		} else if f.Name == "bind" {
			defaults["BIND"] = *bind
		}
	})
	cfg.Settings.OverrideDefaults(defaults)
	env := cfg.Settings.Environment()
	if cfg.Settings.Saved("PORT") || defaults["PORT"] == "" && os.Getenv("DECKLAB_PORT") != "" {
		if *port, e = strconv.Atoi(env["PORT"]); e != nil || *port < 1 || *port > 65535 {
			return errors.New("invalid station-web port")
		}
	}
	if cfg.Settings.Saved("BIND") || defaults["BIND"] == "" && os.Getenv("DECKLAB_BIND") != "" {
		*bind = env["BIND"]
	}
	*bind = stationBindAddress(*bind)
	if net.ParseIP(*bind) == nil {
		return errors.New("invalid station-web address")
	}
	httpsBind := *bind
	platform := runtime.GOOS
	if cfg.Settings.MacPaths != nil {
		platform = "darwin"
	}
	*bind = hostnetwork.StartupBind(platform, *bind, cfg.Password != "")
	if cfg.Settings.Saved("BASE") {
		*base = env["BASE"]
	}
	installationRoot := *root
	if cfg.Updates == nil {
		executable, e := os.Executable()
		if e != nil {
			return e
		}
		stationweb.ConfigureUpdates(&cfg, filepath.Dir(executable), *base)

	}
	*root = cfg.StaticRoot
	var c catalog
	if *path != "" && env["MCP_ENABLED"] != "0" {
		c, e = nativeCatalog(*path)
		if e != nil {
			return e
		}
	}
	// Setup requires a direct loopback request. All other access stays locked.
	if *cert == "" && !net.ParseIP(*bind).IsLoopback() && cfg.Password == "" && (!cfg.RequireLogin || cfg.SavePassword == nil) {
		return errors.New("unprotected Web listener requires loopback")
	}
	listener, e := net.Listen("tcp", net.JoinHostPort(*bind, strconv.Itoa(*port)))
	if e != nil {
		return e
	}
	defer listener.Close()
	httpAddress := listener.Addr().(*net.TCPAddr)
	cfg.LocalBind, cfg.LocalPort = httpAddress.IP, httpAddress.Port
	cfg.Settings.OverrideDefaults(map[string]string{"PORT": strconv.Itoa(cfg.LocalPort)})
	var tlsConfig *tls.Config
	if *cert != "" {
		pair, e := tls.LoadX509KeyPair(*cert, *key)
		if e != nil {
			return errors.New("unable to load the Web certificate")
		}
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
		cfg.HTTPS = map[string]any{"state": "active", "port": cfg.LocalPort}
	}
	store, e := stationaccess.Open(ctx, filepath.Join(*base, "agent-grants.sqlite3"))
	if e != nil {
		return e
	}
	defer store.Close()
	cfg.Store = store
	cfg.Fleet, e = stationweb.OpenFleet(ctx, *base, installationRoot, cfg)
	if e != nil {
		return e
	}
	defer cfg.Fleet.Close()
	if cfg.Agent.Base == "" {
		if e = stationweb.ConfigureAgent(&cfg, stationweb.AgentOptions{Base: *base, Root: installationRoot, Socket: *agentSocket}); e != nil {
			return e
		}
	}
	h, e := nativeWeb(cfg, c)
	if e != nil {
		return e
	}
	defer h.CloseAgent()
	if *cert == "" {
		start := h.StartHTTPS
		if cfg.Password == "" && (platform == "windows" || platform == "darwin") {
			start = h.StartHTTPSAfterSetup
		}
		stopHTTPS := start(ctx, *base, httpsBind, env)
		defer stopHTTPS()
	}
	srv := &http.Server{Handler: h, TLSConfig: tlsConfig, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 65536, ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context { return ctx }}
	if ready != nil {
		if e = ready(cfg, *bind); e != nil {
			return e
		}
	} else if e = json.NewEncoder(os.Stdout).Encode(map[string]any{"port": cfg.LocalPort, "tools": len(c.Tools), "https": *cert != ""}); e != nil {
		return e
	}
	if ready == nil && tlsConfig == nil {
		defer hostsetup.PublishBrowser(*bind, cfg.LocalPort)()
	}
	done := make(chan struct{})
	go func() { defer close(done); h.Reconcile(ctx) }()
	shutdown := make(chan struct{})
	go func() {
		defer close(shutdown)
		<-ctx.Done()
		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv.Shutdown(wait) != nil {
			srv.Close()
		}
	}()
	if tlsConfig != nil {
		// Let net/http negotiate HTTP/2 and HTTP/1.1 with the preloaded certificate.
		e = srv.ServeTLS(listener, "", "")
	} else {
		e = srv.Serve(listener)
	}
	stop()
	<-shutdown
	<-done
	if errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}
