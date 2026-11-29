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
)

// swapNamesForTest is the owned fixture's own RENAME_EXCHANGE, independent of
// the code under test, used to build the states an interrupted exchange leaves.
func swapNamesForTest(t *testing.T, root *os.Root, first, second string) {
	t.Helper()
	dir, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	raw, err := dir.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var swapErr error
	if err := raw.Control(func(fd uintptr) {
		swapErr = unix.Renameat2(int(fd), first, int(fd), second, unix.RENAME_EXCHANGE)
	}); err != nil || swapErr != nil {
		t.Fatal("owned exchange failed", err, swapErr)
	}
}

// The native primitive swaps two plain entries of the held directory, both
// objects keep their identity, and anything else moves nothing.
func TestNativeNFOExchangeSwapsOnlyPlainEntries(t *testing.T) {
	path := t.TempDir()
	root := lockTestRoot(t, path)
	for name, data := range map[string]string{"first": "owned first", "second": "owned second"} {
		if err := root.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first, err := root.Lstat("first")
	if err != nil {
		t.Fatal(err)
	}
	if err := nativeNFOExchange(root, "first", "second"); err != nil {
		t.Fatal("exchange", err)
	}
	if data, err := root.ReadFile("second"); err != nil || string(data) != "owned first" {
		t.Fatal("names were not swapped")
	}
	if moved, err := root.Lstat("second"); err != nil || !os.SameFile(first, moved) {
		t.Fatal("the object did not keep its identity")
	}
	for _, pair := range [][2]string{{"", "first"}, {".", "first"}, {"..", "first"}, {"first", "sub/second"}, {"first", "second\x00"}} {
		if err := nativeNFOExchange(root, pair[0], pair[1]); !errors.Is(err, ErrInvalidInput) {
			t.Fatal("invalid name accepted", pair, err)
		}
	}
	if err := nativeNFOExchange(root, "first", "absent"); err == nil {
		t.Fatal("exchange with an absent name reported success")
	}
	if data, err := root.ReadFile("first"); err != nil || string(data) != "owned second" {
		t.Fatal("a refused exchange moved a name")
	}
	if _, err := root.Lstat("absent"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused exchange created a name")
	}
}

func backedUpSettleFixture(t *testing.T) settleFixtureState {
	t.Helper()
	s := settleFixture(t, 1)
	lock, err := lockNFOFile(context.Background(), s.directory, "movie.nfo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rotateNFOSettleBackups(context.Background(), s.directory, s.files, 1, nativeNFOWriteOperations(), lock); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	return s
}

func checkSettleAbsent(t *testing.T, s settleFixtureState, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := s.directory.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("name should be absent", name)
		}
	}
}

