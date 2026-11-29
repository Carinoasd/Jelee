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
	return renameNFOEntries(root, first, second, unix.RENAME_EXCHANGE)
}

// nativeNFONoReplaceRename renames an entry of the held directory to an
// absent name with renameat2(RENAME_NOREPLACE): an existing second name is
// never replaced (EEXIST), so the step moves whatever object holds the first
// name at that instant and unlinks nothing. Filesystems or sandboxes without
// the flag fail (EINVAL, ENOSYS, EOPNOTSUPP, or EPERM from a seccomp filter)
// without moving anything.
func nativeNFONoReplaceRename(root *os.Root, from, to string) error {
	return renameNFOEntries(root, from, to, unix.RENAME_NOREPLACE)
}

// renameNFOEntries runs renameat2 with flags on two plain entries of the held
// directory, through a handle of that directory opened from the root.
func renameNFOEntries(root *os.Root, first, second string, flags uint) error {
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
	var renameErr error
	if err := raw.Control(func(fd uintptr) {
		for {
			renameErr = unix.Renameat2(int(fd), first, int(fd), second, flags)
			if !errors.Is(renameErr, unix.EINTR) {
				return
			}
		}
	}); err != nil {
		return err
	}
	return renameErr
}
