package postgres

import (
	"context"
	"errors"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/jackc/pgx/v5"
)

// jobExpirySweepMax bounds the jobs one sweep changes; the next claim
// continues with the rest.
const jobExpirySweepMax = 64

// endedJobOutcome is the state and code a claim leaves when it ends without
// its kind's finish: cancelled when cancellation was requested, failed with
// job_attempts_exhausted when an unplanned end used the last attempt, queued
// otherwise. A planned pause refunds the claim, so it never spends the last
// attempt.
func endedJobOutcome(current domain.JobLease, planned bool) (string, string) {
	switch {
	case current.Job.CancelRequested:
		return domain.JobCancelled, ""
	case !planned && current.Job.Attempts >= current.Policy.MaxAttempts:
		return domain.JobFailed, "job_attempts_exhausted"
	}
	return domain.JobQueued, ""
}

// endedJobReason names, in the job.finished audit, the path that ended a job
// without its kind's finish: a planned pause (work window) or a release
// (service stopping). The expired-lease sweep records "lease_expired".
func endedJobReason(planned bool) string {
	if planned {
		return "paused"
	}
	return "released"
}

// sweepExpiredJobs ends, in the caller's job transaction, up to limit claims
// whose lease expired: a worker died, stalled, or could not save its stop.
// kind limits the sweep to one job kind; empty sweeps every kind. An expired
// claim keeps the attempt it used, so its outcome is endedJobOutcome of an
// unplanned end, except that an nfo_write job holding a commit journal cannot
// be requeued or reassigned (schema49): it stops as failed with job_timeout,
// or cancelled, for the recovery lease. An nfo_export job that ends runs its
// child handling (endNFOExport) and returns to the queue instead when it is
// cancelled and its child is still active. Exports are swept after the other
// kinds, so a child write job whose lease expired with its export's is
// terminal before the export settles it. Every job that ends is recorded
// (recordJobEnded). It returns how many jobs it changed.
func sweepExpiredJobs(ctx context.Context, tx pgx.Tx, webhooks bool, kind string, limit int) (int, error) {
	// Historical schemas without the commit journal leave NFO writes alone.
	var journal bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('nfo_write_commit_journal') IS NOT NULL`).Scan(&journal); err != nil {
		return 0, storageError(err)
	}
	rows, err := tx.Query(ctx, `SELECT `+leaseColumns+` FROM jobs WHERE state='running' AND lease_until<=clock_timestamp() AND ($1='' OR kind=$1) AND (kind<>'nfo_write' OR $3) ORDER BY kind='nfo_export',lease_until,id LIMIT $2 FOR UPDATE`, kind, limit, journal)
	if err != nil {
		return 0, storageError(err)
	}
	var expired []domain.JobLease
	for rows.Next() {
		l, err := scanLease(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		expired = append(expired, l)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return 0, storageError(err)
	}
	for _, l := range expired {
		state, code := endedJobOutcome(l, false)
		switch {
		case l.Job.Kind == domain.JobNFOWrite:
			var journaled bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM nfo_write_commit_journal WHERE job_id=$1::uuid)`, l.Job.ID).Scan(&journaled); err != nil {
				return 0, storageError(err)
			}
			if journaled {
				state, code = domain.JobFailed, "job_timeout"
				if l.Job.CancelRequested {
					state, code = domain.JobCancelled, ""
				}
			}
		case l.Job.Kind == domain.JobNFOExport && state != domain.JobQueued:
			// The sweep runs inside every claim: an integrity error of one
			// export (no state row, a child that wrote more than it held)
			// ends that job without its child handling rather than failing
			// every claim. A failed statement aborts the transaction, so the
			// update below then fails the claim as any storage error does.
			ended, err := endNFOExport(ctx, tx, l.Job.ID, state)
			switch {
			case err == nil:
				state = ended
				if state == domain.JobQueued {
					code = ""
				}
			case !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrDatabase):
				return 0, err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE jobs SET state=$2,error_code=$3,finished_at=CASE WHEN $2='queued' THEN NULL ELSE clock_timestamp() END,owner=NULL,lease_until=NULL WHERE id=$1::uuid AND state='running' AND lease_until<=clock_timestamp()`, l.Job.ID, state, code)
		if err != nil {
			return 0, storageError(err)
		}
		if tag.RowsAffected() != 1 {
			return 0, domain.ErrDatabase
		}
		if state != domain.JobQueued {
			if err = recordJobEnded(ctx, tx, webhooks, l.Job, state, code, "lease_expired"); err != nil {
				return 0, err
			}
		}
	}
	return len(expired), nil
}

// recordJobEnded records a job that an expired-lease sweep or a generic
// release made terminal, paths that bypass the kind's own finish: the
// job.finished audit row with the reason and, for an inventory scan that
// failed, scan.failed (G12.1; a cancelled scan raises nothing).
func recordJobEnded(ctx context.Context, tx pgx.Tx, webhooks bool, job domain.Job, state, code, reason string) error {
	if err := auditAccount(ctx, tx, domain.Actor{}, "job.finished", job.ID, nil, map[string]any{"state": state, "errorCode": code, "reason": reason}); err != nil {
		return err
	}
	if job.Kind == domain.JobInventoryScan {
		return appendScanFinished(ctx, tx, webhooks, job, state, code, 0, false)
	}
	return nil
}

// StopExpiredNFOWriteJobs implements app.NFOWriteExecutionRepository: the
// nfo_write part of the claim sweep, for the recovery loop, which runs while
// no claim does (work window closed). A journaled job stops for recovery; one
// without a journal returns to the queue or ends when its attempts are spent.
func (s *Store) StopExpiredNFOWriteJobs(ctx context.Context, limit int) (int, error) {
	if ctx == nil || limit < 1 || limit > 100 {
		return 0, domain.ErrInvalid
	}
	tx, err := s.jobTransaction(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	n, err := sweepExpiredJobs(ctx, tx, s.webhooksOn(), domain.JobNFOWrite, limit)
	if err != nil {
		return 0, err
	}
	return n, storageError(tx.Commit(ctx))
}