// P2-7 recovery: the exact states an exchange leaves before its extra link is
// removed are completed, never guessed or refused.
func TestSettleNFOCommitFilesResumesInterruptedExchange(t *testing.T) {
	t.Run("forward_leftover_resumes_replaced", func(t *testing.T) {
		s := backedUpSettleFixture(t)
		names := s.files.plan.names()
		swapNamesForTest(t, s.directory, names[1], "movie.nfo")
		var phases []nfoSettlePhase
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, recordSettlePhases(&phases), nativeNFOWriteOperations())
		if err != nil || phase != nfoSettleReplaced || !slices.Equal(phases, []nfoSettlePhase{nfoSettleReplaced}) {
			t.Fatal("interrupted exchange not completed", err, phase, phases)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.output, s.replacement)
		checkSettleObject(t, s, names[0], s.files.plan.target, s.original)
		checkSettleObject(t, s, nfoBackupName("movie.nfo", 0), s.files.plan.target, s.original)
		checkSettleAbsent(t, s, names[1])
	})
	t.Run("forward_leftover_aborts_to_rollback", func(t *testing.T) {
		s := backedUpSettleFixture(t)
		names := s.files.plan.names()
		swapNamesForTest(t, s.directory, names[1], "movie.nfo")
		phase, err := abortNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, nativeNFOWriteOperations())
		if err != nil || phase != nfoSettleRolledBack {
			t.Fatal("interrupted exchange not rolled back", err, phase)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.rollback, s.original)
		checkSettleObject(t, s, names[0], s.files.plan.target, s.original)
		checkSettleObject(t, s, names[2], s.files.output, s.replacement)
		checkSettleAbsent(t, s, names[1], names[3])
	})
	t.Run("rollback_leftover_resumes_rolled_back", func(t *testing.T) {
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		ops := nativeNFOWriteOperations()
		ops.exchange = nil // reach the plain replaced state first
		if _, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, ops); err != nil {
			t.Fatal(err)
		}
		swapNamesForTest(t, s.directory, names[3], "movie.nfo")
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, nativeNFOWriteOperations())
		if !errors.Is(err, ErrRolledBack) || phase != nfoSettleRolledBack {
			t.Fatal("interrupted rollback exchange not concluded", err, phase)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.rollback, s.original)
		checkSettleObject(t, s, names[2], s.files.output, s.replacement)
		checkSettleAbsent(t, s, names[1], names[3])
	})
	t.Run("forward_leftover_without_its_pin_is_kept", func(t *testing.T) {
		s := backedUpSettleFixture(t)
		names := s.files.plan.names()
		swapNamesForTest(t, s.directory, names[1], "movie.nfo")
		// Without the original pin the output name may be the object's last
		// private link: it is kept and the state is left to a person.
		if err := s.directory.Remove(names[0]); err != nil {
			t.Fatal(err)
		}
		for _, call := range []func() (nfoSettlePhase, error){
			func() (nfoSettlePhase, error) {
				return settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, nativeNFOWriteOperations())
			},
			func() (nfoSettlePhase, error) {
				return abortNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, nativeNFOWriteOperations())
			},
		} {
			if phase, err := call(); !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate {
				t.Fatal("leftover without its pin accepted", err, phase)
			}
			checkSettleObject(t, s, names[1], s.files.plan.target, s.original)
			checkSettleObject(t, s, "movie.nfo", s.files.output, s.replacement)
		}
	})
	t.Run("foreign_at_output_name_is_kept", func(t *testing.T) {
		s := backedUpSettleFixture(t)
		names := s.files.plan.names()
		foreign := []byte("<movie><title>foreign</title></movie>")
		if err := s.directory.WriteFile("foreign.nfo", foreign, 0o600); err != nil {
			t.Fatal(err)
		}
		swapNamesForTest(t, s.directory, names[1], "movie.nfo")
		// The original now sits at the output name; replace it by a foreign object.
		if err := s.directory.Rename("foreign.nfo", names[1]); err != nil {
			t.Fatal(err)
		}
		id, err := nativeIdentityWithin(s.directory, names[1])
		if err != nil {
			t.Fatal(err)
		}
		for _, call := range []func() (nfoSettlePhase, error){
			func() (nfoSettlePhase, error) {
				return settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, nativeNFOWriteOperations())
			},
			func() (nfoSettlePhase, error) {
				return abortNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, nativeNFOWriteOperations())
			},
		} {
			if phase, err := call(); !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate {
				t.Fatal("foreign object at the output name accepted", err, phase)
			}
			checkSettleObject(t, s, names[1], id, foreign)
			checkSettleObject(t, s, "movie.nfo", s.files.output, s.replacement)
		}
	})
	// S2: the forward exchange displaced the original after an in-place edit
	// (or the edit arrived through a handle still open on it) and the process
	// died before the swap back. The edited object keeps the output name, where
	// operators are told to look; it is never taken out of sight.
	t.Run("forward_leftover_edited_in_place_is_kept", func(t *testing.T) {
		s := backedUpSettleFixture(t)
		names := s.files.plan.names()
		swapNamesForTest(t, s.directory, names[1], "movie.nfo")
		edited := appendInPlaceForTest(t, s.directory, names[1])
		for _, call := range settleAndAbortForTest(s) {
			if phase, err := call(); !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate {
				t.Fatal("an edited leftover was accepted", err, phase)
			}
			checkSettleObject(t, s, names[1], s.files.plan.target, edited)
			checkSettleObject(t, s, "movie.nfo", s.files.output, s.replacement)
		}
	})
	// S5: the same for the rollback exchange: the displaced output was edited.
	t.Run("rollback_leftover_edited_in_place_is_kept", func(t *testing.T) {
		s := replacedByPlainRenameForTest(t)
		names := s.files.plan.names()
		swapNamesForTest(t, s.directory, names[3], "movie.nfo")
		edited := appendInPlaceForTest(t, s.directory, names[3])
		for _, call := range settleAndAbortForTest(s) {
			if phase, err := call(); !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate {
				t.Fatal("an edited leftover was accepted", err, phase)
			}
			checkSettleObject(t, s, names[3], s.files.output, edited)
			checkSettleObject(t, s, "movie.nfo", s.files.rollback, s.original)
		}
	})
	// S6: the rollback exchange displaced another writer's object and the
	// process died before the swap back: it stays at the rollback name.
	t.Run("foreign_at_rollback_name_is_kept", func(t *testing.T) {
		s := replacedByPlainRenameForTest(t)
		names := s.files.plan.names()
		foreign := []byte("<movie><title>foreign</title></movie>")
		id := replaceTargetForTest(t, s.directory, foreign)
		swapNamesForTest(t, s.directory, names[3], "movie.nfo")
		for _, call := range settleAndAbortForTest(s) {
			if phase, err := call(); !errors.Is(err, ErrChanged) || phase != nfoSettleIndeterminate {
				t.Fatal("foreign object at the rollback name accepted", err, phase)
			}
			checkSettleObject(t, s, names[3], id, foreign)
			checkSettleObject(t, s, "movie.nfo", s.files.rollback, s.original)
		}
	})
}

