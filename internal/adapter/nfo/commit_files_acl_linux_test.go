//go:build linux

package nfo

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// aclEntryForTest is one entry of a POSIX ACL in the kernel's xattr layout.
type aclEntryForTest struct {
	tag, perm uint16
	id        uint32
}

const (
	aclUserObjForTest  = 0x01
	aclUserForTest     = 0x02
	aclGroupObjForTest = 0x04
	aclGroupForTest    = 0x08
	aclMaskForTest     = 0x10
	aclOtherForTest    = 0x20
	aclNoIDForTest     = 0xffffffff
)

func encodeACLForTest(entries ...aclEntryForTest) []byte {
	out := binary.LittleEndian.AppendUint32(nil, 2)
	for _, e := range entries {
		out = binary.LittleEndian.AppendUint16(out, e.tag)
		out = binary.LittleEndian.AppendUint16(out, e.perm)
		out = binary.LittleEndian.AppendUint32(out, e.id)
	}
	return out
}

// setACLForTest sets a POSIX ACL xattr, skipping where the filesystem keeps
// none (setfacl is not needed: the kernel takes the raw layout).
func setACLForTest(t *testing.T, path, name string, acl []byte) {
	t.Helper()
	if err := unix.Setxattr(path, name, acl, 0); err != nil {
		if errors.Is(err, unix.EOPNOTSUPP) {
			t.Skip("the test filesystem keeps no POSIX ACLs")
		}
		t.Fatal(err)
	}
}

// accessACLForTest returns the access ACL of path, nil without one.
func accessACLForTest(t *testing.T, path string) []byte {
	t.Helper()
	buf := make([]byte, 4096)
	n, err := unix.Getxattr(path, "system.posix_acl_access", buf)
	if errors.Is(err, unix.ENODATA) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf[:n]
}

// P2-6: with a POSIX access ACL the group bits of st_mode are the ACL mask,
// not the owning group's entry. The copies carry no ACL, so they must give
// the owning group its effective permission (entry AND mask), never the mask:
// otherwise a group limited to reading by its ACL entry could write the
// replaced or restored target.
func TestNFOCommitFilesNeverWidenTheOwningGroupOfAnACLOriginal(t *testing.T) {
	withUmask(t, 0o022)
	for _, test := range []struct {
		name            string
		group, mask     uint16
		mode, wantCopy  os.FileMode
		namedUserAccess uint16
	}{
		{"group_read_under_write_mask", 4, 6, 0o664, 0o644, 6},
		{"group_none_under_write_mask", 0, 6, 0o664, 0o604, 6},
		{"group_write_under_read_mask", 6, 4, 0o644, 0o644, 6},
		{"group_write_under_write_mask", 6, 6, 0o664, 0o664, 4},
	} {
		t.Run(test.name, func(t *testing.T) {
			path, directory, original, replacement := commitFilesFixture(t)
			target := filepath.Join(path, "movie.nfo")
			if err := os.Chmod(target, 0o644); err != nil {
				t.Fatal(err)
			}
			setACLForTest(t, target, "system.posix_acl_access", encodeACLForTest(
				aclEntryForTest{aclUserObjForTest, 6, aclNoIDForTest},
				aclEntryForTest{aclUserForTest, test.namedUserAccess, 65534},
				aclEntryForTest{aclGroupObjForTest, test.group, aclNoIDForTest},
				aclEntryForTest{aclMaskForTest, test.mask, aclNoIDForTest},
				aclEntryForTest{aclOtherForTest, 4, aclNoIDForTest},
			))
			if got, _, _ := fileOwner(t, target); got != test.mode {
				t.Fatalf("fixture st_mode %v, want %v", got, test.mode)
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
				if got, _, _ := fileOwner(t, filepath.Join(path, name)); got != test.wantCopy {
					t.Fatalf("%s mode %v, want %v", name, got, test.wantCopy)
				}
				if accessACLForTest(t, filepath.Join(path, name)) != nil {
					t.Fatalf("%s carries an access ACL", name)
				}
			}
			if _, err := settleNFOCommitFiles(context.Background(), directory, *files, original.original, replacement.original, 1, nil, nativeNFOWriteOperations()); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := fileOwner(t, target); got != test.wantCopy {
				t.Fatalf("replaced target mode %v, want %v", got, test.wantCopy)
			}
			if _, err := abortNFOCommitFiles(context.Background(), directory, *files, original.original, replacement.original, nativeNFOWriteOperations()); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := fileOwner(t, target); got != test.wantCopy {
				t.Fatalf("restored target mode %v, want %v", got, test.wantCopy)
			}
		})
	}
}

