//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package nfo

import (
	"math"
	"os"
	"syscall"
)

// restoreNFOStageMetadata gives a file this process just created (exclusively,
// still open and empty) the permission bits of the original it replaces or
// restores, and its owner and group where the process may change them. Only
// the 0777 bits are copied: setuid, setgid and sticky never are. An original
// with a POSIX access ACL reports its mask in the group bits, and the copy
// carries no ACL, so its group bits are the owning group's effective
// permission (the group entry AND the mask) instead. A copy that inherited an
// access ACL of its own from the directory's default ACL has its own mask in
// the group bits, and its owning-group entry is the default's: it takes the
// original's mask unless that entry would then give the owning group more
// than the original did, and the owning group's effective permission
// otherwise (see nfoStageAccess.inheritedPerm). Named ACL entries are never
// copied. Ownership is best effort: without privilege fchown fails
// (EPERM, or EINVAL for an ID not mapped in a user namespace) and the file
// keeps this process's owner; a member of the original group may still set
// the group alone. The result is then observed rather than trusted: when the
// group could not be restored the group bits are lowered to the other bits,
// so the group that now owns the file gets no more access than anyone else;
// when the owner could not be restored the owner (this process) keeps read
// access so the protocol can verify the bytes. A failing fchmod keeps what
// the create mode, nfoStageAccess.perm, gave the copy; for an original
// without an ACL that is what the copy had before this restoration existed.
// Nothing is reported: the stage stays valid either way.
func restoreNFOStageMetadata(file *os.File, access nfoStageAccess, ops nfoWriteOperations) {
	original := access.original
	if file == nil || original == nil || ops.chmod == nil {
		return
	}
	owner := func() (uint32, uint32, bool) {
		info, err := file.Stat()
		if err != nil {
			return 0, 0, false
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, 0, false
		}
		return st.Uid, st.Gid, true
	}
	want, known := original.Sys().(*syscall.Stat_t)
	// Out-of-range IDs (and the -1 "unchanged" value) are never passed on.
	if known && ops.chown != nil && uint64(want.Uid) <= math.MaxInt32 && uint64(want.Gid) <= math.MaxInt32 {
		uid, gid := int(want.Uid), int(want.Gid)
		if haveUID, haveGID, ok := owner(); ok && (haveUID != want.Uid || haveGID != want.Gid) {
			if ops.chown(file, uid, gid) != nil && haveGID != want.Gid {
				_ = ops.chown(file, -1, gid)
			}
		}
	}
	mode := access.perm()
	if access.acl {
		if group, inherited := nfoInheritedACLGroup(file); inherited {
			mode = access.inheritedPerm(group)
		}
	}
	haveUID, haveGID, observed := owner()
	if !known || !observed || haveGID != want.Gid {
		mode = mode&^0o070 | (mode&0o007)<<3
	}
	if !known || !observed || haveUID != want.Uid {
		mode |= 0o400
	}
	_ = ops.chmod(file, mode)
}
