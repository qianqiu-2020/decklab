package stationsettings

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/stationconfig"
)

const MacSocketLimit = 103

// MacServicePaths pins settings and the private agent endpoint to the
// launch directory even if a foreground station moves its runtime data.
type MacServicePaths struct {
	Base    string
	Managed bool
}

// MacListenerSettings records only explicit listener overrides, never
// credentials. Empty fields retain the launcher's flags and environment.
type MacListenerSettings struct{ Bind, Port, HTTPSPort string }

func (s *Service) MacListenerSettings() MacListenerSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved := child(s.active.Saved, "environment")
	return MacListenerSettings{str(saved, "BIND"), str(saved, "PORT"), str(saved, "HTTPS_PORT")}
}

// NewMacWeb always uses the live collector paths. After a crash, also
// retain the last working listener instead of activating a rejected edit.
func NewMacWeb(base, data, socket string, previous *MacListenerSettings) *Service {
	active := map[string]string{"BASE": data, "SOCKET": socket}
	if previous != nil {
		active["BIND"], active["PORT"], active["HTTPS_PORT"] = previous.Bind, previous.Port, previous.HTTPSPort
	}
	return newService(base, "web", active)
}

func (p MacServicePaths) AgentSocket() string { return filepath.Join(p.Base, "agent.sock") }

// Seed only a new login item's private settings. Existing installations
// without a saved BIND have historically meant loopback, too. Do not change
// that meaning on upgrade, or the default of a portable foreground station.
func (p MacServicePaths) PrepareListener() error {
	if !p.Managed || os.Getenv("DECKLAB_BIND") != "" || os.Getenv("DECKLAB_HTTPS_BIND") != "" || os.Getenv("DECKLAB_AUTH_TOKEN") != "" {
		return nil
	}
	path := stationconfig.Path(p.Base)
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return err
	}
	// Recheck after acquiring the writer lock. A concurrent setup may
	// have saved an explicit listener since the first lookup.
	tx, err := stationconfig.Begin(path, "")
	if err != nil {
		return err
	}
	defer tx.Close()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return err
	}
	saved := stationconfig.Clone(tx.Saved)
	stationconfig.ObjectAt(saved, "environment")["BIND"] = "0.0.0.0"
	return tx.Commit(saved, nil)
}

// MacInstallAddress checks the service paths and returns the HTTP address.
// Use the login item's defaults, never the installer's shell overrides.
// Creating a Service would finalize the foreground activation receipt.
func MacInstallAddress(base string) (string, error) {
	record, err := stationconfig.Saved(stationconfig.Path(base))
	if err != nil || shape(record, false) != nil {
		return "", invalid("无法读取原工位设置")
	}
	s := Service{defaults: map[string]string{"BASE": base}}
	paths := MacServicePaths{Base: base, Managed: true}
	env := s.effective(&stationconfig.Snapshot{Saved: record})
	if err := paths.Validate(env); err != nil {
		return "", err
	}
	host := env["BIND"]
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	port, err := strconv.Atoi(env["PORT"])
	if net.ParseIP(host) == nil || err != nil || port < 1 || port > 65535 {
		return "", invalid("工位 HTTP 地址或端口无效")
	}
	host = hostnetwork.StartupBind("darwin", host, env["AUTH_TOKEN"] != "")
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// Darwin sockaddr_un has 104 bytes including the terminating NUL.
// Apply the same limit to the expanded defaults and explicit socket paths.
func (p MacServicePaths) Validate(env map[string]string) error {
	if p.Managed && env["BASE"] != p.Base {
		return &Failure{Status: 400, Message: "macOS 后台工位使用固定运行数据目录，请保留原路径"}
	}
	for _, path := range []string{p.AgentSocket(), env["SOCKET"]} {
		if !filepath.IsAbs(path) || len(path) > MacSocketLimit || strings.ContainsRune(path, 0) {
			return &Failure{Status: 400, Message: "macOS 通信路径须为绝对路径且不超过 103 字节，请缩短目录或路径"}
		}
	}
	if p.agentConflict(env["SOCKET"]) {
		return &Failure{Status: 400, Message: "采集器通信路径与设备助手冲突，请选择其他路径"}
	}
	return nil
}

// Check the directory even when the socket has yet to be created. On macOS
// paths such as /tmp and /private/tmp can name the same directory.
func (p MacServicePaths) agentConflict(socket string) bool {
	name := filepath.Base(socket)
	if !strings.EqualFold(name, "agent.sock") && !strings.EqualFold(name, "agent.sock.lock") {
		return false
	}
	dir := filepath.Dir(socket)
	if strings.EqualFold(dir, filepath.Clean(p.Base)) {
		return true
	}
	agent, e1 := os.Stat(p.Base)
	collector, e2 := os.Stat(dir)
	return e1 == nil && e2 == nil && os.SameFile(agent, collector)
}
