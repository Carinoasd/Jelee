package nfo

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

func lockNameKey(name string) string { return strings.ToLower(name) }

// openNFOLockSidecar never creates through a link. A missing sidecar is
// created only by an exclusive create (FILE_CREATE), which fails on any
// existing name, a reparse point included, instead of resolving it. An
// existing name is opened without O_CREATE, and only after Lstat shows a
// regular, empty, non-reparse file. A link swapped in after that observation
// may still be opened, but nothing is created or written through it, and the
// caller's identity check refuses it.
func openNFOLockSidecar(directory *os.Root, name string) (*os.File, error) {
	info, err := directory.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		file, createErr := directory.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if createErr == nil || !errors.Is(createErr, fs.ErrExist) {
			return file, createErr
		}
		// A concurrent locker created it first: open the existing sidecar.
		info, err = directory.Lstat(name)
	}
	if err != nil {
		return nil, err
	}
	if !safeLockInfo(info) {
		return nil, ErrFileLock
	}
	return directory.OpenFile(name, os.O_RDWR, 0)
}

func safeLockInfo(info os.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() || info.Size() != 0 {
		return false
	}
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
func tryFileLock(file *os.File) (bool, error) {
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return err == nil, err
}
func unlockFile(file *os.File) error {
	return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &windows.Overlapped{})
}
