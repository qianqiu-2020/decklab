package stationupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtitanx"
	"golang.org/x/sys/windows"
)

func privileged() bool { return windows.GetCurrentProcessToken().IsElevated() }
func trusted(path string, dir bool, _ int) error {
	fi, e := os.Lstat(path)
	if e != nil {
		return e
	}
	data, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	if !ok || data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 || dir != fi.IsDir() || !dir && !fi.Mode().IsRegular() {
		return errSlot
	}
	return nil
}
func assetDirectory(root string) (string, error) {
	local := os.Getenv("LOCALAPPDATA")
	if privileged() || !filepath.IsAbs(local) || trusted(local, true, 0) != nil {
		return "", errSlot
	}
	parent := filepath.Join(local, "DeckLab")
	if e := trusted(parent, true, 0); e != nil && !os.IsNotExist(e) {
		return "", errSlot
	}
	absolute, e := filepath.EvalSymlinks(root)
	if e != nil {
		return "", errSlot
	}
	return filepath.Join(parent, "web-"+digest([]byte(strings.ToLower(absolute)))), nil
}
func writable(path string) bool {
	f, e := os.CreateTemp(path, ".write-test-")
	if e != nil {
		return false
	}
	f.Close()
	return os.Remove(f.Name()) == nil
}
func interactive() bool {
	dll := windows.NewLazySystemDLL("user32.dll")
	station, _, _ := dll.NewProc("GetProcessWindowStation").Call()
	if station == 0 {
		return false
	}
	var flags [3]uint32
	var n uint32
	ok, _, _ := dll.NewProc("GetUserObjectInformationW").Call(station, 1, uintptr(unsafe.Pointer(&flags[0])), unsafe.Sizeof(flags), uintptr(unsafe.Pointer(&n)))
	return ok != 0 && flags[2]&1 != 0
}
func (s *Service) available() bool      { return interactive() || s.WebStatus() == "ready" }
func (s *Service) PackageAllowed() bool { return s != nil && s.setupErr == nil && interactive() }

