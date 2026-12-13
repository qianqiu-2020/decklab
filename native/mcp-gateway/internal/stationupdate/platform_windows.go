package stationupdate

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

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
		return errInstallation
	}
	return nil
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
func (s *Service) available() bool { return interactive() }

func (s *Service) submit(ctx context.Context, r request) error {
	if !s.gate.TryLock() {
		return errBusy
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
func quietInput() error { return errUnavailable }
