package postgres

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/jobs"
)

// interruptAfterFirstReplace runs interrupt once, right after the first
// entry's replaced phase commits under the original lease, and then holds the
// worker until its job context ends: the run stops between two entries.
type interruptAfterFirstReplace struct {
	*Store
	once      sync.Once
	interrupt func()
	replaced  chan struct{}
}

func (s *interruptAfterFirstReplace) SaveNFOWriteCommitSettlement(ctx context.Context, l domain.JobLease, seq int, token string, attempt uint8, phase domain.NFOWriteCommitSettlementPhase) (domain.NFOWriteCommitSettlement, error) {
	saved, err := s.Store.SaveNFOWriteCommitSettlement(ctx, l, seq, token, attempt, phase)
	if err == nil && phase == domain.NFOWriteCommitReplaced && seq == 1 && l.RecoveryEpoch == 0 {
		s.once.Do(func() {
			s.interrupt()
			close(s.replaced)
			<-ctx.Done()
		})
	}
	return saved, err
}

// interruptBeforeJournal interrupts the first run before it records a
// commit journal, so nothing touched the filesystem.
type interruptBeforeJournal struct {
	*Store
	once      sync.Once
	interrupt func()
	held      chan struct{}
}

func (s *interruptBeforeJournal) ListNFOWriteCommitEntries(ctx context.Context, l domain.JobLease) ([]domain.NFOWriteCommitEntryState, error) {
	first := false
	if l.RecoveryEpoch == 0 {
		s.once.Do(func() { first = true })
	}
	if !first {
		return s.Store.ListNFOWriteCommitEntries(ctx, l)
	}
	s.interrupt()
	close(s.held)
	<-ctx.Done()
	return nil, ctx.Err()
}

// startNFOWriteRunnerWith runs one NFO write worker with the recovery loop
// every 200 milliseconds; window, when set, is its work window.
func startNFOWriteRunnerWith(t *testing.T, f jobFixture, write app.NFOWriteExecutionRepository, window jobs.WorkWindow) *jobs.Runner {
	t.Helper()
	opts := jobs.DefaultOptions()
	opts.Workers, opts.PollInterval, opts.Window = 1, 100*time.Millisecond, window
	opts.NFOWrite = &jobs.NFOWriteOptions{Repository: write, Committer: nfoWriteTestWriter(t), RecoveryInterval: 200 * time.Millisecond}
	runner, err := jobs.New(f.s, idleInventoryScanner{}, opts, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return runner
}

func stopNFOWriteRunner(t *testing.T, r *jobs.Runner) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := r.Stop(ctx); err != nil {
		t.Error("runner did not stop")
	}
}

func awaitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatal("fixture did not reach its interruption")
	}
}

// awaitWithin is await with a shorter deadline. Callers wait less than the
// default 30 second lease, so a change they see was made by the interrupted
// runner, not by an expired-lease sweep.
func (s nfoWriteJobFixtureState) awaitWithin(t *testing.T, want string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if state, _ := s.state(t); state == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	state, code := s.state(t)
	t.Fatal("job did not reach state", want, state, code)
}

// finishedAudit returns the after_state of the job's latest job.finished row.
func (s nfoWriteJobFixtureState) finishedAudit(t *testing.T) map[string]any {
	t.Helper()
	var after map[string]any
	if err := s.f.s.Pool.QueryRow(s.f.ctx, `SELECT after_state FROM audit_logs WHERE event='job.finished' AND target_id=$1::uuid ORDER BY id DESC LIMIT 1`, s.job.ID).Scan(&after); err != nil {
		t.Fatal("job.finished not recorded", err)
	}
	return after
}

