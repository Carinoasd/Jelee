//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package nfo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestNFOFileLockRejectsSymlinkWithoutChangingTarget(t *testing.T) {
	path := t.TempDir()
	dir := lockTestRoot(t, path)
	digest := sha256.Sum256([]byte(lockNameKey("movie.nfo")))
	sidecar := filepath.Join(path, ".jelee-nfo-"+hex.EncodeToString(digest[:])+".lock")
	target := filepath.Join(path, "user-file")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, sidecar); err != nil {
		t.Fatal(err)
	}
	if _, err := lockNFOFile(context.Background(), dir, "movie.nfo"); err != ErrFileLock {
		t.Fatal("symlink sidecar accepted")
	}
	info, err := os.Stat(target)
	if err != nil || info.Size() != 0 {
		t.Fatal("symlink target changed")
	}
}

// P2-8: a symlink planted at the sidecar name inside the held directory is
// neither followed nor created through, whatever it points at.
func TestNFOFileLockRefusesInRootSymlinkSidecar(t *testing.T) {
	for _, target := range []string{"movie.nfo", "sub/planted.nfo", "user-file", "fifo", "sub"} {
		t.Run(strings.ReplaceAll(target, "/", "_"), func(t *testing.T) {
			path := t.TempDir()
			dir := lockTestRoot(t, path)
			if err := os.Mkdir(filepath.Join(path, "sub"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "user-file"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(filepath.Join(path, "fifo"), 0o600); err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256([]byte(lockNameKey("movie.nfo")))
			sidecar := filepath.Join(path, ".jelee-nfo-"+hex.EncodeToString(digest[:])+".lock")
			if err := os.Symlink(target, sidecar); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadDir(path)
			if err != nil {
				t.Fatal(err)
			}
			if lock, err := lockNFOFile(context.Background(), dir, "movie.nfo"); !errors.Is(err, ErrFileLock) || lock != nil {
				t.Fatal("symlink sidecar accepted", err)
			}
			for _, absent := range []string{"movie.nfo", "sub/planted.nfo"} {
				if _, err := os.Lstat(filepath.Join(path, filepath.FromSlash(absent))); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("lock created the symlink target", absent)
				}
			}
			after, err := os.ReadDir(path)
			if err != nil || len(after) != len(before) {
				t.Fatal("lock changed the directory")
			}
			if info, err := os.Lstat(sidecar); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatal("planted link changed")
			}
		})
	}
}
