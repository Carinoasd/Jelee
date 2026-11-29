package jobs

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
)

const nfoWriteJobID = "00000000-0000-4000-8000-0000000000c1"

// nfoWriteStages is the scan repository of an NFO write runner. Like the
// PostgreSQL store, its generic pause and release refuse the kind.
type nfoWriteStages struct {
	claimStagesFake
	mu               sync.Mutex
	pauses, releases int
}

func (f *nfoWriteStages) PauseJob(context.Context, domain.JobLease) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pauses++
	return domain.ErrInvalid
}

// nfoWriteRepoFake records how a run ends. A call it does not implement
// panics through the nil embedded interface.
type nfoWriteRepoFake struct {
	app.NFOWriteExecutionRepository
	mu       sync.Mutex
	entries  []domain.NFOWriteCommitEntryState
	finished [][2]string
	stops    []bool
	calls    chan string
}

func (f *nfoWriteRepoFake) ListNFOWriteCommitEntries(context.Context, domain.JobLease) ([]domain.NFOWriteCommitEntryState, error) {
	return f.entries, nil
}

func (f *nfoWriteRepoFake) BeginNFOWriteCommit(_ context.Context, l domain.JobLease, seq int) (domain.NFOWriteCommitRecord, error) {
	return domain.NFOWriteCommitRecord{JobID: l.Job.ID, Sequence: seq, Owner: l.Owner, Generation: l.Generation, Token: "00000000-0000-4000-8000-0000000000d1"}, nil
}

func (f *nfoWriteRepoFake) FinishNFOWriteJob(_ context.Context, _ domain.JobLease, state, code string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished = append(f.finished, [2]string{state, code})
	return true, nil
}

func (f *nfoWriteRepoFake) StopNFOWriteJob(_ context.Context, _ domain.JobLease, planned bool) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, planned)
	return domain.JobFailed, false, nil
}

func (f *nfoWriteRepoFake) StopExpiredNFOWriteJobs(context.Context, int) (int, error) {
	f.calls <- "stop-expired"
	return 0, nil
}

func (f *nfoWriteRepoFake) ListNFOWriteCommitRecoveries(context.Context, int) ([]string, error) {
	f.calls <- "list"
	return nil, nil
}

// nfoWriteCommitFake is the committer of every entry; it never aborts.
type nfoWriteCommitFake func(context.Context) error

func (f nfoWriteCommitFake) CommitNFOWriteEntry(ctx context.Context, _ domain.JobLease, _ domain.NFOWriteCommitRecord, _ app.NFOWriteCommitSettlementRepository) error {
	return f(ctx)
}

func (nfoWriteCommitFake) AbortNFOWriteEntry(context.Context, domain.JobLease, domain.NFOWriteCommitRecord, app.NFOWriteCommitSettlementRepository) (domain.NFOWriteCommitSettlementPhase, error) {
	return domain.NFOWriteCommitRolledBack, nil
}

func nfoWriteLease() domain.JobLease {
	return domain.JobLease{Job: domain.Job{ID: nfoWriteJobID, LibraryID: consistencyLibraryID, Kind: domain.JobNFOWrite, State: domain.JobRunning}, Owner: "00000000-0000-4000-8000-0000000000c2", Generation: 1, Policy: domain.JobPolicy{HistoryLimit: 10}}
}

// nfoWriteRunner builds an NFO write runner whose scan path fails the test.
func nfoWriteRunner(t *testing.T, clock *testClock, window WorkWindow, repo *nfoWriteRepoFake, commit nfoWriteCommitFake) (*Runner, *nfoWriteStages) {
	t.Helper()
	stages := &nfoWriteStages{}
	stages.claimStagesFake = claimStagesFake{JobExecutionRepository: &executionFake{
		heartbeat: func(context.Context, domain.JobLease, time.Duration) (bool, error) { return false, nil },
		release: func(context.Context, domain.JobLease) error {
			stages.mu.Lock()
			defer stages.mu.Unlock()
			stages.releases++
			return domain.ErrInvalid
		},
		finish: func(context.Context, domain.JobLease, string, string) error {
			t.Error("an NFO write finished through the scan path")
			return nil
		},
	}, claim: func(context.Context, domain.ScanCapabilities) (domain.JobLease, error) {
		return domain.JobLease{}, domain.ErrNotFound
	}}
	opts := DefaultOptions()
	opts.Workers, opts.Window, opts.Owner = 1, window, nfoWriteLease().Owner
	opts.NFOWrite = &NFOWriteOptions{Repository: repo, Committer: commit}
	if clock != nil {
		opts.Clock = clock
	}
	r, err := New(stages, scannerFunc(nil), opts, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return r, stages
}

// An interrupted write cannot use the generic pause or release: the store
// refuses the kind, because a journaled job may not return to the queue
// (schema49). The run ends its claim on its own path instead, planned for a
// closed work window and unplanned for a stopping service.
func TestNFOWriteInterruptionStopsTheJobOnItsOwnPath(t *testing.T) {
	for _, tc := range []struct {
		name   string
		window bool
	}{{"window closed", true}, {"service stopping", false}} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &nfoWriteRepoFake{entries: []domain.NFOWriteCommitEntryState{{Sequence: 1}, {Sequence: 2}}}
			var window WorkWindow
			if tc.window {
				window = &switchWindow{}
			}
			r, stages := nfoWriteRunner(t, nil, window, repo, func(ctx context.Context) error { return ctx.Err() })
			service, stop := context.WithCancel(context.Background())
			defer stop()
			if !tc.window {
				stop()
			}
			r.run(service, nfoWriteLease())
			if len(repo.stops) != 1 || repo.stops[0] != tc.window || len(repo.finished) != 0 || stages.pauses != 0 || stages.releases != 0 {
				t.Fatalf("stops=%v finished=%v pauses=%d releases=%d", repo.stops, repo.finished, stages.pauses, stages.releases)
			}
		})
	}
}

