//go:build windows && decklab_registry_slice

package stationentry

import (
	"context"
	"errors"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

const windowsGuardShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

type windowsGuardIdentity struct {
	volume uint64
	id     [16]byte
}

func guardIdentity(handle windows.Handle) (windowsGuardIdentity, error) {
	var identity windowsGuardIdentity
	kind, err := windows.GetFileType(handle)
	if err != nil || kind != windows.FILE_TYPE_DISK {
		return identity, errors.New("collector guard is not a disk file")
	}
	var attributes windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(handle, &attributes); err != nil {
		return identity, err
	}
	if attributes.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_DEVICE|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return identity, errors.New("collector guard is not a regular file")
	}
	err = windows.GetFileInformationByHandleEx(handle, windows.FileIdInfo, (*byte)(unsafe.Pointer(&identity)), uint32(unsafe.Sizeof(identity)))
	if err == nil && identity.id == ([16]byte{}) {
		err = errors.New("collector guard lacks a stable file identity")
	}
	return identity, err
}

func guardHasDataAccess(handle windows.Handle) error {
	const fileAccessInformation = 8
	const data = windows.FILE_READ_DATA | windows.FILE_WRITE_DATA
	var status windows.IO_STATUS_BLOCK
	var granted uint32
	err := windows.NtQueryInformationFile(handle, &status, (*byte)(unsafe.Pointer(&granted)), uint32(unsafe.Sizeof(granted)), fileAccessInformation)
	if err != nil || granted&data != data {
		return errors.New("collector guard lacks read and write access")
	}
	return nil
}

func openWindowsGuard(name *uint16, access uint32) (windows.Handle, error) {
	return windows.CreateFile(name, access, windowsGuardShare, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

func verifyWindowsGuard(name *uint16, held windowsGuardIdentity) error {
	metadata, err := openWindowsGuard(name, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return err
	}
	current, infoErr := guardIdentity(metadata)
	if err = errors.Join(infoErr, windows.CloseHandle(metadata)); err != nil {
		return err
	}
	if held != current {
		return errors.New("the inherited collector guard is for another file")
	}

	// Attribute access can coexist with a no-share handle. Verify the three
	// exclusive data operations fail on the same path before accepting it.
	for _, access := range []uint32{windows.FILE_READ_DATA, windows.FILE_WRITE_DATA, windows.DELETE} {
		attempt, openErr := openWindowsGuard(name, access)
		if openErr == nil {
			_ = windows.CloseHandle(attempt)
			return errors.New("the inherited collector guard does not fence runtime access")
		}
		if !errors.Is(openErr, windows.ERROR_SHARING_VIOLATION) {
			return openErr
		}
	}
	return nil
}

func openRegistryParent(base string, attach registryAttach) (*registryParent, error) {
	guard, watch := windows.Handle(attach.GuardHandle), windows.Handle(attach.ParentWatch)
	if attach.ParentPID <= 0 || attach.ParentPID != windows.Getppid() ||
		guard == 0 || watch == 0 || guard == watch || guard == windows.InvalidHandle || watch == windows.InvalidHandle {
		return nil, errors.New("native registry requires the real collector parent and its inherited guard")
	}
	pid, err := windows.GetProcessId(watch)
	if err != nil || uint32(attach.ParentPID) != pid {
		return nil, errors.New("invalid collector parent process handle")
	}
	if err = guardHasDataAccess(guard); err != nil {
		return nil, err
	}
	held, err := guardIdentity(guard)
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(filepath.Join(base, ".collector-owner.lock"))
	if err != nil {
		return nil, err
	}
	confirm := func() error {
		result, waitErr := windows.WaitForSingleObject(watch, 0)
		if waitErr != nil || result != uint32(windows.WAIT_TIMEOUT) {
			return errors.New("collector parent is no longer live")
		}
		return verifyWindowsGuard(name, held)
	}
	if err = confirm(); err != nil {
		return nil, err
	}
	for _, handle := range []windows.Handle{guard, watch} {
		if err = windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			return nil, err
		}
	}
	return &registryParent{
		confirm: confirm,
		wait: func(ctx context.Context) error {
			for ctx.Err() == nil {
				result, err := windows.WaitForSingleObject(watch, uint32((100*time.Millisecond)/time.Millisecond))
				if err != nil {
					return err
				}
				switch result {
				case windows.WAIT_OBJECT_0:
					return nil
				case uint32(windows.WAIT_TIMEOUT):
				default:
					return errors.New("unexpected collector parent wait status")
				}
			}
			return ctx.Err()
		},
		close: func() error {
			return errors.Join(windows.CloseHandle(watch), windows.CloseHandle(guard))
		},
	}, nil
}
