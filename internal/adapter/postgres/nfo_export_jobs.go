package postgres

import (
	"context"
	"errors"

	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/tracing"
	"github.com/jackc/pgx/v5"
)

var (
	_ app.NFOExportJobRepository       = (*Store)(nil)
	_ app.NFOExportExecutionRepository = (*Store)(nil)
)

// SubmitNFOExportJob admits a batch NFO export of one library. The library
// must be read-only with the write permission (domain.ErrNFOWriteDisabled
// otherwise) and have no active job. Replay of the same key, library and
// priority returns the first job. Its progress total is the library's item
// count at admission.
func (s *Store) SubmitNFOExportJob(ctx context.Context, actor domain.Actor, library, key, priority string, policy domain.JobPolicy) (domain.Job, bool, error) {
	return s.SubmitNFOExportModeJob(ctx, actor, library, key, priority, domain.NFOExportAll, policy)
}

// SubmitNFOExportModeJob is SubmitNFOExportJob with an export mode. The mode is
// part of the request: replaying a key with another mode is domain.ErrConflict.
func (s *Store) SubmitNFOExportModeJob(ctx context.Context, actor domain.Actor, library, key, priority, mode string, policy domain.JobPolicy) (domain.Job, bool, error) {
	if ctx == nil || !domain.ValidNFOExportMode(mode) || !domain.ValidID(library) || !validJobKey(key) || !validJobPolicy(policy) || (priority != domain.JobPriorityManual && priority != domain.JobPriorityBackground) {
		return domain.Job{}, false, domain.ErrInvalid
	}
	tx, err := s.authorizedJobs(ctx, actor)
	if err != nil {
		return domain.Job{}, false, err
	}
	defer tx.Rollback(ctx)
	old, err := scanJob(tx.QueryRow(ctx, `SELECT `+jobColumns+` FROM jobs WHERE actor_id=$1 AND idempotency_key=$2`, actor.UserID, key))
	if err == nil {
		if old.Kind != domain.JobNFOExport || old.LibraryID != library || old.Priority != priority {
			return domain.Job{}, false, domain.ErrConflict
		}
		var oldMode string
		if err = tx.QueryRow(ctx, `SELECT mode FROM nfo_export_job_state WHERE job_id=$1::uuid`, old.ID).Scan(&oldMode); err != nil {
			return domain.Job{}, false, storageError(err)
		}
		if oldMode != mode {
			return domain.Job{}, false, domain.ErrConflict
		}
		if err = probeAdminStillLive(ctx, tx, actor); err != nil {
			return domain.Job{}, false, err
		}
		return old, true, storageError(tx.Commit(ctx))
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return domain.Job{}, false, err
	}
	var writable bool
	if err = tx.QueryRow(ctx, `SELECT nfo_mode='read-only' AND nfo_write_enabled FROM libraries WHERE id=$1::uuid FOR SHARE`, library).Scan(&writable); err != nil {
		return domain.Job{}, false, storageError(err)
	}
	if !writable {
		return domain.Job{}, false, domain.ErrNFOWriteDisabled
	}
	if err = libraryAdmission(ctx, tx, library, policy); err != nil {
		return domain.Job{}, false, err
	}
	job, err := scanJob(tx.QueryRow(ctx, `INSERT INTO jobs(library_id,actor_id,idempotency_key,kind,priority,queue_limit,history_limit,max_entries,max_directories,max_attempts,missing_count_limit,missing_percent_limit,progress_total,progress_total_at) VALUES($1::uuid,$2::uuid,$3,'nfo_export',$4,$5,$6,$7,$8,$9,$10,$11,
 (SELECT count(*) FROM items WHERE library_id=$1::uuid),clock_timestamp()) RETURNING `+jobColumns,
		library, actor.UserID, key, priority, policy.QueueLimit, policy.HistoryLimit, policy.MaxEntries, policy.MaxDirectories, policy.MaxAttempts, policy.MissingCountLimit, policy.MissingPercentLimit))
	if err != nil {
		return domain.Job{}, false, err
	}
	tracing.Remember(ctx, tracing.LinkJob, job.ID)
	if _, err = tx.Exec(ctx, `INSERT INTO nfo_export_job_state(job_id,library_id,mode,updated_at) VALUES($1::uuid,$2::uuid,$3,clock_timestamp())`, job.ID, library, mode); err != nil {
		return domain.Job{}, false, storageError(err)
	}
	if err = trimJobs(ctx, tx, policy.HistoryLimit); err != nil {
		return domain.Job{}, false, err
	}
	if err = auditAccount(ctx, tx, actor, "nfo.export_submitted", job.ID, nil, map[string]any{"libraryId": library, "priority": priority, "mode": mode}); err != nil {
		return domain.Job{}, false, err
	}
	if err = probeAdminStillLive(ctx, tx, actor); err != nil {
		return domain.Job{}, false, err
	}
	return job, false, storageError(tx.Commit(ctx))
}