// A run that completed (or concluded every entry) before the interruption
// reached it is finished as such; a real failure stays a failure.
func TestNFOWriteInterruptedRunThatEndedIsFinished(t *testing.T) {
	for _, tc := range []struct {
		name string
		last error
		want [2]string
	}{
		{"completed", nil, [2]string{domain.JobSucceeded, ""}},
		{"failed", domain.ErrDatabase, [2]string{domain.JobFailed, "nfo_write_failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := newTestClock()
			window := &switchWindow{}
			window.open.Store(true)
			repo := &nfoWriteRepoFake{entries: []domain.NFOWriteCommitEntryState{{Sequence: 1}}}
			r, stages := nfoWriteRunner(t, clock, window, repo, func(ctx context.Context) error {
				// The window closes while the last entry settles.
				window.open.Store(false)
				clock.fire(time.Second)
				<-ctx.Done()
				return tc.last
			})
			r.run(context.Background(), nfoWriteLease())
			if len(repo.finished) != 1 || repo.finished[0] != tc.want || len(repo.stops) != 0 || stages.pauses != 0 {
				t.Fatalf("finished=%v stops=%v pauses=%d", repo.finished, repo.stops, stages.pauses)
			}
		})
	}
}

// Recovery ignores the work window, and no claim sweeps expired leases while
// the window is closed, so each recovery pass stops them before listing.
func TestNFOWriteRecoveryPassStopsExpiredJobsFirst(t *testing.T) {
	clock := newTestClock()
	repo := &nfoWriteRepoFake{calls: make(chan string, 4)}
	r, _ := nfoWriteRunner(t, clock, &switchWindow{}, repo, nil)
	if err := r.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer stopRunner(t, r)
	clock.waitFor(t, r.options.NFOWrite.RecoveryInterval, 1)
	clock.fire(r.options.NFOWrite.RecoveryInterval)
	if first, second := receive(t, repo.calls), receive(t, repo.calls); first != "stop-expired" || second != "list" {
		t.Fatal("recovery pass order", first, second)
	}
}

// nfoWriteInterruption keeps the order of the generic branches: a closed
// window pauses (refunds the claim) only a run it stopped, a shutdown
// releases whatever else stopped the run, and a run that ended is finished.
func TestNFOWriteInterruptionDecision(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		err                   error
		windowClosed, stopped bool
		stop, planned         bool
	}{
		{"completed as the window closed", nil, true, false, false, false},
		{"completed while stopping", nil, false, true, false, false},
		{"every entry concluded", app.ErrNFOWritePartial, true, true, false, false},
		{"window closed", context.Canceled, true, false, true, true},
		{"window closed, then stopping", context.Canceled, true, true, true, true},
		{"real failure as the window closed", domain.ErrDatabase, true, false, false, false},
		{"stopping", context.Canceled, false, true, true, false},
		{"real failure while stopping", domain.ErrDatabase, false, true, true, false},
		{"real failure as the window closed while stopping", domain.ErrDatabase, true, true, true, false},
		{"cancelled or timed out", context.Canceled, false, false, false, false},
	} {
		if stop, planned := nfoWriteInterruption(tc.err, tc.windowClosed, tc.stopped); stop != tc.stop || planned != tc.planned {
			t.Errorf("%s: stop=%t planned=%t", tc.name, stop, planned)
		}
	}
}
