//go:build linux

package nfo

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func withUmask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

// fileOwner returns the permission bits together with setuid, setgid and
// sticky, so that a copied set-id bit fails every mode comparison.
func fileOwner(t *testing.T, path string) (os.FileMode, uint32, uint32) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky), st.Uid, st.Gid
}

func prepareMetadataFixture(t *testing.T, mode os.FileMode) settleFixtureState {
	t.Helper()
	path, directory, original, replacement := commitFilesFixture(t)
	if err := os.Chmod(filepath.Join(path, "movie.nfo"), mode); err != nil {
		t.Fatal(err)
	}
	files, err := prepareNFOCommitFiles(context.Background(), directory, "movie.nfo", original, replacement, commitFileToken(), nfoCommitFilePersistence{
		plan:  func(context.Context, nfoCommitFilePlan) error { return nil },
		ready: func(context.Context, nfoCommitFiles) error { return nil },
	}, nativeNFOWriteOperations())
	if err != nil {
		t.Fatal("prepare", err)
	}
	return settleFixtureState{path, directory, *files, original.original, replacement.original}
}

// P2-6: the output and rollback copies, and therefore the replaced and the
// restored target, keep the original's permission bits whatever the umask.
func TestNFOCommitFilesRestoreOriginalPermissionBits(t *testing.T) {
	withUmask(t, 0o077)
	for _, mode := range []os.FileMode{0o664, 0o640, 0o604, 0o444} {
		t.Run(mode.String(), func(t *testing.T) {
			s := prepareMetadataFixture(t, mode)
			names := s.files.plan.names()
			for _, name := range names {
				if got, _, _ := fileOwner(t, filepath.Join(s.path, name)); got != mode {
					t.Fatalf("%s mode %v, want %v", name, got, mode)
				}
			}
			if _, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, nativeNFOWriteOperations()); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := fileOwner(t, filepath.Join(s.path, "movie.nfo")); got != mode {
				t.Fatalf("replaced target mode %v, want %v", got, mode)
			}
			if _, err := abortNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, nativeNFOWriteOperations()); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := fileOwner(t, filepath.Join(s.path, "movie.nfo")); got != mode {
				t.Fatalf("restored target mode %v, want %v", got, mode)
			}
		})
	}
}

// P2-6: setuid and setgid of the original stay on the original object only;
// the copies, and therefore the replaced target, never take them.
func TestNFOCommitFilesNeverCopySetIDBits(t *testing.T) {
	withUmask(t, 0o022)
	s := prepareMetadataFixture(t, os.ModeSetuid|os.ModeSetgid|0o664)
	if got, _, _ := fileOwner(t, filepath.Join(s.path, "movie.nfo")); got != os.ModeSetuid|os.ModeSetgid|0o664 {
		t.Fatalf("fixture original mode %v", got)
	}
	names := s.files.plan.names()
	for _, name := range []string{names[1], names[2], names[3], names[4]} {
		if got, _, _ := fileOwner(t, filepath.Join(s.path, name)); got != 0o664 {
			t.Fatalf("%s mode %v, want %v", name, got, os.FileMode(0o664))
		}
	}
	if _, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, nativeNFOWriteOperations()); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := fileOwner(t, filepath.Join(s.path, "movie.nfo")); got != 0o664 {
		t.Fatalf("replaced target mode %v, want %v", got, os.FileMode(0o664))
	}
}

// foreignOwnerForTest is an owner and group other than this process's that
// the process may give a file: any as root, otherwise its own uid with a
// supplementary group (the test is skipped without one).
func foreignOwnerForTest(t *testing.T) (uid, gid int) {
	t.Helper()
	if os.Getuid() == 0 {
		return 65534, 65534
	}
	groups, _ := os.Getgroups()
	for _, g := range groups {
		if g != os.Getegid() {
			return os.Getuid(), g
		}
	}
	t.Skip("needs root or a supplementary group to give the original another owner")
	return 0, 0
}

// groupOnlyChown models an unprivileged member of the original's group:
// any change of the owner is refused (EPERM), the group alone is set for real.
func groupOnlyChown(file *os.File, uid, gid int) error {
	if uid != -1 {
		return &fs.PathError{Op: "fchown", Err: syscall.EPERM}
	}
	return file.Chown(uid, gid)
}

