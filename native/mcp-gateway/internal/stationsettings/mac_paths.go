package stationsettings

import (
	"os"
	"path/filepath"
	"strings"
)

const MacSocketLimit = 103

// MacServicePaths pins settings and the private agent endpoint to the
// launch directory even if a foreground station moves its runtime data.
type MacServicePaths struct {
	Base    string
	Managed bool
}

func (p MacServicePaths) AgentSocket() string { return filepath.Join(p.Base, "agent.sock") }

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
