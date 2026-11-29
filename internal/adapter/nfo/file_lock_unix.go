//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package nfo

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func lockNameKey(name string) string { return name }

// openNFOLockSidecar opens or creates the sidecar with openat(2) relative to
// a fresh handle of the held directory (opened from the root itself, so it is
// the same directory object). O_NOFOLLOW makes a symlink at the name fail
// (ELOOP; EMLINK on FreeBSD) before anything is opened or created through it;
// O_NONBLOCK keeps a FIFO from blocking and O_NOCTTY keeps a terminal from
// becoming the controlling one. The caller passes a single component it built
// itself and still verifies the opened object (regular, empty, same as name).
func openNFOLockSidecar(directory *os.Root, name string) (*os.File, error) {
	dir, err := directory.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	raw, err := dir.SyscallConn()
	if err != nil {
		return nil, err
	}
	fd, openErr := -1, error(nil)
	if err := raw.Control(func(dirfd uintptr) {
		for {
			fd, openErr = unix.Openat(int(dirfd), name, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0o600)
			if !errors.Is(openErr, unix.EINTR) {
				return
			}
		}
	}); err != nil {
		if fd >= 0 {
			_ = unix.Close(fd)
		}
		return nil, err
	}
	if openErr != nil {
		return nil, openErr
	}
	if fd < 0 {
		return nil, ErrFileLock
	}
	file := os.NewFile(uintptr(fd), name)
	if file == nil {
		_ = unix.Close(fd)
		return nil, ErrFileLock
	}
	return file, nil
}

func safeLockInfo(info os.FileInfo) bool {
	return info != nil && info.Mode().IsRegular() && info.Size() == 0
}
func tryFileLock(file *os.File) (bool, error) {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
		return false, nil
	}
	return err == nil, err
}
func unlockFile(file *os.File) error { return unix.Flock(int(file.Fd()), unix.LOCK_UN) }
