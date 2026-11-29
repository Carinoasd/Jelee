//go:build linux

package nfo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

// noReplaceProbe wraps the native RENAME_NOREPLACE of a create rollback.
type noReplaceProbe struct {
	ops   nfoWriteOperations
	calls int
	// before runs inside a call, right before the real rename.
	before func(call int, root *os.Root)
	// fail replaces a call by an error that moved nothing.
	fail func(call int) error
	// report replaces the result of a rename that took effect.
	report func(call int) error
}

func newNoReplaceProbe() *noReplaceProbe {
	p := &noReplaceProbe{ops: nativeNFOWriteOperations()}
	base := p.ops.noReplaceRename
	p.ops.noReplaceRename = func(root *os.Root, from, to string) error {
		p.calls++
		if p.before != nil {
			p.before(p.calls, root)
		}
		if p.fail != nil {
			if err := p.fail(p.calls); err != nil {
				return err
			}
		}
		err := base(root, from, to)
		if err == nil && p.report != nil {
			return p.report(p.calls)
		}
		return err
	}
	return p
}

func createTargetIdentityForTest(t *testing.T, f *createFixture) nfoNativeIdentity {
	t.Helper()
	id, err := nativeIdentityWithin(f.directory, createTarget)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func checkCreateOutputKept(t *testing.T, f *createFixture, files *nfoCommitFiles) {
	t.Helper()
	names := files.plan.names()
	for _, name := range []string{names[1], names[2]} {
		if current, err := nativeIdentityWithin(f.directory, name); err != nil || current != files.output || !bytes.Equal(readFileOrFail(t, filepath.Join(f.path, name)), f.replacement.original) {
			t.Fatal("the token's output was lost at", name)
		}
	}
}

// P2-7 on the create target (Linux): the rollback moves the target to the
// token's rollback name with RENAME_NOREPLACE and decides by the moved object.
func TestNFOCreateRollbackMovesTheTargetAside(t *testing.T) {
	foreign := []byte("<movie><title>written by another program</title></movie>")
	for _, path := range []string{"settle", "abort"} {
		t.Run(path+"/unchanged_output_is_unlinked_at_the_rollback_name", func(t *testing.T) {
			f := newCreateFixture(t)
			files := f.mustStage()
			p := newNoReplaceProbe()
			phase, err := rollbackCreateForTest(t, f, files, path, p.ops)
			if phase != nfoSettleRolledBack || p.calls != 1 || path == "settle" && !errors.Is(err, ErrRolledBack) || path == "abort" && err != nil {
				t.Fatal("the own output was not taken away", phase, err, p.calls)
			}
			if f.targetExists() {
				t.Fatal("the target is still there")
			}
			checkSettleAbsentInCreate(t, f, files.plan.names()[3])
			checkCreateOutputKept(t, f, files)
		})
		t.Run(path+"/edited_output_is_moved_back", func(t *testing.T) {
			for _, edit := range []string{"appended", "same_size_and_time"} {
				f := newCreateFixture(t)
				files := f.mustStage()
				p := newNoReplaceProbe()
				var edited []byte
				p.ops.beforeUnlink = func(root *os.Root) {
					if edit == "appended" {
						edited = appendInPlaceForTest(t, root, createTarget)
					} else {
						edited = editKeepingSizeAndTime(t, root, createTarget)
					}
				}
				phase, err := rollbackCreateForTest(t, f, files, path, p.ops)
				if !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate || p.calls != 2 {
					t.Fatal("an edited output was taken away", edit, phase, err, p.calls)
				}
				if createTargetIdentityForTest(t, f) != files.output || !bytes.Equal(f.readTarget(), edited) {
					t.Fatal("the edited output is not back at the target", edit)
				}
				checkSettleAbsentInCreate(t, f, files.plan.names()[3])
			}
		})
	}
	t.Run("changed_before_the_hold_moves_nothing", func(t *testing.T) {
		// The target changed after the verification: the held output identity
		// refuses it before anything is renamed.
		f := newCreateFixture(t)
		files := f.mustStage()
		p := newNoReplaceProbe()
		var foreignID nfoNativeIdentity
		p.ops.beforeUnlink = func(root *os.Root) { foreignID = replaceCreateTargetForTest(t, root, foreign) }
		phase, err := rollbackCreateForTest(t, f, files, "settle", p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate || p.calls != 0 {
			t.Fatal("a changed target was moved", phase, err, p.calls)
		}
		if createTargetIdentityForTest(t, f) != foreignID || !bytes.Equal(f.readTarget(), foreign) {
			t.Fatal("the foreign object is not intact at the target")
		}
		checkSettleAbsentInCreate(t, f, files.plan.names()[3])
		checkCreateOutputKept(t, f, files)
	})
	t.Run("foreign_file_moved_aside_is_moved_back", func(t *testing.T) {
		// Another writer's rename lands right before the move takes effect,
		// after the output was held: that object moves aside and back.
		f := newCreateFixture(t)
		files := f.mustStage()
		p := newNoReplaceProbe()
		var foreignID nfoNativeIdentity
		p.before = func(call int, root *os.Root) {
			if call == 1 {
				foreignID = replaceCreateTargetForTest(t, root, foreign)
			}
		}
		phase, err := rollbackCreateForTest(t, f, files, "settle", p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate || p.calls != 2 {
			t.Fatal("a foreign object was taken away", phase, err, p.calls)
		}
		if createTargetIdentityForTest(t, f) != foreignID || !bytes.Equal(f.readTarget(), foreign) {
			t.Fatal("the foreign object is not back at the target")
		}
		checkSettleAbsentInCreate(t, f, files.plan.names()[3])
		checkCreateOutputKept(t, f, files)
	})
	t.Run("foreign_symlink_moved_aside_is_moved_back", func(t *testing.T) {
		f := newCreateFixture(t)
		files := f.mustStage()
		p := newNoReplaceProbe()
		p.before = func(call int, root *os.Root) {
			if call != 1 {
				return
			}
			if err := root.WriteFile("foreign.nfo", foreign, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := root.Symlink("foreign.nfo", "foreign.link"); err != nil {
				t.Fatal(err)
			}
			if err := root.Rename("foreign.link", createTarget); err != nil {
				t.Fatal(err)
			}
		}
		phase, err := rollbackCreateForTest(t, f, files, "settle", p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate || p.calls != 2 {
			t.Fatal("a foreign symlink was taken away", phase, err, p.calls)
		}
		if link, err := f.directory.Readlink(createTarget); err != nil || link != "foreign.nfo" {
			t.Fatal("the foreign symlink is not back at the target")
		}
		checkSettleAbsentInCreate(t, f, files.plan.names()[3])
		checkCreateOutputKept(t, f, files)
	})
	t.Run("move_back_blocked_keeps_the_object_aside", func(t *testing.T) {
		// The target name was taken again before the move back: neither
		// object is replaced; the moved one stays at the rollback name.
		f := newCreateFixture(t)
		files := f.mustStage()
		names := files.plan.names()
		p := newNoReplaceProbe()
		second := []byte("<movie><title>written again</title></movie>")
		var firstID, secondID nfoNativeIdentity
		p.before = func(call int, root *os.Root) {
			switch call {
			case 1:
				firstID = replaceCreateTargetForTest(t, root, foreign)
			case 2:
				secondID = replaceCreateTargetForTest(t, root, second)
			}
		}
		phase, err := rollbackCreateForTest(t, f, files, "settle", p.ops)
		if !errors.Is(err, ErrRollback) || phase != nfoSettleIndeterminate || p.calls != 2 {
			t.Fatal("an unproven move back was misreported", phase, err, p.calls)
		}
		if current, err := nativeIdentityWithin(f.directory, names[3]); err != nil || current != firstID || !bytes.Equal(readFileOrFail(t, filepath.Join(f.path, names[3])), foreign) {
			t.Fatal("the moved object is not kept at the rollback name")
		}
		if createTargetIdentityForTest(t, f) != secondID || !bytes.Equal(f.readTarget(), second) {
			t.Fatal("the object that took the name again was replaced")
		}
		checkCreateOutputKept(t, f, files)
	})
	t.Run("unsupported_falls_back_to_the_removal", func(t *testing.T) {
		for _, errno := range []error{unix.EINVAL, unix.ENOSYS, unix.EOPNOTSUPP, unix.EPERM} {
			f := newCreateFixture(t)
			files := f.mustStage()
			p := newNoReplaceProbe()
			p.fail = func(int) error { return errno }
			phase, err := rollbackCreateForTest(t, f, files, "settle", p.ops)
			if !errors.Is(err, ErrRolledBack) || phase != nfoSettleRolledBack || p.calls != 1 || f.targetExists() {
				t.Fatal("an unsupported rename did not fall back", errno, phase, err)
			}
			checkCreateOutputKept(t, f, files)
		}
	})
	t.Run("unsupported_after_a_foreign_rename_is_refused", func(t *testing.T) {
		// Nothing moved, but the target is no longer the held output: the
		// step is refused itself, not handed to the removal.
		f := newCreateFixture(t)
		files := f.mustStage()
		p := newNoReplaceProbe()
		var foreignID nfoNativeIdentity
		p.before = func(_ int, root *os.Root) { foreignID = replaceCreateTargetForTest(t, root, foreign) }
		p.fail = func(int) error { return unix.EINVAL }
		phase, err := rollbackCreateForTest(t, f, files, "settle", p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate || p.calls != 1 {
			t.Fatal("a changed target reached the removal", phase, err, p.calls)
		}
		if createTargetIdentityForTest(t, f) != foreignID || !bytes.Equal(f.readTarget(), foreign) {
			t.Fatal("the foreign object is not intact at the target")
		}
		checkCreateOutputKept(t, f, files)
	})
	t.Run("reported_failure_after_the_move_is_decided_by_the_names", func(t *testing.T) {
		f := newCreateFixture(t)
		files := f.mustStage()
		p := newNoReplaceProbe()
		p.report = func(int) error { return errors.New("owned injected rename report") }
		phase, err := rollbackCreateForTest(t, f, files, "settle", p.ops)
		if !errors.Is(err, ErrRolledBack) || phase != nfoSettleRolledBack || p.calls != 1 || f.targetExists() {
			t.Fatal("a reported failure was trusted over the observed names", phase, err, p.calls)
		}
		checkSettleAbsentInCreate(t, f, files.plan.names()[3])
		checkCreateOutputKept(t, f, files)
	})
}

// The refusal of a target changed before a move that did not happen is
// decided by moveAsideNFOCreateTarget itself, not by the removal's re-check.
func TestMoveAsideNFOCreateTargetRefusesATargetChangedBeforeAFailedMove(t *testing.T) {
	f := newCreateFixture(t)
	files := f.mustStage()
	if _, phase, err := f.settle(files, false, nativeNFOWriteOperations()); err != nil || phase != nfoSettleReplaced {
		t.Fatal(phase, err)
	}
	ops := nativeNFOWriteOperations()
	ops.noReplaceRename = func(root *os.Root, _, _ string) error {
		replaceCreateTargetForTest(t, root, []byte("<movie><title>foreign</title></movie>"))
		return unix.EINVAL
	}
	outcome, err := moveAsideNFOCreateTarget(f.directory, createTarget, files.plan.names()[3], files.output, f.replacement.original, ops)
	if outcome != nfoExchangeRefused || !errors.Is(err, ErrChanged) {
		t.Fatal("a changed target was reported as an unavailable move", outcome, err)
	}
}

type abruptCreateRollbackRecord struct {
	Token          [16]byte
	Filename       string
	Parent, Output [48]byte
	Replacement    []byte
}

// A real process killed right after the rollback moved the target aside
// leaves the output at the rollback name. A fresh process completes from the
// observed names: the settlement links the output again, the abort concludes
// without a target, and cleanup then leaves only what that outcome keeps.
func TestNFOCreateRollbackAbruptAfterTheMove(t *testing.T) {
	for _, recovery := range []string{"settle", "abort"} {
		t.Run(recovery, func(t *testing.T) {
			f := newCreateFixture(t)
			files := f.mustStage()
			names := files.plan.names()
			record, err := json.Marshal(abruptCreateRollbackRecord{files.plan.token, files.plan.filename, files.plan.parent.record, files.output.record, f.replacement.original})
			if err != nil {
				t.Fatal(err)
			}
			recordPath := filepath.Join(t.TempDir(), "files.json")
			if err := os.WriteFile(recordPath, record, 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNFOCreateRollbackAbruptHelper$", "-test.count=1")
			cmd.Env = append(os.Environ(), "JELEE_CREATE_ROLLBACK_ROOT="+f.path, "JELEE_CREATE_ROLLBACK_RECORD="+recordPath)
			_, err = cmd.CombinedOutput() // never print private child output
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 76 {
				t.Fatal("helper did not stop right after the move", err)
			}
			if f.targetExists() {
				t.Fatal("the target is still there after the move")
			}
			if current, err := nativeIdentityWithin(f.directory, names[3]); err != nil || current != files.output {
				t.Fatal("the output is not at the rollback name")
			}
			want := []string{}
			switch recovery {
			case "settle":
				phase, err := settleNFOCreateFiles(context.Background(), f.directory, *files, f.replacement.original, true, nil, nativeNFOWriteOperations())
				if err != nil || phase != nfoSettleReplaced || createTargetIdentityForTest(t, f) != files.output {
					t.Fatal("a fresh process did not complete the create", phase, err)
				}
				want = []string{createTarget}
			case "abort":
				phase, err := abortNFOCreateFiles(context.Background(), f.directory, *files, f.replacement.original, nativeNFOWriteOperations())
				if err != nil || phase != nfoSettleRolledBack || f.targetExists() {
					t.Fatal("a fresh process did not conclude the rollback", phase, err)
				}
			}
			checkSettleAbsentInCreate(t, f, names[3])
			input := domain.NFOWriteCommitCleanupInput{
				Lease:        domain.NFOWriteCommitCleanupLease{Token: cleanupTokenID(commitFileToken())},
				RootPath:     filepath.Dir(f.path),
				RelativePath: filepath.Base(f.path) + "/" + createTarget,
				Plan:         domain.NFOWriteCommitFilePlan{Version: domain.NFOWriteCommitCreatePlanVersion, TargetName: createTarget, ParentIdentity: files.plan.parent.record},
				Namespaces:   []domain.NFOWriteCommitCleanupNamespace{{OutputIdentity: files.output.record}},
			}
			if outcome, retained, err := cleanupWriter(t).CleanNFOWriteCommitFiles(context.Background(), input); err != nil || outcome != domain.NFOWriteCommitCleanupRemoved || retained != 0 {
				t.Fatal("cleanup after recovery failed", outcome, retained, err)
			}
			if got := f.names(); !slices.Equal(got, want) {
				t.Fatal("cleanup left or removed an unexpected name", got)
			}
		})
	}
}

func TestNFOCreateRollbackAbruptHelper(t *testing.T) {
	path := os.Getenv("JELEE_CREATE_ROLLBACK_ROOT")
	if path == "" {
		return
	}
	directory, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal("owned fixture operation failed")
	}
	data, err := os.ReadFile(os.Getenv("JELEE_CREATE_ROLLBACK_RECORD"))
	var r abruptCreateRollbackRecord
	if err != nil || json.Unmarshal(data, &r) != nil {
		t.Fatal("owned fixture operation failed")
	}
	files := nfoCommitFiles{plan: nfoCommitFilePlan{version: domain.NFOWriteCommitCreatePlanVersion, token: r.Token, filename: r.Filename, parent: nfoNativeIdentity{r.Parent}}, output: nfoNativeIdentity{r.Output}}
	// The sync after the link fails, so the settlement rolls its link back,
	// and the process dies as soon as the target was moved aside.
	ops := failFirstDirectorySync(nativeNFOWriteOperations())
	move := ops.noReplaceRename
	ops.noReplaceRename = func(root *os.Root, from, to string) error {
		if err := move(root, from, to); err != nil {
			return err
		}
		os.Exit(76)
		return nil
	}
	_, _ = settleNFOCreateFiles(context.Background(), directory, files, r.Replacement, false, nil, ops)
	t.Fatal("helper returned before the move boundary")
}