// GetNFOExportState reads the progress of an nfo_export job. A job of another
// kind has no state row and is domain.ErrNotFound.
func (s *Store) GetNFOExportState(ctx context.Context, actor domain.Actor, job string) (domain.NFOExportJobState, error) {
	if ctx == nil {
		return domain.NFOExportJobState{}, domain.ErrInvalid
	}
	if !domain.ValidID(job) {
		return domain.NFOExportJobState{}, domain.ErrNotFound
	}
	tx, err := s.authorizedJobs(ctx, actor)
	if err != nil {
		return domain.NFOExportJobState{}, err
	}
	defer tx.Rollback(ctx)
	var v domain.NFOExportJobState
	err = tx.QueryRow(ctx, `SELECT job_id::text,library_id::text,mode,cursor_item_id::text,child_job_id::text,chunk,written,fixed,unfixable,unchanged,skipped_existing,skipped_missing,skipped_invalid,skipped_other,failed,updated_at FROM nfo_export_job_state WHERE job_id=$1::uuid`, job).
		Scan(&v.JobID, &v.LibraryID, &v.Mode, &v.CursorItemID, &v.ChildJobID, &v.Chunks, &v.Written, &v.Fixed, &v.Unfixable, &v.Unchanged, &v.SkippedExisting, &v.SkippedMissing, &v.SkippedInvalid, &v.SkippedOther, &v.Failed, &v.UpdatedAt)
	if err != nil {
		return domain.NFOExportJobState{}, storageError(err)
	}
	v.UpdatedAt = v.UpdatedAt.UTC()
	return v, storageError(tx.Commit(ctx))
}

// fencedNFOExport fences the lease and requires an nfo_export job.
func fencedNFOExport(ctx context.Context, tx pgx.Tx, l domain.JobLease) (domain.JobLease, error) {
	current, err := fencedJob(ctx, tx, l)
	if err != nil {
		return domain.JobLease{}, err
	}
	if current.Job.Kind != domain.JobNFOExport {
		return domain.JobLease{}, domain.ErrInvalid
	}
	return current, nil
}

// nfoExportRow is the locked state row of an export job.
type nfoExportRow struct {
	library string
	mode    string
	cursor  *string
	chunk   int
	child   *string
	entries int
}

func lockNFOExportRow(ctx context.Context, tx pgx.Tx, job string) (nfoExportRow, error) {
	var r nfoExportRow
	err := tx.QueryRow(ctx, `SELECT library_id::text,mode,cursor_item_id::text,chunk,child_job_id::text,child_entries FROM nfo_export_job_state WHERE job_id=$1::uuid FOR UPDATE`, job).
		Scan(&r.library, &r.mode, &r.cursor, &r.chunk, &r.child, &r.entries)
	return r, storageError(err)
}

