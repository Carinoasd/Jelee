//go:build windows || linux

package nfo

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// failFirstDirectorySync makes the directory sync right after the link fail,
// so the settlement undoes its link through rollbackNFOCreate.
func failFirstDirectorySync(ops nfoWriteOperations) nfoWriteOperations {
	syncs := 0
	sync := ops.syncDirectory
	ops.syncDirectory = func(r *os.Root) error {
		syncs++
		if syncs == 1 {
			return errors.New("owned injected directory sync failure")
		}
		return sync(r)
	}
	return ops
}

// rollbackCreateForTest runs the undo of a linked create along one of its two
// production paths: a settlement whose post-link sync fails, or an abort
// after the link (a cancellation).
func rollbackCreateForTest(t *testing.T, f *createFixture, files *nfoCommitFiles, path string, ops nfoWriteOperations) (nfoSettlePhase, error) {
	t.Helper()
	if path == "settle" {
		_, phase, err := f.settle(files, false, failFirstDirectorySync(ops))
		return phase, err
	}
	if _, phase, err := f.settle(files, false, nativeNFOWriteOperations()); err != nil || phase != nfoSettleReplaced {
		t.Fatal("link before the abort failed", phase, err)
	}
	return abortNFOCreateFiles(context.Background(), f.directory, *files, f.replacement.original, ops)
}

// P2-7 on the create target: the rollback verifies that the target is the
// token's output and then takes the name away. Another writer's object
// renamed onto the target after that verification (as Sonarr's temporary file
// and rename does) must survive with the name, and the token must not report
// a rollback. On Linux the held output refuses it before anything moves (an
// object arriving at the instant of the move is moved back, see the Linux
// tests); on the fallback (no RENAME_NOREPLACE, the only path on Windows) the
// target is observed again right before the removal.
func TestNFOCreateRollbackNeverRemovesAnObjectRenamedOntoTheTarget(t *testing.T) {
	foreign := []byte("<movie><title>written by another program</title></movie>")
	for _, path := range []string{"settle", "abort"} {
		for _, variant := range []string{"native", "fallback"} {
			t.Run(path+"/"+variant, func(t *testing.T) {
				f := newCreateFixture(t)
				files := f.mustStage()
				names := files.plan.names()
				ops := nativeNFOWriteOperations()
				if variant == "fallback" {
					ops.noReplaceRename = nil
				}
				raced := 0
				var foreignID nfoNativeIdentity
				ops.beforeUnlink = func(root *os.Root) {
					raced++
					foreignID = replaceCreateTargetForTest(t, root, foreign)
				}
				phase, err := rollbackCreateForTest(t, f, files, path, ops)
				if !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate || raced != 1 {
					t.Fatal("the rollback removed or misreported another writer's object", phase, err, raced)
				}
				if current, err := nativeIdentityWithin(f.directory, createTarget); err != nil || current != foreignID || !bytes.Equal(f.readTarget(), foreign) {
					t.Fatal("the other writer's object is not intact at the target")
				}
				for _, name := range []string{names[1], names[2]} {
					if current, err := nativeIdentityWithin(f.directory, name); err != nil || current != files.output || !bytes.Equal(readFileOrFail(t, filepath.Join(f.path, name)), f.replacement.original) {
						t.Fatal("the rollback lost the token's output", name)
					}
				}
				checkSettleAbsentInCreate(t, f, names[3])
			})
		}
	}
}

func checkSettleAbsentInCreate(t *testing.T, f *createFixture, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := f.directory.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("name should be absent", name)
		}
	}
}