// replacedByPlainRenameForTest is a settled fixture whose target is the output
// and whose names are exactly the plain-rename result.
func replacedByPlainRenameForTest(t *testing.T) settleFixtureState {
	t.Helper()
	s := settleFixture(t, 1)
	ops := nativeNFOWriteOperations()
	ops.exchange = nil
	if _, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, ops); err != nil {
		t.Fatal(err)
	}
	return s
}

// appendInPlaceForTest edits name in place, keeping its object.
func appendInPlaceForTest(t *testing.T, root *os.Root, name string) []byte {
	t.Helper()
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("<!--edited in place-->"); err != nil || file.Close() != nil {
		t.Fatal("in-place edit failed", err)
	}
	data, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func settleAndAbortForTest(s settleFixtureState) []func() (nfoSettlePhase, error) {
	return []func() (nfoSettlePhase, error){
		func() (nfoSettlePhase, error) {
			return settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, nativeNFOWriteOperations())
		},
		func() (nfoSettlePhase, error) {
			return abortNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, nativeNFOWriteOperations())
		},
	}
}

type exchangeProbe struct {
	ops                nfoWriteOperations
	exchanges, renames int
	beforeExchange     func(call int, root *os.Root, staged, target string) error
	failExchange       func(call int) error
	// reportExchange replaces the result of an exchange that took effect, as
	// when the names were swapped but a failure is reported anyway.
	reportExchange    func(call int) error
	targetRenameFails bool
	syncFails         map[int]bool
	syncs             int
}

func newExchangeProbe() *exchangeProbe {
	p := &exchangeProbe{ops: nativeNFOWriteOperations(), syncFails: map[int]bool{}}
	base := p.ops
	p.ops.exchange = func(root *os.Root, staged, target string) error {
		p.exchanges++
		if p.beforeExchange != nil {
			if err := p.beforeExchange(p.exchanges, root, staged, target); err != nil {
				return err
			}
		}
		if p.failExchange != nil {
			if err := p.failExchange(p.exchanges); err != nil {
				return err
			}
		}
		err := base.exchange(root, staged, target)
		if err == nil && p.reportExchange != nil {
			return p.reportExchange(p.exchanges)
		}
		return err
	}
	p.ops.rename = func(root *os.Root, from, to string) error {
		if to == "movie.nfo" {
			p.renames++
			if p.targetRenameFails {
				return errors.New("owned injected rename failure")
			}
		}
		return base.rename(root, from, to)
	}
	p.ops.syncDirectory = func(root *os.Root) error {
		p.syncs++
		if p.syncFails[p.syncs] {
			return errors.New("owned injected sync failure")
		}
		return base.syncDirectory(root)
	}
	return p
}