// P2-6: with the privilege to do so the copies take the original's owner and
// group. Without root a supplementary group still proves the group path.
func TestNFOCommitFilesRestoreOriginalOwnerWhenPermitted(t *testing.T) {
	uid, gid := foreignOwnerForTest(t)
	path, directory, original, replacement := commitFilesFixture(t)
	if err := os.Chmod(filepath.Join(path, "movie.nfo"), 0o664); err != nil {
		t.Fatal(err)
	}
	if err := os.Lchown(filepath.Join(path, "movie.nfo"), uid, gid); err != nil {
		t.Fatal(err)
	}
	files, err := prepareNFOCommitFiles(context.Background(), directory, "movie.nfo", original, replacement, commitFileToken(), nfoCommitFilePersistence{
		plan:  func(context.Context, nfoCommitFilePlan) error { return nil },
		ready: func(context.Context, nfoCommitFiles) error { return nil },
	}, nativeNFOWriteOperations())
	if err != nil {
		t.Fatal(err)
	}
	names := files.plan.names()
	for _, name := range []string{names[1], names[3]} {
		mode, gotUID, gotGID := fileOwner(t, filepath.Join(path, name))
		if int(gotUID) != uid || int(gotGID) != gid || mode != 0o664 {
			t.Fatalf("%s %v %d:%d, want 0664 %d:%d", name, mode, gotUID, gotGID, uid, gid)
		}
	}
	if _, err := settleNFOCommitFiles(context.Background(), directory, *files, original.original, replacement.original, 1, nil, nativeNFOWriteOperations()); err != nil {
		t.Fatal(err)
	}
	if _, gotUID, gotGID := fileOwner(t, filepath.Join(path, "movie.nfo")); int(gotUID) != uid || int(gotGID) != gid {
		t.Fatal("replaced target lost the original owner")
	}
}

// P2-6: the main unprivileged deployment (Jelee in the library's group, as in
// plex:media 0664) cannot take the original's owner but sets the group alone:
// the copies keep the group and its bits instead of lowering them, and the
// owner (this process) keeps read access.
func TestNFOCommitFilesRestoreTheGroupAloneWithoutOwnerPrivilege(t *testing.T) {
	withUmask(t, 0o022)
	uid, gid := foreignOwnerForTest(t)
	path, directory, original, replacement := commitFilesFixture(t)
	if err := os.Chmod(filepath.Join(path, "movie.nfo"), 0o664); err != nil {
		t.Fatal(err)
	}
	if err := os.Lchown(filepath.Join(path, "movie.nfo"), uid, gid); err != nil {
		t.Fatal(err)
	}
	ops := nativeNFOWriteOperations()
	ops.chown = groupOnlyChown
	files, err := prepareNFOCommitFiles(context.Background(), directory, "movie.nfo", original, replacement, commitFileToken(), nfoCommitFilePersistence{
		plan:  func(context.Context, nfoCommitFilePlan) error { return nil },
		ready: func(context.Context, nfoCommitFiles) error { return nil },
	}, ops)
	if err != nil {
		t.Fatal(err)
	}
	names := files.plan.names()
	for _, name := range []string{names[1], names[3]} {
		mode, gotUID, gotGID := fileOwner(t, filepath.Join(path, name))
		if int(gotUID) != os.Getuid() || int(gotGID) != gid || mode != 0o664 {
			t.Fatalf("%s %v %d:%d, want 0664 %d:%d", name, mode, gotUID, gotGID, os.Getuid(), gid)
		}
	}
	if _, err := settleNFOCommitFiles(context.Background(), directory, *files, original.original, replacement.original, 1, nil, nativeNFOWriteOperations()); err != nil {
		t.Fatal(err)
	}
	if mode, _, gotGID := fileOwner(t, filepath.Join(path, "movie.nfo")); int(gotGID) != gid || mode != 0o664 {
		t.Fatalf("replaced target %v group %d, want 0664 group %d", mode, gotGID, gid)
	}
}

// P2-6: the older in-directory replacement primitive stages its copies the
// same way: the replaced target and the backup it writes keep the original's
// permission bits whatever the umask.
func TestReplaceNFODocumentRestoresOriginalPermissionBits(t *testing.T) {
	withUmask(t, 0o077)
	path, directory, original, replacement := writeDocumentFixture(t)
	if err := os.Chmod(filepath.Join(path, "movie.nfo"), 0o664); err != nil {
		t.Fatal(err)
	}
	if err := replaceNFODocument(context.Background(), directory, "movie.nfo", original, replacement, 1); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"movie.nfo", nfoBackupName("movie.nfo", 0)} {
		if got, _, _ := fileOwner(t, filepath.Join(path, name)); got != 0o664 {
			t.Fatalf("%s mode %v, want %v", name, got, os.FileMode(0o664))
		}
	}
	checkNoNFOStages(t, path)
}

