//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package nfo

import "os"

// Windows has no POSIX mode or owner to copy: a new file inherits the parent
// directory's ACL, and explicit ACEs of the original are not copied. The
// read-only attribute follows the create mode as before.
func restoreNFOStageMetadata(*os.File, nfoStageAccess, nfoWriteOperations) {}
