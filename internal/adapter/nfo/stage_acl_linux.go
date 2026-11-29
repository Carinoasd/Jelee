//go:build linux

package nfo

import (
	"encoding/binary"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// nfoAccessACLName is the xattr of a POSIX access ACL. A file that has one
// reports the ACL mask, not the owning group's entry, in the group bits of
// st_mode.
const nfoAccessACLName = "system.posix_acl_access"

// readNFOAccessACL returns the POSIX access ACL of an open file in the
// kernel's xattr layout, nil when the file has none (ENODATA) or its
// filesystem keeps none (EOPNOTSUPP). Any other failure is returned.
func readNFOAccessACL(file *os.File) ([]byte, error) {
	conn, err := file.SyscallConn()
	if err != nil {
		return nil, err
	}
	var acl []byte
	var readErr error
	if err := conn.Control(func(fd uintptr) {
		// An xattr value is at most 64KiB (XATTR_SIZE_MAX).
		for buf := make([]byte, 1024); ; {
			n, err := unix.Fgetxattr(int(fd), nfoAccessACLName, buf)
			switch {
			case err == nil:
				acl = buf[:n]
				return
			case errors.Is(err, unix.ENODATA), errors.Is(err, unix.EOPNOTSUPP):
				return
			case errors.Is(err, unix.EINTR):
			case errors.Is(err, unix.ERANGE) && len(buf) < 1<<16:
				buf = make([]byte, 2*len(buf))
			default:
				readErr = err
				return
			}
		}
	}); err != nil {
		return nil, err
	}
	return acl, readErr
}

// nfoACLOwningGroup is the permission the owning group effectively has under
// a POSIX access ACL in the kernel's xattr layout (version 2: a 4-byte header,
// then 8-byte entries of tag, permission and id, little-endian): its
// ACL_GROUP_OBJ entry AND the ACL_MASK entry. ok is false for an ACL that
// does not parse.
func nfoACLOwningGroup(acl []byte) (perm os.FileMode, ok bool) {
	const (
		version  = 2
		groupObj = 0x04
		mask     = 0x10
	)
	if len(acl) < 4 || (len(acl)-4)%8 != 0 || binary.LittleEndian.Uint32(acl) != version {
		return 0, false
	}
	group, limit, found := uint16(0), uint16(0o7), false
	for entries := acl[4:]; len(entries) > 0; entries = entries[8:] {
		switch binary.LittleEndian.Uint16(entries) {
		case groupObj:
			group, found = binary.LittleEndian.Uint16(entries[2:])&0o7, true
		case mask:
			limit = binary.LittleEndian.Uint16(entries[2:]) & 0o7
		}
	}
	if !found {
		return 0, false
	}
	return os.FileMode(group & limit), true
}

// nfoOriginalACLGroup returns, when the observed original carries a POSIX
// access ACL, the permission its owning group effectively has, read through
// a handle of that same object. acl is false when it has none: the group bits
// of its mode are then exact. An ACL that cannot be read or parsed, or a name
// that no longer holds the observed object, gives the group nothing, so a
// copy never grants the owning group more than the original did.
func nfoOriginalACLGroup(directory *os.Root, name string, original os.FileInfo) (perm os.FileMode, acl bool) {
	if directory == nil || original == nil {
		return 0, true
	}
	file, err := directory.OpenFile(name, readOnlyFlags(), 0)
	if err != nil {
		return 0, true
	}
	defer func() { _ = file.Close() }()
	held, err := file.Stat()
	if err != nil || !os.SameFile(original, held) {
		return 0, true
	}
	raw, err := readNFOAccessACL(file)
	if err != nil {
		return 0, true
	}
	if raw == nil {
		return 0, false
	}
	group, ok := nfoACLOwningGroup(raw)
	if !ok {
		return 0, true
	}
	return group, true
}

// nfoHasAccessACL reports whether an open file carries a POSIX access ACL: a
// new file inherits one from its directory's default ACL.
func nfoHasAccessACL(file *os.File) bool {
	acl, err := readNFOAccessACL(file)
	return err == nil && acl != nil
}