type fakeOriginalInfo struct {
	mode os.FileMode
	st   syscall.Stat_t
}

func (f fakeOriginalInfo) Name() string       { return "movie.nfo" }
func (f fakeOriginalInfo) Size() int64        { return 0 }
func (f fakeOriginalInfo) Mode() os.FileMode  { return f.mode }
func (f fakeOriginalInfo) ModTime() time.Time { return time.Time{} }
func (f fakeOriginalInfo) IsDir() bool        { return false }
func (f fakeOriginalInfo) Sys() any           { return &f.st }

// P2-6: without privilege the stage stays valid: the group that ends up owning
// the copy never gets more than the other bits, the owner can still read it,
// set-id bits are never copied, and an observation beats a reported success.
func TestRestoreNFOStageMetadataDegradesWithoutPrivilege(t *testing.T) {
	withUmask(t, 0o022)
	eperm := func(*os.File, int, int) error { return &fs.PathError{Op: "fchown", Err: syscall.EPERM} }
	silent := func(*os.File, int, int) error { return nil } // reports success, changes nothing
	for _, test := range []struct {
		name  string
		mode  os.FileMode
		chown func(*os.File, int, int) error
		chmod func(*os.File, os.FileMode) error
		want  os.FileMode
	}{
		{"group_lowered_to_other", 0o664, eperm, nil, 0o644},
		{"group_only_access", 0o060, eperm, nil, 0o400},
		{"other_only_access", 0o604, eperm, nil, 0o644},
		{"setid_never_copied", os.ModeSetuid | os.ModeSetgid | 0o664, eperm, nil, 0o644},
		{"reported_success_is_observed", 0o664, silent, nil, 0o644},
		{"chmod_failure_keeps_create_mode", 0o664, eperm, func(*os.File, os.FileMode) error { return syscall.EPERM }, 0o600},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			file, err := os.OpenFile(filepath.Join(dir, "stage"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = file.Close() }()
			ops := nativeNFOWriteOperations()
			ops.chown = test.chown
			if test.chmod != nil {
				ops.chmod = test.chmod
			}
			// The original belongs to another user and group.
			original := fakeOriginalInfo{mode: test.mode, st: syscall.Stat_t{Uid: uint32(os.Getuid()) + 1, Gid: uint32(os.Getgid()) + 1}}
			restoreNFOStageMetadata(file, nfoStageAccess{original: original}, ops)
			if got, _, _ := fileOwner(t, filepath.Join(dir, "stage")); got != test.want {
				t.Fatalf("mode %v, want %v", got, test.want)
			}
		})
	}
}

// P2-6: when only the owner cannot be restored, fchown(-1, gid) still gives
// the copy the original's group, so the group bits are kept rather than
// lowered and the owner (this process) gets read access added.
func TestRestoreNFOStageMetadataRestoresTheGroupAlone(t *testing.T) {
	withUmask(t, 0o022)
	_, gid := foreignOwnerForTest(t)
	for _, test := range []struct {
		name       string
		mode, want os.FileMode
	}{
		{"group_write_kept", 0o664, 0o664},
		{"group_only_access_kept", 0o060, 0o460},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			file, err := os.OpenFile(filepath.Join(dir, "stage"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = file.Close() }()
			ops := nativeNFOWriteOperations()
			ops.chown = groupOnlyChown
			// Another user owns the original; its group is one this process may set.
			original := fakeOriginalInfo{mode: test.mode, st: syscall.Stat_t{Uid: uint32(os.Getuid()) + 1, Gid: uint32(gid)}}
			restoreNFOStageMetadata(file, nfoStageAccess{original: original}, ops)
			if got, gotUID, gotGID := fileOwner(t, filepath.Join(dir, "stage")); got != test.want || int(gotGID) != gid || int(gotUID) != os.Getuid() {
				t.Fatalf("%v %d:%d, want %v %d:%d", got, gotUID, gotGID, test.want, os.Getuid(), gid)
			}
		})
	}
}