func TestSettleNFOCommitFilesExchangeNeverDisplacesForeignTarget(t *testing.T) {
	foreign := []byte("<movie><title>foreign writer</title></movie>")
	replaceTarget := func(root *os.Root) error {
		if err := root.WriteFile("foreign.tmp", foreign, 0o644); err != nil {
			return err
		}
		return root.Rename("foreign.tmp", "movie.nfo")
	}
	t.Run("swapped", func(t *testing.T) {
		s := settleFixture(t, 1)
		p := newExchangeProbe()
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if err != nil || phase != nfoSettleReplaced || p.exchanges != 1 || p.renames != 0 {
			t.Fatal("exchange settlement", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.output, s.replacement)
		checkSettleAbsent(t, s, s.files.plan.names()[1])
	})
	t.Run("exchange_reported_failure", func(t *testing.T) {
		// The call swapped the names but reported a failure: the observed names
		// decide, so the verified original at the output name completes the
		// replacement instead of a refusal that leaves the output at the target.
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		p.reportExchange = func(int) error { return errors.New("owned injected exchange report") }
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if err != nil || phase != nfoSettleReplaced || p.exchanges != 1 || p.renames != 0 {
			t.Fatal("reported exchange failure trusted over the observed names", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.output, s.replacement)
		checkSettleObject(t, s, nfoBackupName("movie.nfo", 0), s.files.plan.target, s.original)
		checkSettleAbsent(t, s, names[1])
	})
	t.Run("unsupported_falls_back", func(t *testing.T) {
		for _, errno := range []error{unix.EINVAL, unix.ENOSYS, unix.EOPNOTSUPP, unix.EPERM} {
			s := settleFixture(t, 1)
			p := newExchangeProbe()
			p.failExchange = func(int) error { return errno }
			phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
			if err != nil || phase != nfoSettleReplaced || p.renames != 1 {
				t.Fatal("unsupported exchange did not fall back", errno, err, phase)
			}
			checkSettleObject(t, s, "movie.nfo", s.files.output, s.replacement)
		}
	})
	t.Run("unsupported_and_rename_failed", func(t *testing.T) {
		s := settleFixture(t, 3)
		before := settleSnapshot(t, s)
		p := newExchangeProbe()
		p.failExchange = func(int) error { return unix.EINVAL }
		p.targetRenameFails = true
		if phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 3, nil, p.ops); !errors.Is(err, ErrReplace) || phase != nfoSettleUnchanged {
			t.Fatal("failed fallback misreported", err, phase)
		}
		after := settleSnapshot(t, s)
		for name, entry := range before {
			if after[name] != entry {
				t.Fatal("failed fallback changed", name)
			}
		}
	})
	t.Run("foreign_before_exchange", func(t *testing.T) {
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		var foreignID nfoNativeIdentity
		p.beforeExchange = func(call int, root *os.Root, _, _ string) error {
			if call == 1 {
				if err := replaceTarget(root); err != nil {
					return err
				}
				id, err := nativeIdentityWithin(root, "movie.nfo")
				foreignID = id
				return err
			}
			return nil
		}
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, func(_ context.Context, reached nfoSettlePhase) error {
			if reached == nfoSettleReplaced {
				t.Fatal("foreign target replaced")
			}
			return nil
		}, p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleUnchanged || p.exchanges != 2 {
			t.Fatal("foreign target not swapped back", err, phase, p.exchanges)
		}
		checkSettleObject(t, s, "movie.nfo", foreignID, foreign)
		checkSettleObject(t, s, names[1], s.files.output, s.replacement)
		checkSettleObject(t, s, names[0], s.files.plan.target, s.original)
		// The rotation was undone: the old backup is back at the newest name.
		if data, err := s.directory.ReadFile(nfoBackupName("movie.nfo", 0)); err != nil || string(data) != "owned old backup 0" {
			t.Fatal("rotation not undone after the swap back")
		}
	})
	t.Run("edited_before_exchange", func(t *testing.T) {
		s := settleFixture(t, 1)
		edited := []byte("<movie><title>edited in place</title></movie>")
		p := newExchangeProbe()
		p.beforeExchange = func(call int, root *os.Root, _, _ string) error {
			if call == 1 {
				file, err := root.OpenFile("movie.nfo", os.O_WRONLY|os.O_TRUNC, 0)
				if err != nil {
					return err
				}
				defer func() { _ = file.Close() }()
				_, err = file.Write(edited)
				return err
			}
			return nil
		}
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleUnchanged {
			t.Fatal("in-place edit not swapped back", err, phase)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.plan.target, edited)
		checkSettleObject(t, s, s.files.plan.names()[1], s.files.output, s.replacement)
	})
	t.Run("swap_back_failed", func(t *testing.T) {
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		before := settleSnapshot(t, s)
		p := newExchangeProbe()
		p.beforeExchange = func(call int, root *os.Root, _, _ string) error {
			if call == 1 {
				return replaceTarget(root)
			}
			return nil
		}
		p.failExchange = func(call int) error {
			if call == 2 {
				return errors.New("owned injected swap-back failure")
			}
			return nil
		}
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrRollback) || phase != nfoSettleIndeterminate {
			t.Fatal("unproven swap back misreported", err, phase)
		}
		// The foreign object is retained at the output name, never unlinked.
		if data, err := s.directory.ReadFile(names[1]); err != nil || !bytes.Equal(data, foreign) {
			t.Fatal("foreign object lost")
		}
		checkSettleObject(t, s, "movie.nfo", s.files.output, s.replacement)
		// The target may hold the output, so the rotation is kept: the newest
		// backup still links the original and the evicted backup is retained.
		checkSettleObject(t, s, nfoBackupName("movie.nfo", 0), s.files.plan.target, s.original)
		if settleSnapshot(t, s)[nfoSettleEvictedName(s.files.plan)] != before[nfoBackupName("movie.nfo", 0)] {
			t.Fatal("the evicted backup was not retained")
		}
	})
	t.Run("swap_back_reported_failure", func(t *testing.T) {
		// The swap back took effect but reported a failure: the foreign object
		// observed back at the target refuses the step, as a clean swap back
		// does, instead of leaving it indeterminate.
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		var foreignID nfoNativeIdentity
		p.beforeExchange = func(call int, root *os.Root, _, _ string) error {
			if call != 1 {
				return nil
			}
			if err := replaceTarget(root); err != nil {
				return err
			}
			id, err := nativeIdentityWithin(root, "movie.nfo")
			foreignID = id
			return err
		}
		p.reportExchange = func(call int) error {
			if call == 2 {
				return errors.New("owned injected exchange report")
			}
			return nil
		}
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleUnchanged || p.exchanges != 2 || p.renames != 0 {
			t.Fatal("reported swap-back failure trusted over the observed names", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", foreignID, foreign)
		checkSettleObject(t, s, names[1], s.files.output, s.replacement)
		if data, err := s.directory.ReadFile(nfoBackupName("movie.nfo", 0)); err != nil || string(data) != "owned old backup 0" {
			t.Fatal("rotation not undone after the swap back")
		}
	})
	t.Run("foreign_symlink_before_exchange", func(t *testing.T) {
		// A non-regular object put at the target cannot be held open; it is
		// put back too and compared by its directory entry.
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		p.beforeExchange = func(call int, root *os.Root, _, _ string) error {
			if call != 1 {
				return nil
			}
			if err := root.WriteFile("foreign.nfo", foreign, 0o644); err != nil {
				return err
			}
			if err := root.Symlink("foreign.nfo", "foreign.link"); err != nil {
				return err
			}
			return root.Rename("foreign.link", "movie.nfo")
		}
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleUnchanged || p.exchanges != 2 {
			t.Fatal("foreign symlink not swapped back", err, phase, p.exchanges)
		}
		if link, err := s.directory.Readlink("movie.nfo"); err != nil || link != "foreign.nfo" {
			t.Fatal("the foreign symlink is not back at the target")
		}
		checkSettleObject(t, s, names[1], s.files.output, s.replacement)
		checkSettleObject(t, s, names[0], s.files.plan.target, s.original)
	})
	t.Run("rollback_by_exchange", func(t *testing.T) {
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		p.syncFails[2] = true // the sync after the target replacement
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrRolledBack) || phase != nfoSettleRolledBack || p.exchanges != 2 || p.renames != 0 {
			t.Fatal("rollback by exchange", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.rollback, s.original)
		checkSettleObject(t, s, names[2], s.files.output, s.replacement)
		checkSettleAbsent(t, s, names[1], names[3])
	})
	t.Run("rollback_exchange_reported_failure", func(t *testing.T) {
		// The rollback exchange took effect but reported a failure: the output
		// observed at the rollback name concludes the rollback.
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		p.syncFails[2] = true // the sync after the target replacement
		p.reportExchange = func(call int) error {
			if call == 2 {
				return errors.New("owned injected exchange report")
			}
			return nil
		}
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrRolledBack) || phase != nfoSettleRolledBack || p.exchanges != 2 || p.renames != 0 {
			t.Fatal("reported rollback exchange failure trusted over the observed names", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.rollback, s.original)
		checkSettleObject(t, s, names[2], s.files.output, s.replacement)
		checkSettleAbsent(t, s, names[1], names[3])
	})
	t.Run("rollback_unsupported_falls_back", func(t *testing.T) {
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		p.failExchange = func(int) error { return unix.EINVAL }
		p.syncFails[2] = true
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrRolledBack) || phase != nfoSettleRolledBack || p.exchanges != 2 || p.renames != 2 {
			t.Fatal("rollback did not fall back to the plain rename", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.rollback, s.original)
		checkSettleObject(t, s, names[2], s.files.output, s.replacement)
		checkSettleAbsent(t, s, names[1], names[3])
	})
	t.Run("rollback_fallback_never_overwrites_edited_output", func(t *testing.T) {
		// Without the exchange the plain rename cannot tell what it replaces:
		// the target must still hold exactly the written bytes.
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		edited := []byte("<movie><title>user edit of the new file</title></movie>")
		p := newExchangeProbe()
		p.syncFails[2] = true
		p.failExchange = func(call int) error {
			if call == 2 {
				if err := s.directory.WriteFile("movie.nfo", edited, 0); err != nil {
					t.Fatal(err)
				}
			}
			return unix.EINVAL
		}
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrRollback) || phase != nfoSettleIndeterminate || p.renames != 1 {
			t.Fatal("fallback rollback replaced an edited target", err, phase, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.output, edited)
		checkSettleObject(t, s, names[3], s.files.rollback, s.original)
	})
	t.Run("rollback_never_displaces_foreign_or_edited", func(t *testing.T) {
		for _, change := range []string{"foreign", "edited"} {
			s := settleFixture(t, 1)
			names := s.files.plan.names()
			p := newExchangeProbe()
			p.syncFails[2] = true
			edited := []byte("<movie><title>user edit of the new file</title></movie>")
			p.beforeExchange = func(call int, root *os.Root, _, _ string) error {
				if call != 2 {
					return nil
				}
				if change == "foreign" {
					return replaceTarget(root)
				}
				file, err := root.OpenFile("movie.nfo", os.O_WRONLY|os.O_TRUNC, 0)
				if err != nil {
					return err
				}
				defer func() { _ = file.Close() }()
				_, err = file.Write(edited)
				return err
			}
			phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
			if !errors.Is(err, ErrRollback) || phase != nfoSettleIndeterminate {
				t.Fatal("rollback displaced an unknown target", change, err, phase)
			}
			want := foreign
			if change == "edited" {
				want = edited
			}
			if data, err := s.directory.ReadFile("movie.nfo"); err != nil || !bytes.Equal(data, want) {
				t.Fatal("rollback changed the target", change)
			}
			checkSettleObject(t, s, names[3], s.files.rollback, s.original)
		}
	})
}

// A real process killed right after the exchange leaves the leftover link; a
// fresh process completes the settlement from the observed names.
type abruptExchangeRecord struct {
	Version               uint8
	Token                 [16]byte
	Filename              string
	Parent, Target        [48]byte
	Output, Rollback      [48]byte
	Original, Replacement []byte
}

func TestSettleNFOCommitFilesAbruptExchange(t *testing.T) {
	for _, point := range []string{"forward", "rollback"} {
		t.Run(point, func(t *testing.T) {
			s := settleFixture(t, 1)
			names := s.files.plan.names()
			record, err := json.Marshal(abruptExchangeRecord{s.files.plan.version, s.files.plan.token, s.files.plan.filename, s.files.plan.parent.record, s.files.plan.target.record, s.files.output.record, s.files.rollback.record, s.original, s.replacement})
			if err != nil {
				t.Fatal(err)
			}
			recordPath := filepath.Join(t.TempDir(), "files.json")
			if err := os.WriteFile(recordPath, record, 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSettleNFOCommitFilesAbruptExchangeHelper$", "-test.count=1")
			cmd.Env = append(os.Environ(), "JELEE_EXCHANGE_ROOT="+s.path, "JELEE_EXCHANGE_RECORD="+recordPath, "JELEE_EXCHANGE_POINT="+point)
			_, err = cmd.CombinedOutput() // never print private child output
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 74 {
				t.Fatal("helper did not stop right after the exchange", err)
			}
			if point == "forward" {
				checkSettleObject(t, s, "movie.nfo", s.files.output, s.replacement)
				checkSettleObject(t, s, names[1], s.files.plan.target, s.original)
				phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, nativeNFOWriteOperations())
				if err != nil || phase != nfoSettleReplaced {
					t.Fatal("fresh process did not complete the exchange", err, phase)
				}
				checkSettleAbsent(t, s, names[1])
				checkSettleObject(t, s, nfoBackupName("movie.nfo", 0), s.files.plan.target, s.original)
				return
			}
			checkSettleObject(t, s, "movie.nfo", s.files.rollback, s.original)
			checkSettleObject(t, s, names[3], s.files.output, s.replacement)
			phase, err := abortNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, nativeNFOWriteOperations())
			if err != nil || phase != nfoSettleRolledBack {
				t.Fatal("fresh process did not complete the rollback exchange", err, phase)
			}
			checkSettleAbsent(t, s, names[1], names[3])
			checkSettleObject(t, s, names[2], s.files.output, s.replacement)
		})
	}
}

func TestSettleNFOCommitFilesAbruptExchangeHelper(t *testing.T) {
	path := os.Getenv("JELEE_EXCHANGE_ROOT")
	if path == "" {
		return
	}
	directory, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal("owned fixture operation failed")
	}
	data, err := os.ReadFile(os.Getenv("JELEE_EXCHANGE_RECORD"))
	var r abruptExchangeRecord
	if err != nil || json.Unmarshal(data, &r) != nil {
		t.Fatal("owned fixture operation failed")
	}
	files := nfoCommitFiles{plan: nfoCommitFilePlan{version: r.Version, token: r.Token, filename: r.Filename, parent: nfoNativeIdentity{r.Parent}, target: nfoNativeIdentity{r.Target}}, output: nfoNativeIdentity{r.Output}, rollback: nfoNativeIdentity{r.Rollback}}
	point := os.Getenv("JELEE_EXCHANGE_POINT")
	ops := nativeNFOWriteOperations()
	exchange, syncDirectory := ops.exchange, ops.syncDirectory
	exchanges, syncs := 0, 0
	ops.exchange = func(root *os.Root, staged, target string) error {
		exchanges++
		err := exchange(root, staged, target)
		if point == "forward" && exchanges == 1 || point == "rollback" && exchanges == 2 {
			os.Exit(74)
		}
		return err
	}
	ops.syncDirectory = func(root *os.Root) error {
		syncs++
		if point == "rollback" && syncs == 2 {
			return errors.New("owned injected sync failure")
		}
		return syncDirectory(root)
	}
	_, _ = settleNFOCommitFiles(context.Background(), directory, files, r.Original, r.Replacement, 1, nil, ops)
	t.Fatal("helper returned before the exchange boundary")
}

