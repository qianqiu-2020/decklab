package stationflash

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The main thread cannot run or create a descendant before assignment to
// the kill-on-close job. A failure to join the job prevents execution.
func startGroup(cmd *exec.Cmd) (func() bool, error) {
	return startWindowsGroup(cmd, false)
}

// Only an explicitly detached installer may outlive the Windows Web host.
// Never set SILENT_BREAKAWAY_OK or change the containment of board workers.
func StartWebHost(cmd *exec.Cmd) (func() bool, error) {
	return startWindowsGroup(cmd, true)
}

func startWindowsGroup(cmd *exec.Cmd, web bool) (func() bool, error) {
	job, e := windows.CreateJobObject(nil, nil)
	if e != nil {
		return nil, e
	}
	var limit windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if web {
		limit.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	}
	_, e = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limit)), uint32(unsafe.Sizeof(limit)))
	// Retain only the explicit worker marker handles across suspended launch.
	attr := &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW}
	if !web && cmd.SysProcAttr != nil {
		attr.AdditionalInheritedHandles = cmd.SysProcAttr.AdditionalInheritedHandles
	}
	cmd.SysProcAttr = attr
	if e == nil {
		e = cmd.Start()
	}
	if e != nil {
		windows.CloseHandle(job)
		return nil, e
	}
	if e = attach(job, uint32(cmd.Process.Pid)); e != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		windows.CloseHandle(job)
		return nil, e
	}
	return func() bool {
		defer windows.CloseHandle(job)
		_ = windows.TerminateJobObject(job, 1)
		// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION in the Win32 ABI.
		var stat struct {
			Times                                 [4]int64
			PageFaults, Total, Active, Terminated uint32
		}
		for range 100 {
			e := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&stat)), uint32(unsafe.Sizeof(stat)), nil)
			if e != nil {
				return false
			}
			if stat.Active == 0 {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}, nil
}

func attach(job windows.Handle, pid uint32) error {
	process, e := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if e != nil {
		return e
	}
	defer windows.CloseHandle(process)
	if e = windows.AssignProcessToJobObject(job, process); e != nil {
		return e
	}
	snap, e := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if e != nil {
		return e
	}
	defer windows.CloseHandle(snap)
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for e = windows.Thread32First(snap, &entry); e == nil; e = windows.Thread32Next(snap, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		t, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(t)
		n, err := windows.ResumeThread(t)
		if err != nil {
			return err
		}
		if n == 1 {
			return nil
		}
		break
	}
	return errors.New("could not resume bundled worker")
}