// nfoExportProgress mirrors the counters into the job's files and skipped
// columns, under the lease fence: files are items exported, fixed or already
// equal, skipped are items left out, unfixable or failed.
func nfoExportProgress(ctx context.Context, tx pgx.Tx, lease domain.JobLease) error {
	return guardedJobUpdate(ctx, tx, lease, nfoExportProgressSQL, lease.Job.ID)
}

const nfoExportProgressSQL = `UPDATE jobs SET files=(SELECT written+fixed+unchanged FROM nfo_export_job_state WHERE job_id=$1::uuid),skipped=(SELECT skipped_existing+skipped_missing+skipped_invalid+skipped_other+unfixable+failed FROM nfo_export_job_state WHERE job_id=$1::uuid) WHERE id=$1::uuid`

// mirrorNFOExportProgress is nfoExportProgress without the lease fence, for
// a caller that holds the locked job row without a live lease (an
// expired-lease sweep) or that fences the lease in its final update (a finish
// or a release).
func mirrorNFOExportProgress(ctx context.Context, tx pgx.Tx, job string) error {
	_, err := tx.Exec(ctx, nfoExportProgressSQL, job)
	return storageError(err)
}

// endNFOExport is the child handling of an export job that ends: a finish, a
// generic release, or an expired-lease sweep. It asks an outstanding child to
// stop and folds a terminal child into the counters, then removes the
// preparations of chunks that never reached a child. A cancelled export whose
// child is still queued or running is not ended: it reports queued, and the
// caller returns the job to the queue (cancellation stays requested) so a
// worker finishes it once the child is terminal. Succeeding with an unsettled
// child is a conflict. It returns the state the caller stores.
func endNFOExport(ctx context.Context, tx pgx.Tx, job, state string) (string, error) {
	row, err := lockNFOExportRow(ctx, tx, job)
	if err != nil {
		return "", err
	}
	if row.child != nil {
		if state == domain.JobSucceeded {
			return "", domain.ErrConflict
		}
		if err = requestNFOExportChildCancel(ctx, tx, *row.child); err != nil {
			return "", err
		}
		settled, err := settleNFOExportChild(ctx, tx, job, row, 0)
		if err != nil {
			return "", err
		}
		if settled {
			if err = mirrorNFOExportProgress(ctx, tx, job); err != nil {
				return "", err
			}
		} else if state == domain.JobCancelled {
			return domain.JobQueued, nil
		}
	}
	// Preparations of a chunk that never reached a child are of no use.
	if _, err = tx.Exec(ctx, `DELETE FROM nfo_write_preparations WHERE actor_id=(SELECT actor_id FROM jobs WHERE id=$1::uuid) AND starts_with(idempotency_key,$2)`, job, "nfo-export:"+job+":"); err != nil {
		return "", storageError(err)
	}
	return state, nil
}

// requestNFOExportChildCancel asks the export job's outstanding child to stop,
// as CancelJob does for any nfo_write job: a queued child ends at once, a
// running one at its next heartbeat. A terminal child is left alone.
func requestNFOExportChildCancel(ctx context.Context, tx pgx.Tx, child string) error {
	_, err := tx.Exec(ctx, `UPDATE jobs SET cancel_requested=true,state=CASE WHEN state='queued' THEN 'cancelled' ELSE state END,finished_at=CASE WHEN state='queued' THEN clock_timestamp() ELSE finished_at END WHERE id=$1::uuid AND state IN ('queued','running')`, child)
	return storageError(err)
}

// nfoExportChildOutcome is what a terminal child did: how many of its entries
// a journal token replaced and, for the others, which items may have been
// refused because their target existed (see domain.NFOExportSettle).
type nfoExportChildOutcome struct {
	terminal   bool
	written    int
	candidates []string
}

