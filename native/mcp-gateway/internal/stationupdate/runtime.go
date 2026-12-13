package stationupdate

import (
	"debug/buildinfo"
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

const maxRuntimeBytes = 256 << 20

var errRuntimeUser = errors.New("独立网页服务只能由普通工位服务账号启动")

func runtimeName(platform string) string {
	name := "web-runtime/decklab-web"
	if platform == "windows" {
		name += ".exe"
	}
	return name
}
func (s *slot) runtimeHash() any {
	if s == nil || s.executable == "" {
		return nil
	}
	return s.executable
}
func (s *Service) WebRuntime() any {
	if s == nil {
		return nil
	}
	return s.active.runtimeHash()
}
func (s *Service) WebRuntimeSupported() bool {
	return s.WebSupported() && s.assets.native && !privileged()
}
func nativeWeb(path, platform string) error {
	info, e := buildinfo.ReadFile(path)
	if e != nil || info.Path != "decklab/mcp-gateway" {
		return errArchive
	}
	settings := map[string]string{}
	for _, entry := range info.Settings {
		settings[entry.Key] = entry.Value
	}
	if settings["GOOS"] != platform || settings["GOARCH"] != "amd64" {
		return errArchive
	}
	return nil
}

// SelectedRuntime returns the path within a fully verified slot, never a
// path taken from a Web request, CLI argument or a manifest's entry point.
func (s *Service) SelectedRuntime() (string, error) {
	if s.WebRuntime() == nil {
		return "", nil
	}
	if !s.WebRuntimeSupported() || s.Platform != runtime.GOOS {
		return "", errRuntimeUser
	}
	return filepath.Join(s.active.path, runtimeName(s.Platform)), nil
}

// EnsureWebRuntime is called only at standalone Web startup, before opening
// listeners. On Linux exec preserves the unit's PID, user and sandbox. The
// Windows supervisor chooses the executable before creating its Web child.
func (s *Service) EnsureWebRuntime() error {
	target, e := s.SelectedRuntime()
	if e != nil || target == "" {
		return e
	}
	current, e := os.Executable()
	if e != nil {
		return e
	}
	src, e := os.Stat(current)
	if e != nil {
		return e
	}
	dst, e := os.Stat(target)
	if e != nil {
		return e
	}
	if os.SameFile(src, dst) {
		return nil
	}
	return launchRuntime(target)
}

// VerifyWebArchive exercises this installed build's real slot checks without
// accessing the selected slot, restarting a service or running a payload.
func VerifyWebArchive(installation, archive, sha string, required map[string]bool) (object, error) {
	identity, e := Compatibility(installation, runtime.GOOS)
	if e != nil {
		return nil, e
	}
	if !nativeCapable(installation, identity) {
		return nil, errInstallation
	}
	temporary, e := os.MkdirTemp("", "decklab-web-check-")
	if e != nil {
		return nil, e
	}
	defer os.RemoveAll(temporary)
	a := &slots{root: filepath.Join(temporary, "verified"), platform: runtime.GOOS, installation: installation, identity: identity, required: required, owner: os.Getuid(), native: true}
	lock, e := a.initialize()
	if e != nil {
		return nil, e
	}
	defer lock.Close()
	result, e := a.stage(archive, sha, "")
	if e != nil {
		return nil, e
	}
	return object{"base": identity, "version": result.version, "sha256": result.sha, "runtime": result.runtimeHash() != nil, "required_browser_files": len(required)}, nil
}

func nativeCapable(installation string, identity object) bool {
	return readObject(filepath.Join(installation, "installation.json"), 4096)["web_runtime"] == "go-v1" && newer(get(identity, "station_version"), "1.19.185")
}