// replaceCreateTargetForTest puts another writer's object at the target with
// a temporary file and a rename, as Sonarr or Radarr update an NFO.
func replaceCreateTargetForTest(t *testing.T, root *os.Root, data []byte) nfoNativeIdentity {
	t.Helper()
	if err := root.WriteFile("other.tmp", data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename("other.tmp", createTarget); err != nil {
		t.Fatal(err)
	}
	id, err := nativeIdentityWithin(root, createTarget)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A rollback that died right after moving the target aside leaves the
// output at the rollback name. Settle and abort complete from there, and an
// object there that is not exactly the output (another writer's object the
// move displaced, or the output edited in place) is kept for a person.
func TestNFOCreateResumesARollbackInterruptedAfterTheMove(t *testing.T) {
	linked := func(t *testing.T) (*createFixture, *nfoCommitFiles) {
		t.Helper()
		f := newCreateFixture(t)
		files := f.mustStage()
		if _, phase, err := f.settle(files, false, nativeNFOWriteOperations()); err != nil || phase != nfoSettleReplaced {
			t.Fatal("link failed", phase, err)
		}
		return f, files
	}
	moveAside := func(t *testing.T, f *createFixture, files *nfoCommitFiles) {
		t.Helper()
		if err := f.directory.Rename(createTarget, files.plan.names()[3]); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("own_output_settles_again", func(t *testing.T) {
		f, files := linked(t)
		moveAside(t, f, files)
		phases, phase, err := f.settle(files, true, nativeNFOWriteOperations())
		if err != nil || phase != nfoSettleReplaced || !slices.Equal(phases, []nfoSettlePhase{nfoSettleBackedUp, nfoSettleReplaced}) {
			t.Fatal("the interrupted rollback was not resumed", phase, err, phases)
		}
		if current, err := nativeIdentityWithin(f.directory, createTarget); err != nil || current != files.output {
			t.Fatal("the target is not the output")
		}
		checkSettleAbsentInCreate(t, f, files.plan.names()[3])
	})
	t.Run("own_output_aborts", func(t *testing.T) {
		f, files := linked(t)
		moveAside(t, f, files)
		phase, err := abortNFOCreateFiles(context.Background(), f.directory, *files, f.replacement.original, nativeNFOWriteOperations())
		if err != nil || phase != nfoSettleRolledBack || f.targetExists() {
			t.Fatal("the interrupted rollback was not concluded", phase, err)
		}
		checkSettleAbsentInCreate(t, f, files.plan.names()[3])
		for _, name := range []string{files.plan.names()[1], files.plan.names()[2]} {
			if !bytes.Equal(readFileOrFail(t, filepath.Join(f.path, name)), f.replacement.original) {
				t.Fatal("the abort removed a token name", name)
			}
		}
	})
	for _, kind := range []string{"foreign_object", "edited_output"} {
		t.Run(kind+"_aside_is_kept", func(t *testing.T) {
			f, files := linked(t)
			aside := filepath.Join(f.path, files.plan.names()[3])
			if kind == "foreign_object" {
				replaceCreateTargetForTest(t, f.directory, []byte("<movie><title>moved aside, not back</title></movie>"))
			}
			moveAside(t, f, files)
			if kind == "edited_output" {
				edit, err := os.OpenFile(aside, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := edit.WriteString("<!--edited-->"); err != nil || edit.Close() != nil {
					t.Fatal(err)
				}
			}
			kept := readFileOrFail(t, aside)
			keptID, err := nativeIdentityWithin(f.directory, files.plan.names()[3])
			if err != nil {
				t.Fatal(err)
			}
			for _, call := range []func() (nfoSettlePhase, error){
				func() (nfoSettlePhase, error) {
					_, phase, err := f.settle(files, true, nativeNFOWriteOperations())
					return phase, err
				},
				func() (nfoSettlePhase, error) {
					return abortNFOCreateFiles(context.Background(), f.directory, *files, f.replacement.original, nativeNFOWriteOperations())
				},
			} {
				if phase, err := call(); !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate {
					t.Fatal("an object at the rollback name was accepted", phase, err)
				}
				if current, err := nativeIdentityWithin(f.directory, files.plan.names()[3]); err != nil || current != keptID || !bytes.Equal(readFileOrFail(t, aside), kept) {
					t.Fatal("the object at the rollback name changed")
				}
				if f.targetExists() {
					t.Fatal("recovery created a target")
				}
			}
		})
	}
	t.Run("without_phase_one_a_stray_rollback_name_is_refused", func(t *testing.T) {
		// Only a link (after phase 1) can be rolled back: a rollback name
		// without phase 1 is never taken for a leftover of this token.
		f := newCreateFixture(t)
		files := f.mustStage()
		names := files.plan.names()
		if err := f.directory.Link(names[1], names[3]); err != nil {
			t.Fatal(err)
		}
		phases, phase, err := f.settle(files, false, nativeNFOWriteOperations())
		if !errors.Is(err, ErrChanged) || phase != nfoSettleUnchanged || len(phases) != 0 || f.targetExists() {
			t.Fatal("a stray rollback name was removed or linked over", phase, err, phases)
		}
		if _, err := f.directory.Lstat(names[3]); err != nil {
			t.Fatal("the stray rollback name was removed")
		}
	})
}
