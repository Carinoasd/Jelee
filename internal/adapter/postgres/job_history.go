package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/jackc/pgx/v5"
)

var _ app.JobHistoryTrimRepository = (*Store)(nil)

const (
	// jobHistoryQueueTries and jobHistoryQueueWait bound how long one trim
	// waits for the queue lock while it already holds the job row.
	jobHistoryQueueTries = 10
	jobHistoryQueueWait  = 20 * time.Millisecond
	// jobHistoryDeleteTimeout bounds one job's cascade; policy caps a job at
	// 500000 inventory rows and 100000 directories (about 3 s measured).
	jobHistoryDeleteTimeout = "60s"
	// jobHistorySkipMax bounds the jobs one trim call is told to leave.
	jobHistorySkipMax = 64
)

// sweepJobProbeLeases is the bounded upkeep that history trimming used to do
// in every transaction that submits, ends or reclaims a job: it releases the
// probe leases of jobs that no longer hold a live lease. History itself is
// trimmed by the job_history_trim background job (TrimOldestTerminalJob).
func sweepJobProbeLeases(ctx context.Context, tx pgx.Tx) error {
	_, err := releaseExpiredProbeLeases(ctx, tx, domain.ProbeSweepMax)
	return err
}

// jobHistoryGuards returns the conditions over the alias jobs that keep a
// terminal job in history whatever its age (rank), and the conditions over
// the alias j that only postpone its deletion (restrict): references that
// would make the delete fail. Historical migration fixtures run older clean
// schemas; a current or dirty schema never falls back when a table is
// missing, so a dropped table fails the trim closed.
func jobHistoryGuards(ctx context.Context, tx pgx.Tx) (rank, restrict string, err error) {
	var version int
	var dirty bool
	if err = tx.QueryRow(ctx, `SELECT version,dirty FROM schema_migrations`).Scan(&version, &dirty); err != nil {
		return "", "", storageError(err)
	}
	// An active import still reads its source scan.
	rank = ` AND NOT EXISTS(SELECT 1 FROM catalog_import_requests r JOIN jobs active ON active.id=r.job_id WHERE r.source_job_id=jobs.id AND active.state IN ('queued','running'))`
	// An NFO write with a commit journal settles its files from it.
	if version >= 49 || dirty {
		rank += ` AND NOT EXISTS(SELECT 1 FROM nfo_write_commit_journal c WHERE c.job_id=jobs.id)`
	}
	// An active catalog synchronisation still reads its accepted source scan.
	var syncRequests bool
	if err = tx.QueryRow(ctx, `SELECT to_regclass('catalog_sync_requests') IS NOT NULL`).Scan(&syncRequests); err != nil {
		return "", "", storageError(err)
	}
	if syncRequests {
		rank += ` AND NOT EXISTS(SELECT 1 FROM catalog_sync_requests r JOIN jobs active ON active.id=r.job_id WHERE r.source_job_id=jobs.id AND active.state IN ('queued','running'))`
	}
	// An export job whose child write job is still active stays: deleting it
	// would clear the child's pointer, which the active-job index reads.
	if version >= 93 || dirty {
		rank += ` AND NOT EXISTS(SELECT 1 FROM jobs child WHERE child.export_job_id=jobs.id AND child.state IN ('queued','running'))`
	}
	// Rows that restrict the job's deletion wait until they are released.
	restrict = ` AND NOT EXISTS(SELECT 1 FROM probe_cache p WHERE p.lease_job_id=j.id)`
	if version >= 57 || dirty {
		restrict += ` AND NOT EXISTS(SELECT 1 FROM nfo_write_commit_recovery_leases x WHERE x.job_id=j.id)`
	}
	if version >= 59 || dirty {
		restrict += ` AND NOT EXISTS(SELECT 1 FROM nfo_write_commit_resolutions x WHERE x.job_id=j.id)`
	}
	return rank, restrict, nil
}

