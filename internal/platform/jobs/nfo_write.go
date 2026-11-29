package jobs

import (
	"context"
	"errors"
	"time"

	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
)

// NFOWriteOptions enables nfo_write claims and the recovery loop. Without it
// the runner never claims an nfo_write job and never acquires recovery leases.
type NFOWriteOptions struct {
	Repository app.NFOWriteExecutionRepository
	Committer  app.NFOWriteCommitter
	// RecoveryInterval paces the scan for stopped, unresolved jobs.
	RecoveryInterval time.Duration
	// RecoveryLease is the TTL of each recovery lease; it is renewed at a third.
	RecoveryLease time.Duration
	// RecoveryBatch bounds how many jobs one pass resolves.
	RecoveryBatch int
	// CleanupBatch bounds how many resolved tokens one pass cleans. Cleanup
	// runs when Repository and Committer also implement the cleanup sides.
	CleanupBatch int
	worker       *app.NFOWriteWorker
	cleaner      *app.NFOWriteCleaner
}

func (r *Runner) configureNFOWrite() error {
	if r.options.NFOWrite == nil {
		return nil
	}
	n := *r.options.NFOWrite
	if n.RecoveryInterval == 0 {
		n.RecoveryInterval = 5 * time.Second
	}
	if n.RecoveryLease == 0 {
		n.RecoveryLease = r.options.LeaseDuration
	}
	if n.RecoveryBatch == 0 {
		n.RecoveryBatch = 4
	}
	if n.CleanupBatch == 0 {
		n.CleanupBatch = 8
	}
	if _, ok := r.repository.(stagesClaimer); !ok || n.Repository == nil || n.Committer == nil || n.RecoveryInterval < 100*time.Millisecond || n.RecoveryInterval > 10*time.Minute || n.RecoveryBatch < 1 || n.RecoveryBatch > 100 || n.CleanupBatch < 1 || n.CleanupBatch > 100 {
		return domain.ErrInvalid
	}
	worker, err := app.NewNFOWriteWorker(n.Repository, n.Committer, r.options.Owner, n.RecoveryLease)
	if err != nil {
		return err
	}
	n.worker = worker
	repository, cleanable := n.Repository.(app.NFOWriteCleanupRepository)
	files, removable := n.Committer.(app.NFOWriteCommitFileCleaner)
	if cleanable && removable {
		if n.cleaner, err = app.NewNFOWriteCleaner(repository, files, r.options.Owner, n.RecoveryLease); err != nil {
			return err
		}
	}
	r.options.NFOWrite = &n
	return nil
}

// executeNFOWrite runs the entries under the claimed lease. A rejected entry
// fails the job without being a repository error.
func (r *Runner) executeNFOWrite(ctx context.Context, lease domain.JobLease) (error, bool) {
	options := r.options.NFOWrite
	if options == nil {
		return domain.ErrScanUnavailable, false
	}
	err := options.worker.Run(ctx, lease)
	if err == nil || errors.Is(err, app.ErrNFOWritePartial) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err, false
	}
	return err, true
}

// finishNFOWrite stops the job. An unresolved stop is left to the recovery
// loop, which may still need to roll back a token between backup and Rename.
func (r *Runner) finishNFOWrite(ctx context.Context, lease domain.JobLease, state, code string) error {
	options := r.options.NFOWrite
	if options == nil {
		return domain.ErrInvalid
	}
	resolved, err := options.Repository.FinishNFOWriteJob(ctx, lease, state, code)
	if err == nil && !resolved {
		r.logger.InfoContext(ctx, "nfo write job awaits recovery", "component", "jobs", "taskId", lease.Job.ID, "state", state)
	}
	return err
}

// nfoWriteInterruption reports whether an nfo_write run that the work window
// or a shutdown interrupted ends its claim through StopNFOWriteJob, and
// whether that stop is planned: the window closed and the run stopped for it,
// which refunds the claim of a job without a journal, as PauseJob would. A
// run that ended (nil, or ErrNFOWritePartial after every entry concluded) is
// finished as such, and a real failure that raced a window closure is still a
// failure, as for every other kind; a shutdown stops the run whatever ended it.
func nfoWriteInterruption(err error, windowClosed, stopping bool) (stop, planned bool) {
	if err == nil || errors.Is(err, app.ErrNFOWritePartial) {
		return false, false
	}
	planned = windowClosed && errors.Is(err, context.Canceled)
	return planned || stopping, planned
}

// stopNFOWrite ends the claim of an interrupted nfo_write run with a fresh
// bounded context. A stop that cannot be saved is left to lease expiry: the
// recovery loop's sweep stops the job even while the work window is closed.
// It returns the span outcome.
func (r *Runner) stopNFOWrite(ctx context.Context, lease domain.JobLease, planned bool) string {
	options := r.options.NFOWrite
	if options == nil {
		r.logPersistenceFailure(ctx, lease)
		return "released"
	}
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.options.DBOperationTimeout)
	defer cancel()
	state, resolved, err := options.Repository.StopNFOWriteJob(dbCtx, lease, planned)
	if err != nil {
		r.logPersistenceFailure(ctx, lease)
		return "released"
	}
	if !resolved {
		r.logger.InfoContext(ctx, "nfo write job awaits recovery", "component", "jobs", "taskId", lease.Job.ID, "state", state)
	}
	if state == domain.JobQueued {
		return "released"
	}
	return state
}

// recoverNFOWrites is a service-lifetime loop. Recovery restores safety for
// stopped writes, so it ignores the work window. Cleanup of resolved tokens
// follows each pass.
func (r *Runner) recoverNFOWrites(ctx context.Context) {
	options := r.options.NFOWrite
	for r.wait(ctx, options.RecoveryInterval) {
		// A dead worker, or an interrupted run whose stop could not be saved,
		// leaves its job running until the lease expires. A claim sweeps such
		// jobs, but no claim runs while the work window is closed, so each
		// pass stops them first; recovery can then take their leases.
		dbCtx, cancel := context.WithTimeout(ctx, r.options.DBOperationTimeout)
		stopped, err := options.Repository.StopExpiredNFOWriteJobs(dbCtx, options.RecoveryBatch)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.logger.Warn("nfo write recovery incomplete", "component", "jobs", "code", "nfo_write_recovery")
		} else if stopped > 0 {
			r.logger.Info("expired nfo write jobs stopped", "component", "jobs", "count", stopped)
		}
		resolved, err := options.worker.RecoverPending(ctx, options.RecoveryBatch)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.logger.Warn("nfo write recovery incomplete", "component", "jobs", "code", "nfo_write_recovery")
		}
		if resolved > 0 {
			r.logger.Info("nfo write jobs recovered", "component", "jobs", "count", resolved)
		}
		if options.cleaner == nil {
			continue
		}
		// Resolved tokens release their retained files and attempt capacity.
		cleaned, err := options.cleaner.CleanPending(ctx, options.CleanupBatch)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.logger.Warn("nfo write cleanup incomplete", "component", "jobs", "code", "nfo_write_cleanup")
		}
		if cleaned > 0 {
			r.logger.Info("nfo write tokens cleaned", "component", "jobs", "count", cleaned)
		}
	}
}
