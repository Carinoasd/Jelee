package nfo

import "os"

// nfoStageAccess is what a staged copy restores from the original it
// replaces or restores: the original as observed under the native lock (its
// permission bits, owner and group) and, where the original carries a POSIX
// access ACL, the permission its owning group effectively has. The group bits
// of such an original's mode are the ACL mask, which can exceed the owning
// group's own entry; a copy without the ACL would give the mask to the whole
// owning group.
type nfoStageAccess struct {
	original os.FileInfo
	aclGroup os.FileMode
	acl      bool
}

// observeNFOStageAccess reads the access ACL of the observed original through
// a handle of the same object (Linux; elsewhere the mode alone is used).
func observeNFOStageAccess(directory *os.Root, name string, original os.FileInfo) nfoStageAccess {
	group, acl := nfoOriginalACLGroup(directory, name, original)
	return nfoStageAccess{original: original, aclGroup: group, acl: acl}
}

// perm is the 0777 permission a copy without an ACL of its own takes: the
// original's bits, with the owning group's effective permission in place of
// an ACL mask.
func (a nfoStageAccess) perm() os.FileMode {
	perm := a.original.Mode().Perm()
	if a.acl {
		perm = perm&^0o070 | (a.aclGroup&0o7)<<3
	}
	return perm
}
