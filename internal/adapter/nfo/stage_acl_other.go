//go:build !linux

package nfo

import "os"

// POSIX access ACLs are read on Linux only. FreeBSD's POSIX.1e ACLs also put
// the mask in the group bits but are not inspected; macOS ACLs leave the mode
// bits alone, and Windows copies nothing (see restoreNFOStageMetadata).
func nfoOriginalACLGroup(*os.Root, string, os.FileInfo) (os.FileMode, bool) { return 0, false }

func nfoInheritedACLGroup(*os.File) (os.FileMode, bool) { return 0, false }
