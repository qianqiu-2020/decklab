package stationtray

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
)

func text(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}

func Alert(message string) {
	if windows.GetShellWindow() == 0 { // unattended installation or service session
		return
	}
	_, _ = windows.MessageBox(0, text(message), text("DeckLab"), windows.MB_OK|windows.MB_ICONERROR|windows.MB_SETFOREGROUND)
}

// Do not use a shell or a helper selected by PATH. In particular, the station
// can be installed under a directory with spaces or command metacharacters.
func background(root, path string, args ...string) error {
	cmd := exec.Command(path, args...)
	cmd.Dir = root
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func Launch(args []string) error {
	command, err := arguments(args)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	root := filepath.Dir(exe)
	if err != nil || background(root, filepath.Join(root, "decklab.exe"), command...) != nil {
		return errors.New("无法启动 DeckLab。请检查安装目录中的 decklab.exe，必要时重新运行安装程序。")
	}
	return nil
}

// The CLI must remain a console application for pipelines, exit codes and
// explicit station invocations. A direct double click creates a private
// console. Only detach it if the parent is the Windows shell and we are its
// sole client. Start without GUI defaults to preserve the CLI's own binding.
func ExplorerLaunch(exe string) (bool, error) {
	var shellPID uint32
	if _, err := windows.GetWindowThreadProcessId(windows.GetShellWindow(), &shellPID); err != nil || shellPID == 0 || int(shellPID) != os.Getppid() {
		return false, nil
	}
	var client uint32
	n, _, _ := kernel32.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&client)), 1)
	if n != 1 || int(client) != os.Getpid() {
		return false, nil
	}
	kernel32.NewProc("FreeConsole").Call()
	bind, ok := os.LookupEnv("DECKLAB_BIND")
	if !ok {
		bind = "127.0.0.1"
	}
	port, ok := os.LookupEnv("DECKLAB_PORT")
	if !ok {
		port = "8898"
	}
	err := background(filepath.Dir(exe), exe, "station", "--tray", "--bind", bind, "--port", port)
	if err != nil {
		Alert("无法启动托盘，请检查 DeckLab 安装目录。")
	}
	return true, err
}

// Only the approved LAN profile has a watcher. It observes the already running
// supervisor and retains all of the installer's existing policy checks.
func WatchFirewall(root string, port int) error {
	if !regular(filepath.Join(root, "lan-firewall.json")) {
		return nil
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	return background(root, filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"),
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File",
		filepath.Join(root, "Start-decklab-LAN.ps1"), "-WatchTrayPID", strconv.Itoa(os.Getpid()), "-Port", strconv.Itoa(port))
}