// A closed work window stops a journaled write at once: it cannot return to
// the queue, so it fails with job_timeout and, with nothing pending, is
// resolved in the same transaction.
func TestNFOWriteWorkerWindowClosureStopsJournaledJob(t *testing.T) {
	s := newNFOWriteJob(t, 2)
	window := &pauseWorkWindow{}
	window.open.Store(true)
	repo := &interruptAfterFirstReplace{Store: s.f.s, interrupt: func() { window.open.Store(false) }, replaced: make(chan struct{})}
	runner := startNFOWriteRunnerWith(t, s.f, repo, window)
	defer stopNFOWriteRunner(t, runner)
	awaitSignal(t, repo.replaced)
	s.awaitWithin(t, domain.JobFailed, 10*time.Second)
	if _, code := s.state(t); code != "job_timeout" {
		t.Fatal("interrupted journaled job code", code)
	}
	s.resolved(t)
	if !bytes.Equal(s.target(t, 0), s.prepared[0].Replacement) || !bytes.Equal(s.target(t, 1), s.prepared[1].Original) {
		t.Fatal("interrupted batch files differ")
	}
	if after := s.finishedAudit(t); after["reason"] != "paused" || after["errorCode"] != "job_timeout" || after["resolved"] != true {
		t.Fatal("job.finished", after)
	}
}

// A write interrupted by a closed window before it opened a journal is
// paused like any other job: queued with the claim refunded, then resumed.
func TestNFOWriteWorkerWindowClosureRequeuesUnjournaledJob(t *testing.T) {
	s := newNFOWriteJob(t, 2)
	window := &pauseWorkWindow{}
	window.open.Store(true)
	repo := &interruptBeforeJournal{Store: s.f.s, interrupt: func() { window.open.Store(false) }, held: make(chan struct{})}
	runner := startNFOWriteRunnerWith(t, s.f, repo, window)
	defer stopNFOWriteRunner(t, runner)
	awaitSignal(t, repo.held)
	s.awaitWithin(t, domain.JobQueued, 10*time.Second)
	if j := s.f.get(t, s.job.ID); j.Attempts != 0 {
		t.Fatal("planned pause kept the claim", j.Attempts)
	}
	window.open.Store(true)
	s.await(t, domain.JobSucceeded)
	if j := s.f.get(t, s.job.ID); j.Attempts != 1 {
		t.Fatal("resumed write attempts", j.Attempts)
	}
	for i, p := range s.prepared {
		if !bytes.Equal(s.target(t, i), p.Replacement) {
			t.Fatal("resumed entry not written", i)
		}
	}
}

// A shutdown stops a journaled write before Stop returns.
func TestNFOWriteWorkerShutdownStopsJournaledJob(t *testing.T) {
	s := newNFOWriteJob(t, 2)
	repo := &interruptAfterFirstReplace{Store: s.f.s, interrupt: func() {}, replaced: make(chan struct{})}
	runner := startNFOWriteRunnerWith(t, s.f, repo, nil)
	awaitSignal(t, repo.replaced)
	stopNFOWriteRunner(t, runner)
	if state, code := s.state(t); state != domain.JobFailed || code != "job_timeout" {
		t.Fatal("shutdown left the journaled job", state, code)
	}
	s.resolved(t)
	if after := s.finishedAudit(t); after["reason"] != "released" {
		t.Fatal("job.finished", after)
	}
}