// editKeepingSizeAndTime rewrites name in place with different bytes of the
// same length and restores its modification time: size and time match the
// held observation, so only a byte compare can tell the object changed.
func editKeepingSizeAndTime(t *testing.T, root *os.Root, name string) []byte {
	t.Helper()
	before, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	data, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	edited := bytes.Clone(data)
	edited[len(edited)/2] ^= 0x20
	file, err := root.OpenFile(name, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt(edited, 0); err != nil || file.Close() != nil {
		t.Fatal("in-place edit failed", err)
	}
	if err := root.Chtimes(name, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := root.Lstat(name)
	if err != nil || !sameSourceInfo(before, after) {
		t.Fatal("the edit did not keep size and modification time")
	}
	return edited
}

func replaceTargetForTest(t *testing.T, root *os.Root, data []byte) nfoNativeIdentity {
	t.Helper()
	if err := root.WriteFile("foreign.tmp", data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename("foreign.tmp", "movie.nfo"); err != nil {
		t.Fatal(err)
	}
	id, err := nativeIdentityWithin(root, "movie.nfo")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func checkRotationUndone(t *testing.T, s settleFixtureState) {
	t.Helper()
	if data, err := s.directory.ReadFile(nfoBackupName("movie.nfo", 0)); err != nil || string(data) != "owned old backup 0" {
		t.Fatal("rotation not undone")
	}
	checkSettleAbsent(t, s, nfoSettleEvictedName(s.files.plan))
}

// P2-7: the guards of the forward and rollback steps each hold without the
// other. Every case changes the target the way a writer that ignores the
// native lock could, and none may lose or displace that writer's object.
func TestSettleNFOCommitFilesExchangeGuardsHoldAlone(t *testing.T) {
	foreign := []byte("<movie><title>foreign writer</title></movie>")
	t.Run("foreign_after_verification_is_never_exchanged", func(t *testing.T) {
		// The target changed after the last verification: the held target
		// identity refuses it before any exchange is attempted.
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		var foreignID nfoNativeIdentity
		p.ops.beforeReplace = func(root *os.Root) { foreignID = replaceTargetForTest(t, root, foreign) }
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleUnchanged || p.exchanges != 0 || p.renames != 0 {
			t.Fatal("a changed target was held or exchanged", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", foreignID, foreign)
		checkSettleObject(t, s, names[1], s.files.output, s.replacement)
		checkRotationUndone(t, s)
	})
	t.Run("foreign_before_unsupported_exchange", func(t *testing.T) {
		// The exchange moved nothing but the target is no longer the held
		// original: refused, never handed to the plain rename.
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		var foreignID nfoNativeIdentity
		p.beforeExchange = func(call int, root *os.Root, _, _ string) error {
			foreignID = replaceTargetForTest(t, root, foreign)
			return nil
		}
		p.failExchange = func(int) error { return unix.EINVAL }
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleUnchanged || p.exchanges != 1 || p.renames != 0 {
			t.Fatal("a changed target reached the plain rename", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", foreignID, foreign)
		checkSettleObject(t, s, names[1], s.files.output, s.replacement)
		checkSettleObject(t, s, names[0], s.files.plan.target, s.original)
		checkRotationUndone(t, s)
	})
	t.Run("rollback_foreign_before_unsupported_exchange", func(t *testing.T) {
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		p.syncFails[2] = true // the sync after the target replacement
		var foreignID nfoNativeIdentity
		p.beforeExchange = func(call int, root *os.Root, _, _ string) error {
			if call == 2 {
				foreignID = replaceTargetForTest(t, root, foreign)
			}
			return nil
		}
		p.failExchange = func(call int) error {
			if call == 2 {
				return unix.EINVAL
			}
			return nil
		}
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrRollback) || phase != nfoSettleIndeterminate || p.exchanges != 2 || p.renames != 0 {
			t.Fatal("a changed target was rolled back over", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", foreignID, foreign)
		checkSettleObject(t, s, names[3], s.files.rollback, s.original)
		checkSettleObject(t, s, names[2], s.files.output, s.replacement)
	})
	t.Run("edited_keeping_size_and_time_before_exchange", func(t *testing.T) {
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		var edited []byte
		p.beforeExchange = func(call int, root *os.Root, _, _ string) error {
			if call == 1 {
				edited = editKeepingSizeAndTime(t, root, "movie.nfo")
			}
			return nil
		}
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrChanged) || phase != nfoSettleUnchanged || p.exchanges != 2 || p.renames != 0 {
			t.Fatal("an edit with unchanged size and time was not swapped back", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.plan.target, edited)
		checkSettleObject(t, s, names[1], s.files.output, s.replacement)
		checkRotationUndone(t, s)
	})
	t.Run("rollback_edited_keeping_size_and_time", func(t *testing.T) {
		s := settleFixture(t, 1)
		names := s.files.plan.names()
		p := newExchangeProbe()
		p.syncFails[2] = true
		var edited []byte
		p.beforeExchange = func(call int, root *os.Root, _, _ string) error {
			if call == 2 {
				edited = editKeepingSizeAndTime(t, root, "movie.nfo")
			}
			return nil
		}
		phase, err := settleNFOCommitFiles(context.Background(), s.directory, s.files, s.original, s.replacement, 1, nil, p.ops)
		if !errors.Is(err, ErrRollback) || phase != nfoSettleIndeterminate || p.exchanges != 3 || p.renames != 0 {
			t.Fatal("an edited output was displaced by the rollback", err, phase, p.exchanges, p.renames)
		}
		checkSettleObject(t, s, "movie.nfo", s.files.output, edited)
		checkSettleObject(t, s, names[3], s.files.rollback, s.original)
	})
}

// The refusal of a target that changed before a failed exchange is decided
// by exchangeNFOSettleTarget itself, not by the plain rename's own re-check.
func TestExchangeNFOSettleTargetRefusesATargetChangedBeforeAFailedExchange(t *testing.T) {
	s := settleFixture(t, 0)
	names := s.files.plan.names()
	foreign := []byte("<movie><title>foreign writer</title></movie>")
	ops := nativeNFOWriteOperations()
	var foreignID nfoNativeIdentity
	ops.exchange = func(root *os.Root, _, _ string) error {
		foreignID = replaceTargetForTest(t, root, foreign)
		return unix.EINVAL
	}
	outcome, err := exchangeNFOSettleTarget(s.directory, names[1], "movie.nfo", s.files.output, s.files.plan.target, s.original, ops)
	if outcome != nfoExchangeRefused || !errors.Is(err, ErrChanged) {
		t.Fatal("a changed target was reported as an unavailable exchange", outcome, err)
	}
	checkSettleObject(t, s, "movie.nfo", foreignID, foreign)
	checkSettleObject(t, s, names[1], s.files.output, s.replacement)
}

func TestHoldNFOObjectRequiresTheExpectedIdentity(t *testing.T) {
	s := settleFixture(t, 0)
	if _, err := holdNFOObject(s.directory, "movie.nfo", s.files.output); !errors.Is(err, ErrChanged) {
		t.Fatal("an object with another identity was held", err)
	}
	for _, expected := range []nfoNativeIdentity{s.files.plan.target, {}} {
		held, err := holdNFOObject(s.directory, "movie.nfo", expected)
		if err != nil || !held.at(s.directory, "movie.nfo") {
			t.Fatal("the expected object was not held", err)
		}
		held.close()
	}
	if err := s.directory.Symlink("movie.nfo", "link.nfo"); err != nil {
		t.Fatal(err)
	}
	if _, err := holdNFOObject(s.directory, "link.nfo", nfoNativeIdentity{}); !errors.Is(err, ErrChanged) {
		t.Fatal("a symlink was held", err)
	}
}
