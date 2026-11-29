//go:build linux

package nfo

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// nativeNFOExchange atomically swaps two entries of the held directory with
// renameat2(RENAME_EXCHANGE): both names keep existing and neither object is
// unlinked. Both names must be plain entries of that directory; the directory
// handle is opened from the root itself, so it is the same directory object.
// Filesystems or sandboxes without the flag fail (EINVAL, ENOSYS, EOPNOTSUPP,
// or EPERM from a seccomp filter) without moving anything.
func nativeNFOExchange(root *os.Root, first, second string) error {
	for _, name := range []string{first, second} {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			return ErrInvalidInput
		}
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	raw, err := dir.SyscallConn()
	if err != nil {
		return err
	}
	var exchangeErr error
	if err := raw.Control(func(fd uintptr) {
		for {
			exchangeErr = unix.Renameat2(int(fd), first, int(fd), second, unix.RENAME_EXCHANGE)
			if !errors.Is(exchangeErr, unix.EINTR) {
				return
			}
		}
	}); err != nil {
		return err
	}
	return exchangeErr
}