// nfoExportChildOutcomeOf reads the child of row. Nothing changes; terminal is
// false while the child is queued or running. A child trimmed from the history
// is terminal with nothing written.
func nfoExportChildOutcomeOf(ctx context.Context, tx pgx.Tx, row nfoExportRow) (nfoExportChildOutcome, error) {
	var state string
	err := tx.QueryRow(ctx, `SELECT state FROM jobs WHERE id=$1::uuid FOR UPDATE`, *row.child).Scan(&state)
	missing := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !missing {
		return nfoExportChildOutcome{}, storageError(err)
	}
	if !missing && (state == domain.JobQueued || state == domain.JobRunning) {
		return nfoExportChildOutcome{}, nil
	}
	out := nfoExportChildOutcome{terminal: true}
	if missing {
		return out, nil
	}
	// A settlement phase of 2 is the terminal "replaced" of a journal token.
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM nfo_write_entries e WHERE e.job_id=$1::uuid AND EXISTS(SELECT 1 FROM nfo_write_commit_journal w JOIN nfo_write_commit_settlements s ON s.token=w.token WHERE w.job_id=e.job_id AND w.sequence=e.sequence AND s.phase=$2)`, *row.child, int16(domain.NFOWriteCommitReplaced)).Scan(&out.written); err != nil {
		return nfoExportChildOutcome{}, storageError(err)
	}
	if out.written > row.entries {
		return nfoExportChildOutcome{}, domain.ErrDatabase
	}
	if row.mode != domain.NFOExportMissing || out.written == row.entries {
		return out, nil
	}
	// An unreplaced create entry may have lost to a file that appeared at the
	// target. Not a candidate: an entry whose token reached the backup phase
	// (the link may have happened) and was not rolled back, because the file
	// at its target can then be its own.
	rows, err := tx.Query(ctx, `SELECT e.item_id::text FROM nfo_write_entries e WHERE e.job_id=$1::uuid
 AND NOT EXISTS(SELECT 1 FROM nfo_write_commit_journal w JOIN nfo_write_commit_settlements s ON s.token=w.token WHERE w.job_id=e.job_id AND w.sequence=e.sequence AND s.phase=$2)
 AND NOT EXISTS(SELECT 1 FROM nfo_write_commit_journal w JOIN nfo_write_commit_settlements s1 ON s1.token=w.token AND s1.phase=$3 WHERE w.job_id=e.job_id AND w.sequence=e.sequence
  AND NOT EXISTS(SELECT 1 FROM nfo_write_commit_settlements s3 WHERE s3.token=w.token AND s3.phase=$4)) ORDER BY e.sequence`,
		*row.child, int16(domain.NFOWriteCommitReplaced), int16(domain.NFOWriteCommitBackedUp), int16(domain.NFOWriteCommitRolledBack))
	if err != nil {
		return nfoExportChildOutcome{}, storageError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nfoExportChildOutcome{}, storageError(err)
		}
		out.candidates = append(out.candidates, id)
	}
	if err = rows.Err(); err != nil {
		return nfoExportChildOutcome{}, storageError(err)
	}
	return out, nil
}

// settleNFOExportChild folds a terminal child into the counters: entries the
// child replaced are written, existing of the others are skipped_existing and
// every remaining prepared entry is failed. A child that was trimmed from the
// history counts as failed. It reports false and changes nothing while the
// child is queued or running.
func settleNFOExportChild(ctx context.Context, tx pgx.Tx, job string, row nfoExportRow, existing int) (bool, error) {
	out, err := nfoExportChildOutcomeOf(ctx, tx, row)
	if err != nil || !out.terminal {
		return false, err
	}
	if existing < 0 || existing > len(out.candidates) {
		return false, domain.ErrConflict
	}
	// A fix-mode child's replaced entries are repairs, not exports.
	written, fixed := out.written, 0
	if row.mode == domain.NFOExportFix {
		written, fixed = 0, out.written
	}
	_, err = tx.Exec(ctx, `UPDATE nfo_export_job_state SET child_job_id=NULL,child_entries=0,written=written+$2,fixed=fixed+$5,skipped_existing=skipped_existing+$4,failed=failed+$3,updated_at=clock_timestamp() WHERE job_id=$1::uuid`, job, written, row.entries-out.written-existing, existing, fixed)
	return err == nil, storageError(err)
}

// SettleNFOExportChild implements app.NFOExportExecutionRepository for the
// settle step of a missing-mode export: existing of the step's candidates have
// an NFO and are counted as skipped_existing; the rest of the child's
// unreplaced entries are failures. The child's outcome is read again under the
// lock, so a stale step cannot over-count.
func (s *Store) SettleNFOExportChild(ctx context.Context, lease domain.JobLease, existing int) error {
	if ctx == nil || existing < 0 {
		return domain.ErrInvalid
	}
	tx, err := s.jobTransaction(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = fencedNFOExport(ctx, tx, lease); err != nil {
		return err
	}
	row, err := lockNFOExportRow(ctx, tx, lease.Job.ID)
	if err != nil {
		return err
	}
	if row.child == nil || row.mode != domain.NFOExportMissing {
		return domain.ErrConflict
	}
	settled, err := settleNFOExportChild(ctx, tx, lease.Job.ID, row, existing)
	if err != nil {
		return err
	}
	if !settled {
		return domain.ErrConflict
	}
	if err = nfoExportProgress(ctx, tx, lease); err != nil {
		return err
	}
	return storageError(tx.Commit(ctx))
}

// nfoExportActor is the administrator who submitted the job, bound to their
// longest-lived live session; domain.ErrForbidden when there is none.
func nfoExportActor(ctx context.Context, tx pgx.Tx, job string) (domain.Actor, error) {
	var actor domain.Actor
	err := tx.QueryRow(ctx, `SELECT u.id::text,s.id::text FROM jobs j JOIN users u ON u.id=j.actor_id JOIN sessions s ON s.user_id=u.id
 WHERE j.id=$1::uuid AND u.is_admin AND NOT u.disabled AND u.deleted_at IS NULL AND s.revoked_at IS NULL AND s.expires_at>now()
 ORDER BY s.expires_at DESC,s.id LIMIT 1`, job).Scan(&actor.UserID, &actor.SessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Actor{}, domain.ErrForbidden
	}
	return actor, storageError(err)
}

// NextNFOExportStep implements app.NFOExportExecutionRepository. A finished
// child is folded into the counters first. While a child is outstanding the
// step only says Waiting. The actor is the administrator who submitted the job,
// bound to their longest-lived live session, so a job outlives the session
// that submitted it but not the administrator's rights.
func (s *Store) NextNFOExportStep(ctx context.Context, lease domain.JobLease, limit int) (domain.NFOExportStep, error) {
	if ctx == nil || limit < 1 || limit > 1000 {
		return domain.NFOExportStep{}, domain.ErrInvalid
	}
	tx, err := s.jobTransaction(ctx)
	if err != nil {
		return domain.NFOExportStep{}, err
	}
	defer tx.Rollback(ctx)
	current, err := fencedNFOExport(ctx, tx, lease)
	if err != nil {
		return domain.NFOExportStep{}, err
	}
	row, err := lockNFOExportRow(ctx, tx, lease.Job.ID)
	if err != nil {
		return domain.NFOExportStep{}, err
	}
	if row.child != nil {
		if current.Job.CancelRequested {
			if err = requestNFOExportChildCancel(ctx, tx, *row.child); err != nil {
				return domain.NFOExportStep{}, err
			}
		}
		if row.mode == domain.NFOExportMissing && !current.Job.CancelRequested {
			// Unreplaced create entries may have lost to a file that appeared;
			// the run looks at the targets before they are counted.
			out, err := nfoExportChildOutcomeOf(ctx, tx, row)
			if err != nil {
				return domain.NFOExportStep{}, err
			}
			if out.terminal && len(out.candidates) > 0 {
				actor, err := nfoExportActor(ctx, tx, lease.Job.ID)
				if err != nil {
					return domain.NFOExportStep{}, err
				}
				return domain.NFOExportStep{Actor: actor, Chunk: row.chunk, Mode: row.mode, Settle: &domain.NFOExportSettle{Candidates: out.candidates}}, storageError(tx.Commit(ctx))
			}
		}
		settled, err := settleNFOExportChild(ctx, tx, lease.Job.ID, row, 0)
		if err != nil {
			return domain.NFOExportStep{}, err
		}
		if !settled {
			return domain.NFOExportStep{Waiting: true}, storageError(tx.Commit(ctx))
		}
		if err = nfoExportProgress(ctx, tx, lease); err != nil {
			return domain.NFOExportStep{}, err
		}
	}
	if current.Job.CancelRequested {
		// The settled child stays recorded; the caller stops.
		if err = tx.Commit(ctx); err != nil {
			return domain.NFOExportStep{}, storageError(err)
		}
		return domain.NFOExportStep{}, context.Canceled
	}
	step := domain.NFOExportStep{Chunk: row.chunk, Mode: row.mode}
	if step.Actor, err = nfoExportActor(ctx, tx, lease.Job.ID); err != nil {
		return domain.NFOExportStep{}, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text FROM items WHERE library_id=$1::uuid AND ($2::uuid IS NULL OR id>$2::uuid) ORDER BY id LIMIT $3`, row.library, row.cursor, limit)
	if err != nil {
		return domain.NFOExportStep{}, storageError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return domain.NFOExportStep{}, storageError(err)
		}
		step.Items = append(step.Items, id)
	}
	if err = rows.Err(); err != nil {
		return domain.NFOExportStep{}, storageError(err)
	}
	rows.Close()
	return step, storageError(tx.Commit(ctx))
}