// P2-6: a copy created in a directory with a default ACL inherits an access
// ACL of its own; its group bits are then its mask too, so the original's
// mask is restored there and the inherited named entries keep their access.
func TestNFOCommitFilesKeepTheMaskOfAnInheritedACL(t *testing.T) {
	withUmask(t, 0o022)
	path, directory, original, replacement := commitFilesFixture(t)
	target := filepath.Join(path, "movie.nfo")
	acl := encodeACLForTest(
		aclEntryForTest{aclUserObjForTest, 6, aclNoIDForTest},
		aclEntryForTest{aclGroupObjForTest, 4, aclNoIDForTest},
		aclEntryForTest{aclGroupForTest, 6, 65534},
		aclEntryForTest{aclMaskForTest, 6, aclNoIDForTest},
		aclEntryForTest{aclOtherForTest, 4, aclNoIDForTest},
	)
	setACLForTest(t, path, "system.posix_acl_default", acl)
	setACLForTest(t, target, "system.posix_acl_access", acl)
	files, err := prepareNFOCommitFiles(context.Background(), directory, "movie.nfo", original, replacement, commitFileToken(), nfoCommitFilePersistence{
		plan:  func(context.Context, nfoCommitFilePlan) error { return nil },
		ready: func(context.Context, nfoCommitFiles) error { return nil },
	}, nativeNFOWriteOperations())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settleNFOCommitFiles(context.Background(), directory, *files, original.original, replacement.original, 1, nil, nativeNFOWriteOperations()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"movie.nfo", files.plan.names()[3]} {
		if got, _, _ := fileOwner(t, filepath.Join(path, name)); got != 0o664 {
			t.Fatalf("%s mode %v, want %v", name, got, os.FileMode(0o664))
		}
		if got := accessACLForTest(t, filepath.Join(path, name)); !bytes.Equal(got, acl) {
			t.Fatalf("%s access ACL %x, want the inherited %x", name, got, acl)
		}
	}
}

// P2-6: the older in-directory replacement primitive stages its copies the
// same way: an ACL mask never becomes the owning group's permission.
func TestReplaceNFODocumentNeverWidensTheOwningGroupOfAnACLOriginal(t *testing.T) {
	withUmask(t, 0o022)
	path, directory, original, replacement := writeDocumentFixture(t)
	target := filepath.Join(path, "movie.nfo")
	setACLForTest(t, target, "system.posix_acl_access", encodeACLForTest(
		aclEntryForTest{aclUserObjForTest, 6, aclNoIDForTest},
		aclEntryForTest{aclUserForTest, 6, 65534},
		aclEntryForTest{aclGroupObjForTest, 4, aclNoIDForTest},
		aclEntryForTest{aclMaskForTest, 6, aclNoIDForTest},
		aclEntryForTest{aclOtherForTest, 4, aclNoIDForTest},
	))
	if err := replaceNFODocument(context.Background(), directory, "movie.nfo", original, replacement, 1); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"movie.nfo", nfoBackupName("movie.nfo", 0)} {
		if got, _, _ := fileOwner(t, filepath.Join(path, name)); got != 0o644 {
			t.Fatalf("%s mode %v, want %v", name, got, os.FileMode(0o644))
		}
	}
	checkNoNFOStages(t, path)
}

// readOnlyOwningGroupACLForTest is an access ACL under which the owning group
// may only read while the mask, and so the group bits of st_mode (0664), allow
// writing: user::rw- user:65534:rw- group::r-- mask::rw- other::r--.
func readOnlyOwningGroupACLForTest() []byte {
	return encodeACLForTest(
		aclEntryForTest{aclUserObjForTest, 6, aclNoIDForTest},
		aclEntryForTest{aclUserForTest, 6, 65534},
		aclEntryForTest{aclGroupObjForTest, 4, aclNoIDForTest},
		aclEntryForTest{aclMaskForTest, 6, aclNoIDForTest},
		aclEntryForTest{aclOtherForTest, 4, aclNoIDForTest},
	)
}

// failingChmodForTest models fchmod refused right after a successful fchown:
// root with CAP_CHOWN but not CAP_FOWNER no longer owns the copy it gave away.
func failingChmodForTest(*os.File, os.FileMode) error {
	return &os.PathError{Op: "fchmod", Err: unix.EPERM}
}

// P2-6: a copy whose fchmod fails keeps its create mode, so that mode gives
// the owning group its effective permission too, never the ACL mask. Under a
// umask that keeps group write (0002, common on shared libraries) the mask
// would let a group its ACL limits to reading write the replaced target or
// the restored one.
func TestNFOCommitFilesCreateModeNeverWidensTheOwningGroupOfAnACLOriginal(t *testing.T) {
	withUmask(t, 0o002)
	path, directory, original, replacement := commitFilesFixture(t)
	target := filepath.Join(path, "movie.nfo")
	setACLForTest(t, target, "system.posix_acl_access", readOnlyOwningGroupACLForTest())
	if got, _, _ := fileOwner(t, target); got != 0o664 {
		t.Fatalf("fixture st_mode %v, want %v", got, os.FileMode(0o664))
	}
	ops := nativeNFOWriteOperations()
	ops.chmod = failingChmodForTest
	files, err := prepareNFOCommitFiles(context.Background(), directory, "movie.nfo", original, replacement, commitFileToken(), nfoCommitFilePersistence{
		plan:  func(context.Context, nfoCommitFilePlan) error { return nil },
		ready: func(context.Context, nfoCommitFiles) error { return nil },
	}, ops)
	if err != nil {
		t.Fatal(err)
	}
	// names[0] pins the original itself; the other four are the two copies.
	names := files.plan.names()
	for _, name := range names[1:] {
		if got, _, _ := fileOwner(t, filepath.Join(path, name)); got != 0o644 {
			t.Fatalf("%s mode %v, want %v", name, got, os.FileMode(0o644))
		}
	}
	if _, err := settleNFOCommitFiles(context.Background(), directory, *files, original.original, replacement.original, 1, nil, nativeNFOWriteOperations()); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := fileOwner(t, target); got != 0o644 {
		t.Fatalf("replaced target mode %v, want %v", got, os.FileMode(0o644))
	}
	if _, err := abortNFOCommitFiles(context.Background(), directory, *files, original.original, replacement.original, nativeNFOWriteOperations()); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := fileOwner(t, target); got != 0o644 {
		t.Fatalf("restored target mode %v, want %v", got, os.FileMode(0o644))
	}
}

