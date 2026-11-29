package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/jackc/pgx/v5"
)

// queueCallBound is far below the 2 s job transaction bound: a queue call
// that deletes history pays for every row of the jobs it removes.
const queueCallBound = time.Second

// trimHistory runs the history trim to completion, as the job_history_trim
// background job would, and returns how many jobs it deleted.
func (f jobFixture) trimHistory(t *testing.T) int {
	t.Helper()
	n := 0
	for {
		id, err := f.s.TrimOldestTerminalJob(f.ctx, f.policy.HistoryLimit, nil)
		if err != nil {
			t.Fatal("trim job history", id, err)
		}
		if id == "" {
			return n
		}
		n++
	}
}

// terminalJobs counts the jobs in history.
func terminalJobs(t *testing.T, f jobFixture) int {
	t.Helper()
	var n int
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT count(*) FROM jobs WHERE state IN ('succeeded','failed','cancelled')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// timedQueueCall runs one queue operation, which must succeed within
// queueCallBound.
func timedQueueCall(t *testing.T, what string, call func() error) {
	t.Helper()
	start := time.Now()
	err := call()
	if elapsed := time.Since(start); err != nil || elapsed >= queueCallBound {
		t.Fatalf("%s: %v after %s", what, err, elapsed)
	}
}

// TestJobHistoryLargeTrimLeavesQueueUsable lets a finished scan with 100000
// inventory rows leave the history window (P0-5): submitting, claiming,
// finishing and cancelling other jobs stay fast and keep working, because
// they no longer delete history.
func TestJobHistoryLargeTrimLeavesQueueUsable(t *testing.T) {
	f := newJobFixtureWithin(t, 3*time.Minute)
	f.policy.HistoryLimit = 1
	f.policy.MaxEntries = 200000
	large := f.complete(t, "large-history", []string{"one.mkv"}, 0)
	bulkInventory(t, f, large.ID, 100000)
	// Another library's scan runs to the end and pushes the large one out
	// of the window.
	other, err := f.s.RegisterLibrary(f.ctx, "other-library", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var job domain.Job
	timedQueueCall(t, "submit", func() error {
		var e error
		job, _, e = f.s.SubmitJob(f.ctx, f.a, other.Library.ID, "after-large", domain.JobPriorityManual, f.policy)
		return e
	})
	var l domain.JobLease
	timedQueueCall(t, "claim", func() error {
		var e error
		l, e = f.s.ClaimJob(f.ctx, "history-worker", false, time.Minute)
		return e
	})
	if l.Job.ID != job.ID {
		t.Fatal("claimed another job", l.Job.ID)
	}
	var d domain.ScanDirectory
	timedQueueCall(t, "next directory", func() error {
		var e error
		d, e = f.s.NextScanDirectory(f.ctx, l)
		return e
	})
	timedQueueCall(t, "save", func() error {
		return f.s.SaveScanBatch(f.ctx, l, d, domain.ScanBatch{Entries: []domain.InventoryEntry{scanEntry(d, "two.mkv", 7)}, Done: true})
	})
	timedQueueCall(t, "finish", func() error { return f.s.FinishJob(f.ctx, l, domain.JobSucceeded, "") })
	// The first library scans again and ends as failed.
	timedQueueCall(t, "submit again", func() error {
		var e error
		job, _, e = f.s.SubmitJob(f.ctx, f.a, f.registration.Library.ID, "after-large-again", domain.JobPriorityManual, f.policy)
		return e
	})
	timedQueueCall(t, "claim again", func() error {
		var e error
		l, e = f.s.ClaimJob(f.ctx, "history-worker", false, time.Minute)
		return e
	})
	timedQueueCall(t, "fail", func() error { return f.s.FinishJob(f.ctx, l, domain.JobFailed, "scan_io") })
	// A queued job is cancelled before it runs.
	third, err := f.s.RegisterLibrary(f.ctx, "third-library", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	queued, _, err := f.s.SubmitJob(f.ctx, f.a, third.Library.ID, "cancel-after-large", domain.JobPriorityManual, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	timedQueueCall(t, "cancel", func() error {
		j, e := f.s.CancelJob(f.ctx, f.a, queued.ID)
		if e == nil && j.State != domain.JobCancelled {
			t.Fatal("queued job not cancelled", j.State)
		}
		return e
	})
	if _, err = f.s.GetJob(f.ctx, f.a, large.ID); err != nil {
		t.Fatal("a queue transaction deleted history", err)
	}
	// The background trim removes the large job, oldest first, in a
	// transaction of its own.
	start := time.Now()
	if n := f.trimHistory(t); n != 3 {
		t.Fatal("trimmed jobs", n)
	}
	if elapsed := time.Since(start); elapsed >= 30*time.Second {
		t.Fatal("history trim took", elapsed)
	}
	t.Logf("history trim of a job with 100001 inventory rows: %s", time.Since(start))
	if _, err = f.s.GetJob(f.ctx, f.a, large.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("the large job stayed in history", err)
	}
	var rows int
	if err = f.s.Pool.QueryRow(f.ctx, `SELECT count(*) FROM job_inventory WHERE job_id=$1::uuid`, large.ID).Scan(&rows); err != nil || rows != 0 {
		t.Fatal("the large job's inventory stayed", rows, err)
	}
	if n := terminalJobs(t, f); n != 1 {
		t.Fatal("history beyond its limit", n)
	}
	if _, err = f.s.GetJob(f.ctx, f.a, queued.ID); err != nil {
		t.Fatal("the newest terminal job left history", err)
	}
}

// cancelledJob submits a scan of library and cancels it before it runs, so
// it ends after every job that ended before.
func cancelledJob(t *testing.T, f jobFixture, library, key string) domain.Job {
	t.Helper()
	j, _, err := f.s.SubmitJob(f.ctx, f.a, library, key, domain.JobPriorityManual, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	if j, err = f.s.CancelJob(f.ctx, f.a, j.ID); err != nil || j.State != domain.JobCancelled {
		t.Fatal("cancel", key, j.State, err)
	}
	return j
}

// newLibrary registers another library of the fixture.
func newLibrary(t *testing.T, f jobFixture, name string) string {
	t.Helper()
	r, err := f.s.RegisterLibrary(f.ctx, name, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return r.Library.ID
}

// requireTrim expects one TrimOldestTerminalJob call to delete want ("" for
// nothing).
func requireTrim(t *testing.T, f jobFixture, limit int, skip []string, want string) {
	t.Helper()
	got, err := f.s.TrimOldestTerminalJob(f.ctx, limit, skip)
	if err != nil || got != want {
		t.Fatalf("trim deleted %q, want %q: %v", got, want, err)
	}
}

func requireJob(t *testing.T, f jobFixture, id string, kept bool) {
	t.Helper()
	_, err := f.s.GetJob(f.ctx, f.a, id)
	if kept && err != nil || !kept && !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("job %s kept=%t: %v", id, kept, err)
	}
}

// TestJobHistoryTrimGuardsAndOrder covers TrimOldestTerminalJob (P0-5): it
// deletes the oldest terminal job beyond the limit first, one per call,
// passes over the jobs active work still reads without counting them
// towards the limit, postpones a job a probe lease still names, leaves the
// skipped jobs, never lets two trims delete the same job, and gives up
// without keeping the job locked while the queue stays busy.
func TestJobHistoryTrimGuardsAndOrder(t *testing.T) {
	t.Run("oldest_first_and_active_sources_kept", func(t *testing.T) {
		f, source, items := catalogImportFixture(t, 1)
		f.policy.HistoryLimit = 2
		// An active import reads its source scan.
		if _, _, err := f.s.SubmitCatalogImport(f.ctx, f.a, source.ID, "import", domain.JobPriorityManual, items, f.policy); err != nil {
			t.Fatal(err)
		}
		// An active catalog synchronisation reads its accepted source scan.
		syncing := f
		syncing.registration.Library.ID = newLibrary(t, f, "syncing")
		names := make([]string, 20)
		for i := range names {
			names[i] = fmt.Sprintf("f%02d.mkv", i)
		}
		old := syncing.complete(t, "baseline", names, 0)
		reviewed := syncing.complete(t, "shrunk", names[:5], 0)
		if _, err := f.s.AcceptInventoryMissing(f.ctx, f.a, reviewed.ID, 15, f.policy); err != nil {
			t.Fatal(err)
		}
		// An export job's child write job is still active.
		exporting := newLibrary(t, f, "exporting")
		nfoExportEnable(t, f, exporting)
		export := submitNFOExport(t, f, exporting, "export")
		if _, err := f.s.Pool.Exec(f.ctx, `UPDATE jobs SET state='cancelled',finished_at=clock_timestamp() WHERE id=$1::uuid`, export.ID); err != nil {
			t.Fatal(err)
		}
		for _, step := range []struct {
			query string
			args  []any
		}{
			{`ALTER TABLE jobs DISABLE TRIGGER verify_nfo_write_job`, nil},
			{`INSERT INTO jobs(library_id,idempotency_key,kind,state,priority,export_job_id,owner,lease_until,started_at,queue_limit,history_limit,max_entries,max_directories,max_attempts,missing_count_limit,missing_percent_limit) VALUES($1::uuid,'child','nfo_write','running','manual',$2::uuid,'w',clock_timestamp()+interval '1 hour',clock_timestamp(),1,1,100,1,1,1,1)`, []any{exporting, export.ID}},
			{`ALTER TABLE jobs ENABLE TRIGGER verify_nfo_write_job`, nil},
		} {
			if _, err := f.s.Pool.Exec(f.ctx, step.query, step.args...); err != nil {
				t.Fatal(err)
			}
		}
		plain := newLibrary(t, f, "plain")
		var newer []domain.Job
		for i := range 4 {
			newer = append(newer, cancelledJob(t, f, plain, fmt.Sprintf("newer-%d", i)))
		}
		// Ranked from the newest: newer-3, newer-2 within the limit; then
		// newer-1, newer-0 and the old baseline beyond it. The three
		// sources are passed over and do not take a place in the window.
		requireTrim(t, f, 2, []string{old.ID}, newer[0].ID)
		requireTrim(t, f, 2, []string{old.ID}, newer[1].ID)
		requireTrim(t, f, 2, []string{old.ID}, "")
		requireTrim(t, f, 2, nil, old.ID)
		requireTrim(t, f, 2, nil, "")
		for _, kept := range []string{source.ID, reviewed.ID, export.ID, newer[2].ID, newer[3].ID} {
			requireJob(t, f, kept, true)
		}
		if n := terminalJobs(t, f); n != 5 {
			t.Fatal("terminal jobs", n)
		}
	})
	t.Run("probe_lease_postpones", func(t *testing.T) {
		pf := newProbeFixture(t)
		l, _ := pf.begin(t, "leased", "one.mkv")
		page, candidates := pf.page(t, l)
		if _, err := pf.s.AcquireProbe(pf.ctx, l, page.Token, candidates[0]); err != nil {
			t.Fatal(err)
		}
		f := pf.jobFixture
		other := newLibrary(t, f, "other")
		first := cancelledJob(t, f, other, "first")
		cancelledJob(t, f, other, "second")
		// The job ends, as the oldest in history, while a probe lease still
		// names it: no queue transaction has swept the lease yet.
		if _, err := pf.s.Pool.Exec(pf.ctx, `UPDATE jobs SET state='failed',error_code='scan_io',owner=NULL,lease_until=NULL,finished_at=(SELECT min(finished_at) FROM jobs)-interval '1 second' WHERE id=$1::uuid`, l.Job.ID); err != nil {
			t.Fatal(err)
		}
		requireTrim(t, f, 1, nil, first.ID)
		requireTrim(t, f, 1, nil, "")
		requireJob(t, f, l.Job.ID, true)
		// A queue transaction releases the lease of a job that ended.
		if _, err := f.s.ClaimJob(f.ctx, "sweep-owner", false, time.Minute); !errors.Is(err, domain.ErrNotFound) {
			t.Fatal(err)
		}
		requireTrim(t, f, 1, nil, l.Job.ID)
	})
	t.Run("concurrent_trims_delete_each_job_once", func(t *testing.T) {
		f := newJobFixture(t)
		other := newLibrary(t, f, "other")
		jobs := map[string]bool{}
		for i := range 10 {
			jobs[cancelledJob(t, f, other, fmt.Sprintf("job-%d", i)).ID] = true
		}
		var mu sync.Mutex
		deleted := map[string]int{}
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					id, err := f.s.TrimOldestTerminalJob(f.ctx, 2, nil)
					if err != nil {
						errs <- err
						return
					}
					if id == "" {
						return
					}
					mu.Lock()
					deleted[id]++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal("concurrent trim", err)
		}
		if len(deleted) != 8 {
			t.Fatal("deleted jobs", len(deleted))
		}
		for id, n := range deleted {
			if n != 1 || !jobs[id] {
				t.Fatal("job deleted twice or unknown", id, n)
			}
		}
		if n := terminalJobs(t, f); n != 2 {
			t.Fatal("terminal jobs", n)
		}
	})
	t.Run("locked_rows_are_skipped", func(t *testing.T) {
		f := newJobFixture(t)
		other := newLibrary(t, f, "other")
		oldest := cancelledJob(t, f, other, "oldest")
		older := cancelledJob(t, f, other, "older")
		cancelledJob(t, f, other, "newest")
		// A reference being created holds a key share lock on the job row
		// (its foreign key check) until it commits.
		holder, err := f.s.Pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(f.ctx)
		if _, err = holder.Exec(f.ctx, `SELECT 1 FROM jobs WHERE id=$1::uuid FOR KEY SHARE`, oldest.ID); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		requireTrim(t, f, 1, nil, older.ID)
		if elapsed := time.Since(start); elapsed >= time.Second {
			t.Fatal("the trim waited for a locked job", elapsed)
		}
		requireTrim(t, f, 1, nil, "")
		if err = holder.Rollback(f.ctx); err != nil {
			t.Fatal(err)
		}
		requireTrim(t, f, 1, nil, oldest.ID)
	})
	t.Run("busy_queue_gives_up_and_unlocks_the_job", func(t *testing.T) {
		f := newJobFixture(t)
		other := newLibrary(t, f, "other")
		oldest := cancelledJob(t, f, other, "oldest")
		cancelledJob(t, f, other, "newest")
		holder, err := f.s.jobTransaction(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(f.ctx)
		if _, err = f.s.TrimOldestTerminalJob(f.ctx, 1, nil); !errors.Is(err, domain.ErrResourceBusy) {
			t.Fatal("trim under a held queue lock", err)
		}
		// The job row is not left locked.
		probe, err := f.s.Pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = probe.Exec(f.ctx, `SELECT 1 FROM jobs WHERE id=$1::uuid FOR UPDATE NOWAIT`, oldest.ID); err != nil {
			t.Fatal("the job stayed locked", err)
		}
		_ = probe.Rollback(f.ctx)
		if err = holder.Rollback(f.ctx); err != nil {
			t.Fatal(err)
		}
		requireTrim(t, f, 1, nil, oldest.ID)
	})
	t.Run("invalid_input", func(t *testing.T) {
		f := newJobFixture(t)
		many := make([]string, 65)
		for i := range many {
			many[i] = f.a.UserID
		}
		for _, call := range []func() (string, error){
			func() (string, error) { return f.s.TrimOldestTerminalJob(f.ctx, 0, nil) },
			func() (string, error) { return f.s.TrimOldestTerminalJob(f.ctx, 101, nil) },
			func() (string, error) { return f.s.TrimOldestTerminalJob(f.ctx, 1, []string{"not-a-job"}) },
			func() (string, error) { return f.s.TrimOldestTerminalJob(f.ctx, 1, many) },
		} {
			if id, err := call(); id != "" || !errors.Is(err, domain.ErrInvalid) {
				t.Fatal("invalid trim accepted", id, err)
			}
		}
	})
}

// TestJobHistoryTrimLeavesNewReferencesConsistent lets an administrator
// accept a reviewed scan's missing files while the trim deletes that scan
// (P0-5). The trim no longer holds the queue lock then, so the acceptance
// proceeds to the scan row, waits for the delete and finds the scan gone; no
// active synchronisation is left without its source.
func TestJobHistoryTrimLeavesNewReferencesConsistent(t *testing.T) {
	f := newJobFixture(t)
	names := make([]string, 20)
	for i := range names {
		names[i] = fmt.Sprintf("f%02d.mkv", i)
	}
	old := f.complete(t, "baseline", names, 0)
	reviewed := f.complete(t, "shrunk", names[:5], 0)
	if !reviewed.ReviewRequired || reviewed.Missing != 15 {
		t.Fatal("reviewed fixture", reviewed)
	}
	cancelledJob(t, f, newLibrary(t, f, "other"), "newer")
	type outcome struct {
		job domain.Job
		err error
	}
	accepted := make(chan outcome, 1)
	var waitedOn string
	f.s.trimConfirmed = func(ctx context.Context, tx pgx.Tx) {
		var trim int
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&trim); err != nil {
			t.Error(err)
			return
		}
		go func() {
			j, err := f.s.AcceptInventoryMissing(ctx, f.a, reviewed.ID, 15, f.policy)
			accepted <- outcome{j, err}
		}()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if len(accepted) > 0 {
				return
			}
			// The acceptance waits for the trim: on the job row, not on
			// the queue lock, which the trim no longer holds.
			if err := f.s.Pool.QueryRow(ctx, `SELECT l.locktype FROM pg_stat_activity a JOIN pg_locks l ON l.pid=a.pid AND NOT l.granted WHERE $1=ANY(pg_blocking_pids(a.pid)) LIMIT 1`, trim).Scan(&waitedOn); err == nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Error("the acceptance neither waited nor finished")
	}
	requireTrim(t, f, 1, []string{old.ID}, reviewed.ID)
	f.s.trimConfirmed = nil
	got := <-accepted
	if !errors.Is(got.err, domain.ErrNotFound) {
		t.Fatal("acceptance of a deleted scan", got.job.ID, got.err)
	}
	if waitedOn == "advisory" || waitedOn == "" {
		t.Fatal("the acceptance waited on", waitedOn)
	}
	var syncs, orphans int
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM jobs WHERE kind='catalog_sync'),(SELECT count(*) FROM catalog_sync_requests WHERE source_job_id IS NULL)`).Scan(&syncs, &orphans); err != nil || syncs != 0 || orphans != 0 {
		t.Fatal("an acceptance survived its source", syncs, orphans, err)
	}
}

// TestJobHistoryTrimOutlastingTheLockWaitRefusesNewReferences lets an
// administrator accept a reviewed scan's missing files while the trim holds
// that scan for longer than the request's 1.5 s lock wait, as the cascade of
// a job with several hundred thousand rows does (P0-5). The acceptance waits
// on the job row, gives up with the retryable storage error (HTTP 503
// not_ready) while the trim still holds it, and leaves nothing behind; once
// the trim has committed, the same request finds the scan gone.
func TestJobHistoryTrimOutlastingTheLockWaitRefusesNewReferences(t *testing.T) {
	f := newJobFixture(t)
	names := make([]string, 20)
	for i := range names {
		names[i] = fmt.Sprintf("f%02d.mkv", i)
	}
	old := f.complete(t, "baseline", names, 0)
	reviewed := f.complete(t, "shrunk", names[:5], 0)
	if !reviewed.ReviewRequired || reviewed.Missing != 15 {
		t.Fatal("reviewed fixture", reviewed)
	}
	cancelledJob(t, f, newLibrary(t, f, "other"), "newer")
	accepted := make(chan error, 1)
	var refused error
	var waitedOn string
	f.s.trimConfirmed = func(ctx context.Context, tx pgx.Tx) {
		var trim int
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&trim); err != nil {
			t.Error(err)
			return
		}
		go func() {
			_, err := f.s.AcceptInventoryMissing(ctx, f.a, reviewed.ID, 15, f.policy)
			accepted <- err
		}()
		// Keep the confirmed job locked, as a long cascade does, until the
		// acceptance stops waiting for it.
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case refused = <-accepted:
				return
			case <-time.After(10 * time.Millisecond):
			}
			if waitedOn == "" {
				_ = f.s.Pool.QueryRow(ctx, `SELECT l.locktype FROM pg_stat_activity a JOIN pg_locks l ON l.pid=a.pid AND NOT l.granted WHERE $1=ANY(pg_blocking_pids(a.pid)) LIMIT 1`, trim).Scan(&waitedOn)
			}
		}
		t.Error("the acceptance waited for the whole trim")
	}
	requireTrim(t, f, 1, []string{old.ID}, reviewed.ID)
	f.s.trimConfirmed = nil
	if !errors.Is(refused, domain.ErrDatabase) {
		t.Fatal("acceptance during a long trim", refused)
	}
	if waitedOn == "advisory" || waitedOn == "" {
		t.Fatal("the acceptance waited on", waitedOn)
	}
	var syncs, orphans, acceptances int
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM jobs WHERE kind='catalog_sync'),(SELECT count(*) FROM catalog_sync_requests WHERE source_job_id IS NULL),(SELECT count(*) FROM inventory_missing_acceptances)`).Scan(&syncs, &orphans, &acceptances); err != nil || syncs != 0 || orphans != 0 || acceptances != 0 {
		t.Fatal("a refused acceptance left work behind", syncs, orphans, acceptances, err)
	}
	if _, err := f.s.AcceptInventoryMissing(f.ctx, f.a, reviewed.ID, 15, f.policy); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("acceptance retried after the trim", err)
	}
}
