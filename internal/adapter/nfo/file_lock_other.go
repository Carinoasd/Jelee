//go:build !windows && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package nfo

import "os"

func lockNameKey(name string) string { return name }

// Locking is unsupported here: refuse before any filesystem effect.
func openNFOLockSidecar(*os.Root, string) (*os.File, error) { return nil, ErrFileLock }
func safeLockInfo(info os.FileInfo) bool                    { return false }
func tryFileLock(file *os.File) (bool, error)               { return false, ErrFileLock }
func unlockFile(file *os.File) error                        { return ErrFileLock }
