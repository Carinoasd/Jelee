package main

import (
	"math"
	"os"
	"syscall"
)

func privateFixtureRoot(info os.FileInfo) bool {
	state, ok := info.Sys().(*syscall.Stat_t)
	// Linux uids are uint32; the range check makes the conversion exact.
	euid := os.Geteuid()
	if euid < 0 || euid > math.MaxUint32 {
		return false
	}
	return ok && state.Uid == uint32(euid) && info.IsDir() && info.Mode().Perm() == 0700
}