// A dead worker's journaled job is stopped and recovered by the recovery
// loop although the closed work window keeps every claim (and so the claim
// sweep) from running.
func TestNFOWriteRecoveryStopsExpiredJobWhileWindowClosed(t *testing.T) {
	s := newNFOWriteJob(t, 1)
	l := s.claim(t, nfoWriteTestOwner)
	worker, err := app.NewNFOWriteWorker(crashAfterRenameStore{s.f.s}, nfoWriteTestWriter(t), nfoWriteTestOwner, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(s.f.ctx, l); err == nil {
		t.Fatal("crashed worker reported success")
	}
	if _, err := s.f.s.Pool.Exec(s.f.ctx, `UPDATE jobs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1::uuid`, s.job.ID); err != nil {
		t.Fatal(err)
	}
	runner := startNFOWriteRunnerWith(t, s.f, s.f.s, &pauseWorkWindow{})
	defer stopNFOWriteRunner(t, runner)
	s.awaitWithin(t, domain.JobSucceeded, 15*time.Second)
	if !bytes.Equal(s.target(t, 0), s.prepared[0].Replacement) || !bytes.Equal(s.backup(t, 0), s.prepared[0].Original) {
		t.Fatal("recovered files differ")
	}
	s.resolved(t)
}

// StopNFOWriteJob ends an interrupted claim: without a journal as PauseJob
// (planned) or ReleaseJob would; with one it stops for recovery, or succeeds
// when every entry was already replaced.
func TestNFOWriteStopJobOutcomes(t *testing.T) {
	t.Run("without journal", func(t *testing.T) {
		s := newNFOWriteJob(t, 1)
		l := s.claim(t, nfoWriteTestOwner)
		if state, resolved, err := s.f.s.StopNFOWriteJob(s.f.ctx, l, true); err != nil || state != domain.JobQueued || !resolved {
			t.Fatal("planned stop", state, resolved, err)
		}
		if j := s.f.get(t, s.job.ID); j.Attempts != 0 {
			t.Fatal("planned stop kept the claim", j.Attempts)
		}
		if _, _, err := s.f.s.StopNFOWriteJob(s.f.ctx, l, true); !errors.Is(err, domain.ErrJobLeaseLost) {
			t.Fatal("stale stop accepted", err)
		}
		l = s.claim(t, nfoWriteTestOwner)
		// The generic paths still refuse the kind under a live lease.
		for _, release := range []func(context.Context, domain.JobLease) error{s.f.s.ReleaseJob, s.f.s.PauseJob} {
			if err := release(s.f.ctx, l); !errors.Is(err, domain.ErrInvalid) {
				t.Fatal("generic release accepted an NFO write", err)
			}
		}
		if state, _, err := s.f.s.StopNFOWriteJob(s.f.ctx, l, false); err != nil || state != domain.JobQueued {
			t.Fatal("unplanned stop", state, err)
		}
		if j := s.f.get(t, s.job.ID); j.Attempts != 1 {
			t.Fatal("unplanned stop refunded the claim", j.Attempts)
		}
		// An unplanned stop of the last attempt ends the job.
		l = s.claim(t, nfoWriteTestOwner)
		if state, _, err := s.f.s.StopNFOWriteJob(s.f.ctx, l, false); err != nil || state != domain.JobQueued {
			t.Fatal("unplanned stop of the second attempt", state, err)
		}
		l = s.claim(t, nfoWriteTestOwner)
		if state, resolved, err := s.f.s.StopNFOWriteJob(s.f.ctx, l, false); err != nil || state != domain.JobFailed || !resolved {
			t.Fatal("unplanned stop of the last attempt", state, resolved, err)
		}
		if state, code := s.state(t); state != domain.JobFailed || code != "job_attempts_exhausted" {
			t.Fatal("exhausted stop", state, code)
		}
		if after := s.finishedAudit(t); after["reason"] != "released" || after["errorCode"] != "job_attempts_exhausted" {
			t.Fatal("job.finished", after)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		s := newNFOWriteJob(t, 1)
		l := s.claim(t, nfoWriteTestOwner)
		if _, err := s.f.s.CancelJob(s.f.ctx, s.f.a, s.job.ID); err != nil {
			t.Fatal(err)
		}
		if state, resolved, err := s.f.s.StopNFOWriteJob(s.f.ctx, l, true); err != nil || state != domain.JobCancelled || !resolved {
			t.Fatal("cancelled stop", state, resolved, err)
		}
		if after := s.finishedAudit(t); after["reason"] != "paused" || after["state"] != domain.JobCancelled {
			t.Fatal("job.finished", after)
		}
	})
	t.Run("pending token", func(t *testing.T) {
		s := newNFOWriteJob(t, 1)
		l := s.claim(t, nfoWriteTestOwner)
		worker, err := app.NewNFOWriteWorker(crashAfterRenameStore{s.f.s}, nfoWriteTestWriter(t), nfoWriteTestOwner, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err := worker.Run(s.f.ctx, l); err == nil {
			t.Fatal("crash fixture reported success")
		}
		if state, resolved, err := s.f.s.StopNFOWriteJob(s.f.ctx, l, true); err != nil || state != domain.JobFailed || resolved {
			t.Fatal("pending stop", state, resolved, err)
		}
		if _, code := s.state(t); code != "job_timeout" {
			t.Fatal("pending stop code", code)
		}
		if listed, err := s.f.s.ListNFOWriteCommitRecoveries(s.f.ctx, 10); err != nil || len(listed) != 1 || listed[0] != s.job.ID {
			t.Fatal("stopped job not offered to recovery", listed, err)
		}
	})
	t.Run("every entry replaced", func(t *testing.T) {
		s := newNFOWriteJob(t, 1)
		l := s.claim(t, nfoWriteTestOwner)
		worker, err := app.NewNFOWriteWorker(s.f.s, nfoWriteTestWriter(t), nfoWriteTestOwner, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err := worker.Run(s.f.ctx, l); err != nil {
			t.Fatal(err)
		}
		if state, resolved, err := s.f.s.StopNFOWriteJob(s.f.ctx, l, false); err != nil || state != domain.JobSucceeded || !resolved {
			t.Fatal("complete stop", state, resolved, err)
		}
		s.resolved(t)
	})
}

// The recovery loop's sweep stops only nfo_write jobs whose lease expired;
// other kinds are left to the claim sweep.
func TestStopExpiredNFOWriteJobsEndsOnlyExpiredWrites(t *testing.T) {
	s := newNFOWriteJob(t, 1)
	l := s.claim(t, nfoWriteTestOwner)
	worker, err := app.NewNFOWriteWorker(crashAfterRenameStore{s.f.s}, nfoWriteTestWriter(t), nfoWriteTestOwner, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(s.f.ctx, l); err == nil {
		t.Fatal("crash fixture reported success")
	}
	if n, err := s.f.s.StopExpiredNFOWriteJobs(s.f.ctx, 4); err != nil || n != 0 {
		t.Fatal("live lease stopped", n, err)
	}
	if _, err := s.f.s.Pool.Exec(s.f.ctx, `UPDATE jobs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1::uuid`, s.job.ID); err != nil {
		t.Fatal(err)
	}
	// An expired scan of another library is left to the claim sweep.
	other, err := s.f.s.RegisterLibrary(s.f.ctx, "other", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scan, _, err := s.f.s.SubmitJob(s.f.ctx, s.f.a, other.Library.ID, "other-scan", domain.JobPriorityManual, s.f.policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.f.s.Pool.Exec(s.f.ctx, `UPDATE jobs SET state='running',owner='dead',generation=1,attempts=1,lease_until=clock_timestamp()-interval '1 second' WHERE id=$1::uuid`, scan.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.f.s.StopExpiredNFOWriteJobs(s.f.ctx, 0); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal("unbounded sweep accepted", err)
	}
	if n, err := s.f.s.StopExpiredNFOWriteJobs(s.f.ctx, 4); err != nil || n != 1 {
		t.Fatal("expired write not stopped", n, err)
	}
	if state, code := s.state(t); state != domain.JobFailed || code != "job_timeout" {
		t.Fatal("expired journaled write", state, code)
	}
	if after := s.finishedAudit(t); after["reason"] != "lease_expired" {
		t.Fatal("job.finished", after)
	}
	if j := s.f.get(t, scan.ID); j.State != domain.JobRunning {
		t.Fatal("nfo write sweep ended another kind", j.State)
	}
	if listed, err := s.f.s.ListNFOWriteCommitRecoveries(s.f.ctx, 10); err != nil || len(listed) != 1 || listed[0] != s.job.ID {
		t.Fatal("stopped write not offered to recovery", listed, err)
	}
}