// RecordNFOExportBatch implements app.NFOExportExecutionRepository for items
// that need no child job. The cursor only moves forward; the counters and the
// job's progress columns change in the same fenced transaction.
func (s *Store) RecordNFOExportBatch(ctx context.Context, lease domain.JobLease, cursor string, c domain.NFOExportCounts) error {
	if ctx == nil || !domain.ValidID(cursor) || !c.Valid() || c.Written != 0 || c.Fixed != 0 {
		return domain.ErrInvalid
	}
	tx, err := s.jobTransaction(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = fencedNFOExport(ctx, tx, lease); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE nfo_export_job_state SET cursor_item_id=$2::uuid,unchanged=unchanged+$3,skipped_missing=skipped_missing+$4,skipped_invalid=skipped_invalid+$5,skipped_other=skipped_other+$6,failed=failed+$7,skipped_existing=skipped_existing+$8,unfixable=unfixable+$9,updated_at=clock_timestamp()
 WHERE job_id=$1::uuid AND child_job_id IS NULL AND (cursor_item_id IS NULL OR cursor_item_id<$2::uuid)`, lease.Job.ID, cursor, c.Unchanged, c.SkippedMissing, c.SkippedInvalid, c.SkippedOther, c.Failed, c.SkippedExisting, c.Unfixable)
	if err != nil {
		return storageError(err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	if err = nfoExportProgress(ctx, tx, lease); err != nil {
		return err
	}
	return storageError(tx.Commit(ctx))
}

// SubmitNFOExportChunk implements app.NFOExportExecutionRepository. In one
// transaction under the export lease it creates the child nfo_write job from
// the chunk's preparations, discards those preparations (the child owns its
// copies, and the per-actor preparation limit stays free), and records the
// child, the chunk number, the cursor and the counters. The child belongs to
// the export job (export_job_id) and so may be active beside it. A crash leaves
// either all of this or none of it.
func (s *Store) SubmitNFOExportChunk(ctx context.Context, lease domain.JobLease, actor domain.Actor, chunk int, cursor string, c domain.NFOExportCounts, preparations []string) error {
	if ctx == nil || chunk < 1 || !domain.ValidID(cursor) || !c.Valid() || c.Written != 0 || c.Fixed != 0 || len(preparations) < 1 || len(preparations) > domain.NFOExportChunkSize {
		return domain.ErrInvalid
	}
	tx, err := s.authorizedJobs(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	current, err := fencedNFOExport(ctx, tx, lease)
	if err != nil {
		return err
	}
	if current.Job.CancelRequested {
		return context.Canceled
	}
	row, err := lockNFOExportRow(ctx, tx, lease.Job.ID)
	if err != nil {
		return err
	}
	if row.child != nil || row.chunk != chunk-1 || (row.cursor != nil && *row.cursor >= cursor) {
		return domain.ErrConflict
	}
	var writable bool
	var jobActor, priority string
	if err = tx.QueryRow(ctx, `SELECT l.nfo_mode='read-only' AND l.nfo_write_enabled,j.actor_id::text,j.priority FROM jobs j JOIN libraries l ON l.id=j.library_id WHERE j.id=$1::uuid FOR SHARE OF l`, lease.Job.ID).Scan(&writable, &jobActor, &priority); err != nil {
		return storageError(err)
	}
	if jobActor != actor.UserID {
		return domain.ErrForbidden
	}
	if !writable {
		return domain.ErrNFOWriteDisabled
	}
	// The child takes the export job's policy; the queue limit was applied when
	// the export job was admitted.
	child, err := scanJob(tx.QueryRow(ctx, `INSERT INTO jobs(library_id,actor_id,idempotency_key,kind,priority,export_job_id,queue_limit,history_limit,max_entries,max_directories,max_attempts,missing_count_limit,missing_percent_limit,progress_total,progress_total_at)
 SELECT library_id,actor_id,$2,'nfo_write',priority,id,queue_limit,history_limit,max_entries,max_directories,max_attempts,missing_count_limit,missing_percent_limit,$3,clock_timestamp() FROM jobs WHERE id=$1::uuid RETURNING `+jobColumns, lease.Job.ID, domain.NFOExportChildKey(lease.Job.ID, chunk), len(preparations)))
	if err != nil {
		return err
	}
	tracing.Remember(ctx, tracing.LinkJob, child.ID)
	if err = copyNFOWriteIntents(ctx, tx, child.ID, preparations); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			err = domain.ErrConflict
		}
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM nfo_write_preparations WHERE actor_id=$1::uuid AND starts_with(idempotency_key,$2)`, actor.UserID, domain.NFOExportPreparationKeyPrefix(lease.Job.ID, chunk)); err != nil {
		return storageError(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE nfo_export_job_state SET cursor_item_id=$2::uuid,chunk=$3,child_job_id=$4::uuid,child_entries=$5,unchanged=unchanged+$6,skipped_missing=skipped_missing+$7,skipped_invalid=skipped_invalid+$8,skipped_other=skipped_other+$9,failed=failed+$10,skipped_existing=skipped_existing+$11,unfixable=unfixable+$12,updated_at=clock_timestamp() WHERE job_id=$1::uuid`,
		lease.Job.ID, cursor, chunk, child.ID, len(preparations), c.Unchanged, c.SkippedMissing, c.SkippedInvalid, c.SkippedOther, c.Failed, c.SkippedExisting, c.Unfixable); err != nil {
		return storageError(err)
	}
	if err = nfoExportProgress(ctx, tx, lease); err != nil {
		return err
	}
	if err = trimJobs(ctx, tx, current.Policy.HistoryLimit); err != nil {
		return err
	}
	if err = auditAccount(ctx, tx, actor, "nfo.write_submitted", child.ID, nil, map[string]any{"total": len(preparations), "exportJobId": lease.Job.ID, "chunk": chunk}); err != nil {
		return err
	}
	if err = probeAdminStillLive(ctx, tx, actor); err != nil {
		return err
	}
	return storageError(tx.Commit(ctx))
}

// YieldNFOExport implements app.NFOExportExecutionRepository. It hands the
// worker back by returning the job to the queue without consuming an attempt;
// the claim gate keeps the job there until its child is terminal. The lease
// fence stops a stale owner from requeueing a job another owner holds.
func (s *Store) YieldNFOExport(ctx context.Context, lease domain.JobLease) error {
	tx, err := s.jobTransaction(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = fencedNFOExport(ctx, tx, lease); err != nil {
		return err
	}
	if err = requeueNFOExport(ctx, tx, lease); err != nil {
		return err
	}
	return storageError(tx.Commit(ctx))
}

func requeueNFOExport(ctx context.Context, tx pgx.Tx, lease domain.JobLease) error {
	return guardedJobUpdate(ctx, tx, lease, `UPDATE jobs SET state='queued',attempts=GREATEST(attempts-1,0),owner=NULL,lease_until=NULL WHERE id=$1::uuid`, lease.Job.ID)
}

// FinishNFOExport makes an nfo_export job terminal under its lease fence. A
// job that stops with an outstanding child asks the child to stop; a cancelled
// job whose child is still running goes back to the queue instead (cancel
// requested, so it ends at its next turn), because the child's outcome is
// still to be counted. Succeeding with an unsettled child is a conflict.
func (s *Store) FinishNFOExport(ctx context.Context, l domain.JobLease, state, code string) error {
	if !validJobError(state, code) && !(state == domain.JobFailed && code == "nfo_export_failed") {
		return domain.ErrInvalid
	}
	tx, err := s.jobTransaction(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	current, err := fencedNFOExport(ctx, tx, l)
	if err != nil {
		return err
	}
	if state == domain.JobSucceeded && current.Job.CancelRequested {
		return domain.ErrConflict
	}
	// The updates below fence the lease again, so a lease that expires during
	// the child handling rolls the whole finish back.
	ended, err := endNFOExport(ctx, tx, l.Job.ID, state)
	if err != nil {
		return err
	}
	if ended == domain.JobQueued {
		if err = requeueNFOExport(ctx, tx, l); err != nil {
			return err
		}
		return storageError(tx.Commit(ctx))
	}
	if err = guardedJobUpdate(ctx, tx, current, `UPDATE jobs SET state=$2,error_code=$3,finished_at=clock_timestamp(),owner=NULL,lease_until=NULL WHERE id=$1::uuid`, l.Job.ID, state, code); err != nil {
		return err
	}
	if err = trimJobs(ctx, tx, current.Policy.HistoryLimit); err != nil {
		return err
	}
	return storageError(tx.Commit(ctx))
}

// cancelNFOExportJob is CancelJob for an export job. A job without a child
// ends at once like any queued job. A job with a child keeps its place in the
// queue, because the child's outcome still has to be counted, and asks the
// child to stop; a worker finishes it as cancelled once the child is terminal.
func cancelNFOExportJob(ctx context.Context, tx pgx.Tx, id string) (domain.Job, error) {
	j, err := scanJob(tx.QueryRow(ctx, `UPDATE jobs SET cancel_requested=true,state=CASE WHEN state='queued' AND NOT EXISTS(SELECT 1 FROM nfo_export_job_state e WHERE e.job_id=jobs.id AND e.child_job_id IS NOT NULL) THEN 'cancelled' ELSE state END,
 finished_at=CASE WHEN state='queued' AND NOT EXISTS(SELECT 1 FROM nfo_export_job_state e WHERE e.job_id=jobs.id AND e.child_job_id IS NOT NULL) THEN clock_timestamp() ELSE finished_at END WHERE id=$1::uuid RETURNING `+jobColumns, id))
	if err != nil {
		return j, err
	}
	var child *string
	if err = tx.QueryRow(ctx, `SELECT (SELECT child_job_id::text FROM nfo_export_job_state WHERE job_id=$1::uuid)`, id).Scan(&child); err != nil {
		return j, storageError(err)
	}
	if child != nil {
		err = requestNFOExportChildCancel(ctx, tx, *child)
	}
	return j, err
}
