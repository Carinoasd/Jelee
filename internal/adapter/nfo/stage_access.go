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

// inheritedPerm is the 0777 permission a copy takes that inherited an access
// ACL of its own from its directory's default ACL, group being that ACL's
// owning-group entry. The group bits of such a copy set its mask and nothing
// else: the entry stays the default's, not the original's. The copy keeps the
// original's bits, mask included, unless the entry would give the owning
// group more under that mask than the original did (an original whose own
// entry is narrower than the default's); then it takes perm, whose mask is
// the owning group's effective permission and so also bounds the named
// entries the copy inherited.
func (a nfoStageAccess) inheritedPerm(group os.FileMode) os.FileMode {
	perm := a.original.Mode().Perm()
	if mask := perm >> 3 & 0o7; a.acl && group&mask&^a.aclGroup == 0 {
		return perm
	}
	return a.perm()
}
