package jobs

import (
	"context"
	"io"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/resources"
	"github.com/MoYuanCN/Jelee/internal/platform/testutil"
)

// pendingTwice answers the first two directory requests with
// domain.ErrScanRestartPending, as a store restarting a large interrupted
// directory does, and then hands out the directories of next.
func pendingTwice(next func() (domain.ScanDirectory, error)) (func() (domain.ScanDirectory, error), *int) {
	calls := 0
	return func() (domain.ScanDirectory, error) {
		calls++
		if calls <= 2 {
			return domain.ScanDirectory{}, domain.ErrScanRestartPending
		}
		return next()
	}, &calls
}

// TestInventoryLoopsContinueOnScanRestartPending: a directory restart that
// committed part of its cleanup asks for the next directory again at once;
// the scan neither fails (scan_unavailable) nor skips the directory (P0-5).
func TestInventoryLoopsContinueOnScanRestartPending(t *testing.T) {
	t.Run("sequential", func(t *testing.T) {
		testutil.TrackGoroutines(t)
		f := oneJob(t)
		served := false
		next, calls := pendingTwice(func() (domain.ScanDirectory, error) {
			if served {
				return domain.ScanDirectory{}, domain.ErrNotFound
			}
			served = true
			return domain.ScanDirectory{RootID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", RootPath: "private-root", Path: "."}, nil
		})
		f.repo.next = func(c context.Context, _ domain.JobLease) (domain.ScanDirectory, error) {
			checkDBDeadline(t, c)
			return next()
		}
		clock := newTestClock()
		opts := DefaultOptions()
		opts.Workers = 1
		r := makeRunner(t, f.repo, scannerFunc(doneScanner), clock, opts, io.Discard)
		startRunner(t, r)
		if got := receive(t, f.terminal); got != (terminal{domain.JobSucceeded, ""}) {
			t.Fatalf("terminal=%+v", got)
		}
		clock.waitFor(t, opts.PollInterval, 1)
		stopRunner(t, r)
		if *calls != 4 {
			t.Fatal("directory requests", *calls)
		}
	})
	t.Run("concurrent", func(t *testing.T) {
		f := newClaimFake(1, 2)
		pending := 0
		claim := f.ClaimScanDirectory
		repo := &pendingClaimFake{claimFake: f, claim: func(ctx context.Context, l domain.JobLease) (domain.ScanDirectory, error) {
			if pending < 2 {
				pending++
				return domain.ScanDirectory{}, domain.ErrScanRestartPending
			}
			return claim(ctx, l)
		}}
		scanner := scannerFunc(func(_ context.Context, d domain.ScanDirectory, emit func(domain.ScanBatch) error) error {
			return emit(domain.ScanBatch{Directories: f.children[d.Path], Done: true})
		})
		r := concurrentRunner(t, f, scanner, 2)
		r.repository = repo
		err, repository := r.executeInventory(context.Background(), domain.JobLease{})
		if err != nil || repository || len(f.completed) != 3 || pending != 2 {
			t.Fatal("concurrent scan", err, repository, f.completed, pending)
		}
	})
	t.Run("ignore", func(t *testing.T) {
		f := &pendingIgnoreFake{}
		budget, _ := resources.New(resources.Limits{CPU: 1, IO: 1, Total: 1, Queue: 1})
		scanner := ignoreScannerFunc(func(_ context.Context, _ domain.ScanDirectory, _ domain.IgnoreIntent, emit func(domain.IgnoreScanBatch) error) error {
			return emit(domain.IgnoreScanBatch{Inventory: domain.ScanBatch{Done: true}})
		})
		r := &Runner{options: Options{Budget: budget, DBOperationTimeout: 5e9, Ignore: &IgnoreOptions{Repository: f, Scanner: scanner}}}
		err, storage := r.executeIgnoreInventory(context.Background(), domain.JobLease{}, domain.IgnoreIntent{})
		if err != nil || storage || f.saved != 1 || f.calls != 4 {
			t.Fatal("ignore scan", err, storage, f.saved, f.calls)
		}
	})
	t.Run("family", func(t *testing.T) {
		repo := &pendingFamilyRepo{}
		b, _ := resources.New(resources.Limits{CPU: 1, IO: 1, Total: 1, Queue: 1})
		scanner := budgetFamilyScanner{scan: func(_ context.Context, emit func(domain.FamilyIgnoreScanBatch) error) error {
			return emit(domain.FamilyIgnoreScanBatch{Inventory: domain.ScanBatch{Done: true}})
		}}
		r := &Runner{options: Options{Budget: b, DBOperationTimeout: 5e9, FamilyIgnore: &FamilyIgnoreOptions{Repository: repo, Scanner: scanner}}}
		err, storage := r.executeFamilyInventory(context.Background(), domain.JobLease{}, domain.IgnoreIntent{})
		if err != nil || storage || repo.saved != 1 || repo.calls != 4 {
			t.Fatal("family scan", err, storage, repo.saved, repo.calls)
		}
	})
}

// pendingClaimFake wraps claimFake's claims.
type pendingClaimFake struct {
	*claimFake
	claim func(context.Context, domain.JobLease) (domain.ScanDirectory, error)
}

func (f *pendingClaimFake) ClaimScanDirectory(ctx context.Context, l domain.JobLease) (domain.ScanDirectory, error) {
	return f.claim(ctx, l)
}

type pendingIgnoreFake struct {
	ignoreRunFake
	calls int
}

func (f *pendingIgnoreFake) NextIgnoreScanDirectory(context.Context, domain.JobLease) (domain.ScanDirectory, error) {
	f.calls++
	switch {
	case f.calls <= 2:
		return domain.ScanDirectory{}, domain.ErrScanRestartPending
	case f.calls == 3:
		return domain.ScanDirectory{Path: "."}, nil
	}
	return domain.ScanDirectory{}, domain.ErrNotFound
}

type pendingFamilyRepo struct {
	budgetFamilyRepo
	calls int
}

func (f *pendingFamilyRepo) NextFamilyIgnoreScanDirectory(context.Context, domain.JobLease) (domain.ScanDirectory, error) {
	f.calls++
	switch {
	case f.calls <= 2:
		return domain.ScanDirectory{}, domain.ErrScanRestartPending
	case f.calls == 3:
		return domain.ScanDirectory{Path: "."}, nil
	}
	return domain.ScanDirectory{}, domain.ErrNotFound
}
