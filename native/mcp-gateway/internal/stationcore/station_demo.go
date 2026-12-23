//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationdemo"
	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

// OpenDemo accepts a new, empty data directory owned by the caller. The
// caller serves this Station directly, without a discovery or control loop.
func OpenDemo(ctx context.Context, base, terminalWorker, version string) (*Station, error) {
	if entries, e := os.ReadDir(base); e != nil || len(entries) != 0 || !filepath.IsAbs(base) {
		return nil, errors.New("demo requires an empty temporary directory")
	}
	if version == "" {
		version = "demo"
	}
	boards := stationdemo.Boards()
	find := func(address string) (*stationdemo.Board, error) {
		for _, b := range boards[:2] {
			if address == b.Address {
				return b, nil
			}
		}
		return nil, errors.New("demo board offline")
	}
	opts := Options{simulated: true, Base: base, Directory: filepath.Join(base, "simulated"), TerminalWorker: terminalWorker, Version: version,
		workbench: stationcases.LocalPaths(base),
		Settings:  stationsettings.NewDemo(base),
		ADB:       &stationadb.Client{Listing: func(context.Context) (string, error) { return "", stationadb.ErrListing }},
		ADBTerminal: func(context.Context, stationadb.Device, int, int) (stationadb.Terminal, error) {
			return nil, stationadb.ErrOffline
		},
		SSHTerminal: func(ctx context.Context, login stationadb.SSHOptions, rows, cols int, opened func() error) (stationadb.Terminal, error) {
			b, e := find(login.Address)
			if e != nil {
				return nil, e
			}
			if e = opened(); e != nil {
				return nil, e
			}
			return b.Terminal(true), nil
		},
		OpenSSH: func(ctx context.Context, login stationadb.SSHOptions, keys string) (stationadb.Channel, error) {
			b, e := find(login.Address)
			if e != nil {
				return nil, e
			}
			return stationdemo.Channel{Board: b}, nil
		},
		FetchImage: func(ctx context.Context, q stationimage.FetchRequest) (*http.Response, error) {
			if q.Stage != nil {
				if e := q.Stage("resolving-image-host"); e != nil {
					return nil, e
				}
			}
			return nil, errors.New("image network access disabled in demo")
		},
	}
	s, e := Open(ctx, opts)
	if e != nil {
		return nil, e
	}
	for i, b := range boards {
		if e = s.demoBoard(ctx, i, b); e != nil {
			s.Close()
			return nil, e
		}
	}
	return s, nil
}

func (s *Station) demoBoard(ctx context.Context, index int, dev *stationdemo.Board) error {
	path := fmt.Sprintf("demo-usb-%d", index)
	port := stationuart.Port{Key: path, Device: fmt.Sprintf("demo://%d", index)}
	info, _ := json.Marshal(object{"serial": dev.Serial, "hostname": dev.Name, "serial_source": "verified-manual", "identity_status": "confirmed", "ips": []string{"eth0 " + dev.Address + "/24"}, "sshd": "active", "model": "Simulated development board"})
	q := stationtask.IdentityRequest{Action: "bind", Serial: dev.Serial, Path: path, Device: port.Device, Label: &dev.Name, Info: info}
	id := randomID()
	if index < 2 {
		q.ConnectionID = &id
	}
	saved, e := s.registry.Identity(ctx, q)
	if e != nil {
		return e
	}
	if saved.Board == nil {
		return errors.New("missing demo registry record")
	}
	b, e := newBoard(*saved.Board, "")
	if e != nil {
		return e
	}
	s.boards[dev.Serial] = b
	if e = s.logs.MkdirAll(b.archive, 0700); e != nil {
		return e
	}
	now := time.Now()
	mmc := "initialized"
	if index == 1 {
		mmc = "timeout"
	}
	for day, lines := range [][]string{{"10:00:00  U-Boot 2026.01", "10:00:01  Linux version 6.17.0-demo", "10:00:03  Boot completed", "23:59:58  U-Boot 2026.01"}, {"00:00:01  Linux version 6.18.0-demo", "00:00:02  mmc0: " + mmc, "00:00:04  Boot completed"}} {
		date := now.AddDate(0, 0, day-1)
		var text string
		for _, line := range lines {
			text += date.Format("2006-01-02 ") + line + "\n"
		}
		if e = s.logs.WriteFile(filepath.Join(b.archive, "serial-"+date.Format("20060102")+".log"), []byte(text), 0600); e != nil {
			return e
		}
	}
	if index == 2 {
		return nil
	}
	p := s.localProfile(dev.Serial, path)
	a := &attachment{board: b, port: port, id: id, settings: p.line, device: stationuart.DemoLine(dev.Terminal(false)), stream: newWindow(s.config.Scrollback), started: epoch(), stop: make(chan struct{}), done: make(chan struct{}), newline: "\r"}
	a.screen = s.terminal.Screen("serial", 80, 24, s.config.Scrollback)
	a.log.root, a.log.directory = s.logs, b.archive
	a.profile.Store(&p)
	s.startCapture(a)
	s.ports[path] = a
	a.consume([]byte("DeckLab demo: no real hardware or shell execution\r\n" + dev.Prompt()))
	go a.receive()
	return nil
}

// Fail closed even if an authenticated caller bypasses the browser and
// submits an operation directly to the private demo backend.
func (s *Station) serveDemo(w http.ResponseWriter, r request) bool {
	if r.data == nil {
		switch r.path {
		case "health", "capabilities", "devices", "hardware", "diagnostics", "session-events", "sessions", "session", "serial", "input-owner", "operation", "commands", "activity", "logs", "log", "boot-log", "boot-search", "boot-compare", "tasks", "task", "port-history", "artifact", "artifact-download", "board-test-cases", "device-preferences", "probe-settings", "port-aliases", "image-library":
			return false
		case "usb-topology", "usb-throughput":
			if r.owner {
				respond(w, 200, object{"supported": false, "available": false, "devices": []object{}, "reason": "演示环境不读取控制机的 USB 拓扑。"}, nil)
				return true
			}
		}
	} else {
		// The virtual SSH endpoint does not authenticate with real credentials.
		if r.path == "ssh-connect" || r.path == "task-start" && text(r.data, "kind") == "ssh-connect" {
			delete(r.data, "ssh_user")
			delete(r.data, "ssh_password")
		}
		if r.path == "task-start" && text(r.data, "kind") == "ssh-command" {
			delete(r.data, "ssh_login")
		}
		switch r.path {
		case "input-claim", "input-release", "input-renew", "session-send", "send", "probe", "session-resize", "session-close", "session-release", "session-result", "session-takeover", "operation-cancel", "file-transfer/start", "file-transfer/chunk", "file-transfer/batch", "file-transfer/finish", "file-transfer/abort", "artifact-create", "artifact-append", "artifact-seal", "artifact-delete", "identify", "ssh-connect", "task-cancel", "label", "log-alias", "agent-revoke", "board-test-cases", "port-aliases", "image-download":
			return false
		case "case-plan-journal":
			// Only stores the Web runner's parent receipt. Each child still
			// has to pass this demo's own allowlist, including task-start.
			return false
		case "control-slots":
			if r.data["action"] == nil || r.data["action"] == "list" || r.data["action"] == "save-rack-layout" {
				return false
			}
		case "task-start":
			switch text(r.data, "kind") {
			case "identify", "ssh-connect", "ssh-command", "serial-command", "file-copy", "file-upload", "file-download":
				return false
			}
		}
	}
	respond(w, 409, nil, problem(409, "演示环境仅支持模拟板卡操作 / Not available on simulated boards"))
	return true
}