// jobHistoryCandidateSQL selects the oldest terminal job beyond the newest $1
// ($1 = 0: any terminal job), except the ids in $2 and, when $3 is set, only
// that job. Jobs the rank conditions keep do not count towards the limit.
func jobHistoryCandidateSQL(rank, restrict string) string {
	return `SELECT j.id::text FROM (SELECT id,row_number() OVER (ORDER BY finished_at DESC,id DESC) AS position FROM jobs WHERE state IN ('succeeded','failed','cancelled')` + rank +
		`) ranked JOIN jobs j ON j.id=ranked.id WHERE ranked.position>$1 AND j.id<>ALL($2::uuid[]) AND ($3::uuid IS NULL OR j.id=$3::uuid)` + restrict +
		` ORDER BY j.finished_at,j.id LIMIT 1`
}

// TrimOldestTerminalJob deletes the oldest terminal job beyond the newest
// limit that no active work still needs, with everything that cascades from
// it, in a transaction of its own. It returns the deleted job's id, "" when
// no job is beyond the limit (or every candidate is busy), and
// domain.ErrResourceBusy when the queue stayed busy. An error with an id
// means that job's deletion failed and was rolled back.
func (s *Store) TrimOldestTerminalJob(ctx context.Context, limit int, skip []string) (string, error) {
	if ctx == nil || limit < 1 || limit > 100 || len(skip) > jobHistorySkipMax {
		return "", domain.ErrInvalid
	}
	for _, id := range skip {
		if !domain.ValidID(id) {
			return "", domain.ErrInvalid
		}
	}
	if skip == nil {
		skip = []string{}
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return "", storageError(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL lock_timeout='1500ms'; SET LOCAL statement_timeout='2000ms'`); err != nil {
		return "", storageError(err)
	}
	rank, restrict, err := jobHistoryGuards(ctx, tx)
	if err != nil {
		return "", err
	}
	query := jobHistoryCandidateSQL(rank, restrict)
	// 1. Choose optimistically and lock the job row. SKIP LOCKED leaves rows
	//    other work (or another trim) holds. A new reference to this job (an
	//    import or acceptance naming it as source) needs a key share lock on
	//    the row, so it waits until the job is gone and then fails its key.
	var id string
	if err = tx.QueryRow(ctx, query+` FOR UPDATE OF j SKIP LOCKED`, limit, skip, nil).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", storageError(err)
	}
	// 2. Confirm under the queue lock: references are created under it, so
	//    none can be in flight while it is held.
	ok, err := confirmJobHistoryCandidate(ctx, tx, query, limit, skip, id)
	if err != nil || !ok {
		return "", err
	}
	if s.trimConfirmed != nil {
		s.trimConfirmed(ctx, tx)
	}
	// 3. Delete outside the queue lock; only this job's rows are locked.
	if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='`+jobHistoryDeleteTimeout+`'`); err != nil {
		return id, storageError(err)
	}
	if _, err = tx.Exec(ctx, `DELETE FROM jobs WHERE id=$1::uuid`, id); err != nil {
		return id, storageError(err)
	}
	if err = tx.Commit(ctx); err != nil {
		return id, storageError(err)
	}
	return id, nil
}

// confirmJobHistoryCandidate checks that id is still a candidate while it
// holds the queue lock. It takes the lock without waiting (the row is
// already ours; waiting could deadlock with a queue transaction that waits
// for this row) inside a savepoint, and releases it by rolling the
// savepoint back; the row lock taken before stays.
func confirmJobHistoryCandidate(ctx context.Context, tx pgx.Tx, query string, limit int, skip []string, id string) (bool, error) {
	for try := 0; try < jobHistoryQueueTries; try++ {
		if try > 0 {
			timer := time.NewTimer(jobHistoryQueueWait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false, storageError(ctx.Err())
			case <-timer.C:
			}
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			return false, storageError(err)
		}
		var locked bool
		if err = sp.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext(current_schema()),17481204)`).Scan(&locked); err != nil {
			_ = sp.Rollback(ctx)
			return false, storageError(err)
		}
		if !locked {
			if err = sp.Rollback(ctx); err != nil {
				return false, storageError(err)
			}
			continue
		}
		var still string
		err = sp.QueryRow(ctx, query, limit, skip, id).Scan(&still)
		// Rolling the savepoint back releases the queue lock.
		if rollback := sp.Rollback(ctx); rollback != nil {
			return false, storageError(rollback)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			// Referenced, or no longer beyond the limit, meanwhile.
			return false, nil
		}
		return err == nil, storageError(err)
	}
	return false, domain.ErrResourceBusy
}
