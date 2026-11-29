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

// nfoACLGroupEntries reads a POSIX access ACL in the kernel's xattr layout
// (version 2: a 4-byte header, then 8-byte entries of tag, permission and id,
// little-endian): its ACL_GROUP_OBJ entry, and its ACL_MASK entry, rwx for a
// minimal ACL that has none. ok is false for an ACL that does not parse.
func nfoACLGroupEntries(acl []byte) (group, mask os.FileMode, ok bool) {
	const (
		version  = 2
		groupObj = 0x04
		maskTag  = 0x10
	)
	if len(acl) < 4 || (len(acl)-4)%8 != 0 || binary.LittleEndian.Uint32(acl) != version {
		return 0, 0, false
	}
	entry, limit, found := uint16(0), uint16(0o7), false
	for entries := acl[4:]; len(entries) > 0; entries = entries[8:] {
		switch binary.LittleEndian.Uint16(entries) {
		case groupObj:
			entry, found = binary.LittleEndian.Uint16(entries[2:])&0o7, true
		case maskTag:
			limit = binary.LittleEndian.Uint16(entries[2:]) & 0o7
		}
	}
	if !found {
		return 0, 0, false
	}
	return os.FileMode(entry), os.FileMode(limit), true
}

// nfoACLOwningGroup is the permission the owning group effectively has under
// a POSIX access ACL in the kernel's xattr layout: its ACL_GROUP_OBJ entry
// AND the ACL_MASK entry. ok is false for an ACL that does not parse.
func nfoACLOwningGroup(acl []byte) (perm os.FileMode, ok bool) {
	group, mask, ok := nfoACLGroupEntries(acl)
	return group & mask, ok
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

// nfoInheritedACLGroup reports whether an open file carries a POSIX access
// ACL, which a new file inherits from its directory's default ACL, and that
// ACL's owning-group entry (nfoACLGroupObj), which fchmod leaves alone.
// An ACL that cannot be read reports none: the copy then takes the owning
// group's effective permission as its group bits, which is its mask if it
// has an ACL after all.
func nfoInheritedACLGroup(file *os.File) (group os.FileMode, inherited bool) {
	acl, err := readNFOAccessACL(file)
	if err != nil || acl == nil {
		return 0, false
	}
	return nfoACLGroupObj(acl), true
}

// nfoACLGroupObj is the ACL_GROUP_OBJ entry of an ACL a copy carries.
// One that does not parse reports rwx, so that it never lets a copy keep a
// mask that could widen the owning group.
func nfoACLGroupObj(acl []byte) os.FileMode {
	if group, _, ok := nfoACLGroupEntries(acl); ok {
		return group
	}
	return 0o7
}
