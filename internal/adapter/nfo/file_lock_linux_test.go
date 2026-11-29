//go:build linux

package nfo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// P2-8: the object a planted sidecar link points at is not even opened. The
// inotify watch reports any open of the target.
func TestNFOFileLockDoesNotOpenSymlinkTarget(t *testing.T) {
	path := t.TempDir()
	dir := lockTestRoot(t, path)
	target := filepath.Join(path, "user-file")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(lockNameKey("movie.nfo")))
	if err := os.Symlink("user-file", filepath.Join(path, ".jelee-nfo-"+hex.EncodeToString(digest[:])+".lock")); err != nil {
		t.Fatal(err)
	}
	watch, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Skip("inotify unavailable")
	}
	defer func() { _ = unix.Close(watch) }()
	if _, err := unix.InotifyAddWatch(watch, target, unix.IN_OPEN); err != nil {
		t.Skip("inotify unavailable")
	}
	if _, err := lockNFOFile(context.Background(), dir, "movie.nfo"); !errors.Is(err, ErrFileLock) {
		t.Fatal("symlink sidecar accepted", err)
	}
	buf := make([]byte, 4096)
	if n, err := unix.Read(watch, buf); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatal("lock opened the symlink target")
	}
}

// P2-8 end to end: a planted dangling link at the sidecar name of an absent
// NFO must not create the target, which only link(2) may create.
func TestNFOCreateFilesPlantedLockSymlinkCreatesNothing(t *testing.T) {
	path := t.TempDir()
	dir := lockTestRoot(t, path)
	digest := sha256.Sum256([]byte(lockNameKey("movie.nfo")))
	sidecar := filepath.Join(path, ".jelee-nfo-"+hex.EncodeToString(digest[:])+".lock")
	if err := os.Symlink("movie.nfo", sidecar); err != nil {
		t.Fatal(err)
	}
	replacement := editDocument(t, []byte("<movie><title>new</title></movie>"))
	persist := nfoCommitFilePersistence{
		plan:     func(context.Context, nfoCommitFilePlan) error { return nil },
		progress: func(context.Context, nfoCommitFiles) error { return nil },
		ready:    func(context.Context, nfoCommitFiles) error { return nil },
	}
	if _, err := prepareNFOCreateFiles(context.Background(), dir, "movie.nfo", replacement, commitFileToken(), persist, nativeNFOWriteOperations()); !errors.Is(err, ErrFileLock) {
		t.Fatal("planted sidecar link accepted", err)
	}
	if _, err := os.Lstat(filepath.Join(path, "movie.nfo")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the lock created the absent target")
	}
	// Once the link is gone the same create proceeds.
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareNFOCreateFiles(context.Background(), dir, "movie.nfo", replacement, commitFileToken(), persist, nativeNFOWriteOperations()); err != nil {
		t.Fatal("create after removing the planted link", err)
	}
}