// Validate the same snapshot whose process IDs will be checked after reload.
func (s *Service) station(ctx context.Context) object {
	if !s.WebSupported() {
		return nil
	}
	b, err := stationowner.ReadProcessReceipt(ctx, s.Base)
	if err != nil {
		return nil
	}
	observed := decode(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")))
	if observed["state"] != "running" && observed["state"] != "web-exited" || !maps.Equal(child(observed, "web_compatibility"), s.assets.identity) || observed["agent_pid"] == nil || observed["backend_pid"] == nil {
		return nil
	}
	return observed
}
func (s *Service) WebStatus() string {
	if privileged() {
		return "administrator-token"
	}
	if s.station(context.Background()) == nil {
		return "split-unavailable"
	}
	return "ready"
}
func (s *Service) restart(ctx context.Context) (reload, error) {
	if privileged() || s == nil || s.reload == nil {
		return nil, errReady
	}
	before := s.station(ctx)
	if before == nil || before["web_runtime"] != s.WebRuntime() || !reflect.DeepEqual(before["web_component"], s.WebComponent()) {
		return nil, errReady
	}
	return func(target *slot) error {
		identity, e := Compatibility(s.Root, s.Platform)
		if e != nil || !maps.Equal(identity, s.assets.identity) {
			return errVersion
		}
		observed, e := s.reload(ctx)
		if e != nil || observed["web_pid"] == nil || observed["web_runtime"] != target.runtimeHash() || !reflect.DeepEqual(observed["web_component"], target.component()) {
			return errReady
		}
		if !sameStationWorkers(before, observed) {
			return errReady
		}
		return nil
	}, nil
}

func sameStationWorkers(before, observed object) bool {
	if run := get(before, "run_id"); run != "" && get(observed, "run_id") != run {
		return false
	}
	for _, k := range []string{"agent_pid", "backend_pid"} {
		if fmt.Sprint(observed[k]) != fmt.Sprint(before[k]) {
			return false
		}
	}
	return true
}

func (s *Service) submit(ctx context.Context, r request) error {
	if !s.gate.TryLock() {
		return errBusy
	}
	if r.kind == "web" || r.kind == "web-rollback" {
		if s.WebStatus() != "ready" {
			s.gate.Unlock()
			return errReady
		}
		args := []string{"update-web", "--version", r.version}
		if r.kind == "web-rollback" {
			args = []string{"update-web", "--rollback", "--rollback-version", r.version, "--rollback-token", r.token}
		}
		worker := exec.Command(filepath.Join(s.Root, "decklab.exe"), args...)
		worker.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB}
		if e := worker.Start(); e != nil {
			s.gate.Unlock()
			return errUnavailable
		}
		go func() { defer s.gate.Unlock(); _ = worker.Wait() }()
		return nil
	}
	if !interactive() {
		s.gate.Unlock()
		return errUnavailable
	}
	if e := s.record(r, "downloading", nil); e != nil {
		s.gate.Unlock()
		return errUnavailable
	}
	go func() {
		defer s.gate.Unlock()
		job, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
		defer cancel()
		e := s.installPackages(job, r, func() error { return s.record(r, "installing", nil) }, true)
		if e != nil {
			_ = s.record(r, "failed", e)
		} else {
			_ = s.record(r, "installed", nil)
		}
	}()
	return nil
}
func (s *Service) installWindows(ctx context.Context, r request, p packages, mark func() error, online bool) error {
	dir, e := os.MkdirTemp("", "decklab-update-")
	if e != nil {
		return e
	}
	path, e := p.download(ctx, dir, p.main)
	if e != nil {
		if path != "" {
			_ = os.Remove(path)
		}
		_ = os.Remove(dir)
		return e
	}
	setup := strings.HasSuffix(path, ".exe")
	if setup {
		defer removeSetup(filepath.Dir(dir), setupDownload(dir, p.main))
	} else {
		defer os.Remove(dir)
		defer os.Remove(path)
	}
	if !online || !setup {
		if e = mark(); e != nil {
			return e
		}
	}
	if r.kind == "titanx" {
		return stationtitanx.InstallWindows(path, s.Root, r.version, p.main.SHA256)
	}
	if r.kind == "desktop" && strings.HasSuffix(path, ".zip") {
		return s.desktopArchive(path, p.main.SHA256)
	}
	if !interactive() || !setup {
		return errUnavailable
	}
	args := []string{}
	if online {
		lang := "english"
		if s.Language == "zh-CN" {
			lang = "chinesesimplified"
		}
		args = []string{"/SILENT", "/SP-", "/NORESTART", "/MERGETASKS=!usbdriver", "/DECKLABUPDATE=1", "/DIR=" + s.Root, "/LANG=" + lang}
	}
	cmd := exec.Command(path, args...)
	if online {
		if e = s.prepareSetup(cmd, r, p.main); e != nil {
			return e
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB}
	}
	cmd.Dir = dir
	if e = cmd.Run(); e != nil {
		return errors.New("Windows 安装器未完成，请在控制机桌面检查安装状态")
	}
	return nil
}

func (s *Service) FinishSetup() {
	if privileged() || s.setupErr != nil {
		return
	}
	setup := s.pendingSetup(os.Getenv(setupReceipt))
	if setup == nil {
		return
	}
	go func() {
		// The installer resumes the host before its executable is unlocked.
		for attempt := range 4 {
			time.Sleep(time.Second << attempt)
			if e := removeSetup(os.TempDir(), setup); !errors.Is(e, windows.ERROR_SHARING_VIOLATION) && !errors.Is(e, windows.ERROR_ACCESS_DENIED) {
				return
			}
		}
	}()
}
func quietInput() error          { return errUnavailable }
func launchRuntime(string) error { return errReady }
