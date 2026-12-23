package stationowner

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func OwnsSettings(path string) bool {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	security, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := security.Owner()
	return err == nil && owner != nil && owner.Equals(user.User.Sid)
}

func openLock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
}

func acquireFile(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	// Older Python versions initialize an empty lock before locking byte
	// zero. Keep that marker present before acquiring the same byte range.
	if info.Size() == 0 {
		if _, err := file.WriteAt([]byte{'0'}, 0); err != nil {
			if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
				return ErrBusy
			}
			return err
		}
	}
	err = windows.LockFileEx(windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrBusy
	}
	return err
}

func releaseFile(file *os.File) error {
	err := windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &windows.Overlapped{})
	return errors.Join(err, file.Close())
}
