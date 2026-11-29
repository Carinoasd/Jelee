package app

import (
	"context"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"time"
)

// JobRepository rechecks the live session and administrator role for every
// public operation. Retention bounds the lifetime of idempotency replay.
type JobRepository interface {
	SubmitJob(context.Context, domain.Actor, string, string, string, domain.JobPolicy) (domain.Job, bool, error)
	RetryJob(context.Context, domain.Actor, string, string, domain.JobPolicy) (domain.Job, bool, error)
	CancelJob(context.Context, domain.Actor, string) (domain.Job, error)
	GetJob(context.Context, domain.Actor, string) (domain.Job, error)
	ListJobs(context.Context, domain.Actor, string, int, string) ([]domain.Job, error)
	ListInventory(context.Context, domain.Actor, string, string, int) ([]domain.InventoryEntry, error)
	ListLibraries(context.Context, domain.Actor, string, int) ([]domain.LibrarySummary, error)
}

// JobExecutionRepository uses fenced leases. Stale owners cannot checkpoint,
// complete, renew or release a job. Methods use short transactions only.
// NextScanDirectory may return domain.ErrScanRestartPending: restarting an
// interrupted directory committed part of its cleanup, ask again at once.
type JobExecutionRepository interface {
	ClaimJob(context.Context, string, bool, time.Duration) (domain.JobLease, error)
	HeartbeatJob(context.Context, domain.JobLease, time.Duration) (bool, error)
	NextScanDirectory(context.Context, domain.JobLease) (domain.ScanDirectory, error)
	SaveScanBatch(context.Context, domain.JobLease, domain.ScanDirectory, domain.ScanBatch) error
	FinishJob(context.Context, domain.JobLease, string, string) error
	ReleaseJob(context.Context, domain.JobLease) error
}

// InventoryScanner streams bounded batches from one directory. It never
// modifies media or derives catalog entries, and never follows external roots.
type InventoryScanner interface {
	ScanDirectory(context.Context, domain.ScanDirectory, func(domain.ScanBatch) error) error
}

// JobCancellationNotifier promptly signals local work after the repository has
// committed an authorized cancellation. Durable flags and lease fences remain
// authoritative when the owner is elsewhere or no local execution exists.
type JobCancellationNotifier interface {
	NotifyJobCancellation(string)
}

// JobCancellationReader provides a bounded, read-only check of the committed
// flag for the exact live owner/generation. It never renews a lease.
type JobCancellationReader interface {
	ReadJobCancellation(context.Context, domain.JobLease) (bool, error)
}

// JobProgressReader reads the progress of a claimed job for the task log
// (G46.3). Like JobCancellationReader it reads committed state only, takes
// no lock and fails with domain.ErrJobLeaseLost once the lease is gone.
type JobProgressReader interface {
	ReadJobProgress(context.Context, domain.JobLease) (domain.JobProgress, error)
}

// JobPauseRepository returns a live lease to the queue for a planned window
// closure. Completed checkpoints remain; this claim does not consume a failure
// attempt. Persisted cancellation wins. Stale or expired leases cannot pause.
type JobPauseRepository interface {
	PauseJob(context.Context, domain.JobLease) error
}

// ScanDirectoryClaimer hands distinct ready directories to the concurrent
// scan slots of one live lease. A claim belongs to that lease generation;
// batches for a directory claimed by another slot are rejected. NotFound
// means nothing is ready now while other claimed directories may still add
// children; callers wait for an outstanding slot before asking again. Like
// NextScanDirectory it may return domain.ErrScanRestartPending.
type ScanDirectoryClaimer interface {
	ClaimScanDirectory(context.Context, domain.JobLease) (domain.ScanDirectory, error)
}