// P2-6: the older in-directory replacement primitive creates its copies with
// the same mode: when fchmod fails, neither the replaced target nor the backup
// it writes gives the owning group the ACL mask.
func TestReplaceNFODocumentCreateModeNeverWidensTheOwningGroupOfAnACLOriginal(t *testing.T) {
	withUmask(t, 0o002)
	path, directory, original, replacement := writeDocumentFixture(t)
	setACLForTest(t, filepath.Join(path, "movie.nfo"), "system.posix_acl_access", readOnlyOwningGroupACLForTest())
	ops := nativeNFOWriteOperations()
	ops.chmod = failingChmodForTest
	if err := replaceNFODocumentWithOperations(context.Background(), directory, "movie.nfo", original, replacement, 1, ops); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"movie.nfo", nfoBackupName("movie.nfo", 0)} {
		if got, _, _ := fileOwner(t, filepath.Join(path, name)); got != 0o644 {
			t.Fatalf("%s mode %v, want %v", name, got, os.FileMode(0o644))
		}
	}
	checkNoNFOStages(t, path)
}

func TestNFOACLOwningGroupReadsTheKernelLayout(t *testing.T) {
	full := encodeACLForTest(
		aclEntryForTest{aclUserObjForTest, 6, aclNoIDForTest},
		aclEntryForTest{aclUserForTest, 7, 1000},
		aclEntryForTest{aclGroupObjForTest, 6, aclNoIDForTest},
		aclEntryForTest{aclGroupForTest, 7, 1000},
		aclEntryForTest{aclMaskForTest, 5, aclNoIDForTest},
		aclEntryForTest{aclOtherForTest, 0, aclNoIDForTest},
	)
	if perm, ok := nfoACLOwningGroup(full); !ok || perm != 0o4 {
		t.Fatal("group entry AND mask", perm, ok)
	}
	// A minimal ACL has no mask: the group entry alone applies.
	minimal := encodeACLForTest(
		aclEntryForTest{aclUserObjForTest, 6, aclNoIDForTest},
		aclEntryForTest{aclGroupObjForTest, 5, aclNoIDForTest},
		aclEntryForTest{aclOtherForTest, 4, aclNoIDForTest},
	)
	if perm, ok := nfoACLOwningGroup(minimal); !ok || perm != 0o5 {
		t.Fatal("minimal ACL", perm, ok)
	}
	version1 := append([]byte{1, 0, 0, 0}, full[4:]...)
	noGroup := encodeACLForTest(aclEntryForTest{aclUserObjForTest, 6, aclNoIDForTest}, aclEntryForTest{aclOtherForTest, 4, aclNoIDForTest})
	for _, bad := range [][]byte{nil, {2, 0, 0}, full[:len(full)-1], version1, noGroup} {
		if _, ok := nfoACLOwningGroup(bad); ok {
			t.Fatalf("malformed ACL %x accepted", bad)
		}
	}
}

// What cannot be read, or a name that no longer holds the observed object,
// gives the owning group nothing; a plain mode is used only without an ACL.
func TestObserveNFOStageAccessIsConservative(t *testing.T) {
	path := t.TempDir()
	directory := lockTestRoot(t, path)
	for name, mode := range map[string]os.FileMode{"plain.nfo": 0o664, "other.nfo": 0o664} {
		if err := os.WriteFile(filepath.Join(path, name), []byte("<movie/>"), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(path, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	plain, err := os.Lstat(filepath.Join(path, "plain.nfo"))
	if err != nil {
		t.Fatal(err)
	}
	if access := observeNFOStageAccess(directory, "plain.nfo", plain); access.acl || access.perm() != 0o664 {
		t.Fatal("a file without an ACL keeps its mode", access.acl, access.perm())
	}
	for _, name := range []string{"other.nfo", "missing.nfo"} {
		if access := observeNFOStageAccess(directory, name, plain); !access.acl || access.perm() != 0o604 {
			t.Fatal("an unproven observation kept the group bits", name, access.perm())
		}
	}
}
