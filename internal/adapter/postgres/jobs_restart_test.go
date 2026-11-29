package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/adapter/scan"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/jobs"
)

// smallestDatabaseBound is the per-call database bound of a worker started
// with JELEE_JOB_DATABASE_TIMEOUT_SECONDS=1, the smallest value the
// configuration accepts; jobs.DefaultOptions holds the default.
const smallestDatabaseBound = time.Second

// restartRoundDelay is how much longer slowRestartRounds makes every restart
// transaction; a handful of such transactions add up to more than
// smallestDatabaseBound.
const restartRoundDelay = 200 * time.Millisecond

// slowRestartRounds makes every DELETE statement on job_inventory take
// restartRoundDelay longer. Every directory restart transaction runs one,
// so this stands in, deterministically, for a host where each restart
// transaction is slow. The trigger lives in the test's own schema.
func slowRestartRounds(t *testing.T, f jobFixture) {
	t.Helper()
	if _, err := f.s.Pool.Exec(f.ctx, fmt.Sprintf(`CREATE FUNCTION slow_restart_round() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(%.3f); RETURN NULL; END $$; CREATE TRIGGER slow_restart_round AFTER DELETE ON job_inventory FOR EACH STATEMENT EXECUTE FUNCTION slow_restart_round()`, restartRoundDelay.Seconds())); err != nil {
		t.Fatal("slow down restart rounds", err)
	}
}

// restartableRows counts the earlier observation that restarting a
// directory of job removes: inventory rows, unvisited child directories and
// ignore exclusions.
func restartableRows(t *testing.T, f jobFixture, job string) int64 {
	t.Helper()
	var n int64
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM job_inventory WHERE job_id=$1::uuid)+(SELECT count(*) FROM job_directories WHERE job_id=$1::uuid AND parent_path IS NOT NULL AND NOT done)+(SELECT count(*) FROM job_ignore_exclusions WHERE job_id=$1::uuid)+(SELECT count(*) FROM job_ignore_family_exclusions WHERE job_id=$1::uuid)`, job).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// restartDirectory asks for the next directory, as a worker does, until the
// restart of an interrupted one has removed all of its earlier observation.
// Every call gets the worker's per-call database bound. A call hands out the
// directory or commits part of the restart and reports
// domain.ErrScanRestartPending; the worker fails the scan with
// scan_unavailable on any other error.
func restartDirectory(t *testing.T, f jobFixture, bound time.Duration, next func(context.Context, domain.JobLease) (domain.ScanDirectory, error), l domain.JobLease) (domain.ScanDirectory, int) {
	t.Helper()
	left := restartableRows(t, f, l.Job.ID)
	for calls := 1; calls <= 64; calls++ {
		ctx, cancel := context.WithTimeout(f.ctx, bound)
		d, err := next(ctx, l)
		cancel()
		before := left
		left = restartableRows(t, f, l.Job.ID)
		if err == nil {
			return d, calls
		}
		if !errors.Is(err, domain.ErrScanRestartPending) {
			t.Fatalf("restart call %d returned %v after it removed %d rows: the worker fails the scan with scan_unavailable", calls, err, before-left)
		}
		if left >= before {
			t.Fatalf("pending restart call %d removed nothing (%d rows left)", calls, left)
		}
	}
	t.Fatal("the restart never finished")
	return domain.ScanDirectory{}, 0
}

// bulkExclusions adds count excluded files below the root directory to an
// ignore scan's exclusion table (job_ignore_exclusions, or
// job_ignore_family_exclusions for a family scan) and to its counter.
func bulkExclusions(t *testing.T, f jobFixture, table, job, root string, count int) {
	t.Helper()
	columns, values := "", ""
	if table == "job_ignore_family_exclusions" {
		columns, values = "family,reason,", "'"+domain.IgnoreFamilyCustom+"','"+domain.IgnoreReasonRule+"',"
	}
	if _, err := f.s.Pool.Exec(f.ctx, `INSERT INTO `+table+`(job_id,root_id,parent_path,path,kind,`+columns+`rule_directory,rule_line,matched_path) SELECT $1::uuid,$2::uuid,'.','bulk-'||lpad(n::text,6,'0')||'.mkv','video',`+values+`'.',1,'bulk-'||lpad(n::text,6,'0')||'.mkv' FROM generate_series(1,$3::int) n`, job, root, count); err != nil {
		t.Fatal("seed bulk exclusions", err)
	}
	if _, err := f.s.Pool.Exec(f.ctx, `UPDATE job_ignore_scan_state SET excluded_files=excluded_files+$2 WHERE job_id=$1::uuid`, job, count); err != nil {
		t.Fatal(err)
	}
}

// interruptedInventory submits a scan, observes rows files below its root
// directory and pauses it there, as a closing work window does.
func interruptedInventory(t *testing.T, f jobFixture, key string, rows int) (domain.Job, domain.ScanDirectory) {
	t.Helper()
	job := f.submit(t, key)
	l := f.claim(t, "interrupted-worker")
	d := f.directory(t, l)
	bulkInventory(t, f, job.ID, rows)
	if _, err := f.s.Pool.Exec(f.ctx, `UPDATE jobs SET files=$2::bigint,bytes=$2::bigint*7 WHERE id=$1::uuid`, job.ID, rows); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PauseJob(f.ctx, l); err != nil {
		t.Fatal(err)
	}
	return job, d
}

// TestScanDirectoryRestartLargeObservation resumes a scan whose interrupted
// root directory had observed 100000 files (P0-5): each directory request
// removes one batch of 20000 rows within the worker's default database
// bound, so the restart takes five pending calls and the claim instead of
// one call that fails the whole scan with scan_unavailable.
func TestScanDirectoryRestartLargeObservation(t *testing.T) {
	for _, mode := range []string{"sequential", "concurrent"} {
		t.Run(mode, func(t *testing.T) {
			f := newJobFixtureWithin(t, 3*time.Minute)
			f.policy.MaxEntries = 200000
			job, d := interruptedInventory(t, f, "large-restart", 100000)
			resumed := f.claim(t, "restart-worker")
			next := f.s.NextScanDirectory
			if mode == "concurrent" {
				next = f.s.ClaimScanDirectory
			}
			restarted, calls := restartDirectory(t, f, jobs.DefaultOptions().DBOperationTimeout, next, resumed)
			if restarted.RootID != d.RootID || restarted.Path != d.Path {
				t.Fatalf("restart chose %+v, want %+v", restarted, d)
			}
			if calls != 100000/scanRestartRows+1 {
				t.Fatalf("the restart took %d calls, want %d batches of %d rows and the claim", calls, 100000/scanRestartRows, scanRestartRows)
			}
			var rows int
			if err := f.s.Pool.QueryRow(f.ctx, `SELECT count(*) FROM job_inventory WHERE job_id=$1::uuid`, job.ID).Scan(&rows); err != nil || rows != 0 {
				t.Fatal("the restart kept earlier observations", rows, err)
			}
			if got := f.get(t, job.ID); got.Files != 0 || got.Bytes != 0 {
				t.Fatalf("restart counters files=%d bytes=%d", got.Files, got.Bytes)
			}
			if err := f.s.SaveScanBatch(f.ctx, resumed, restarted, domain.ScanBatch{Entries: []domain.InventoryEntry{scanEntry(restarted, "one.mkv", 7)}, Done: true}); err != nil {
				t.Fatal(err)
			}
			if err := f.s.FinishJob(f.ctx, resumed, domain.JobSucceeded, ""); err != nil {
				t.Fatal(err)
			}
			if got := f.get(t, job.ID); got.State != domain.JobSucceeded || got.Files != 1 || got.Bytes != 7 {
				t.Fatalf("resumed scan %+v", got)
			}
		})
	}
}

// TestScanDirectoryRestartCallsFitTheSmallestDatabaseBound restarts
// interrupted directories on a host where every restart transaction takes
// restartRoundDelay, asked as a worker with the smallest database bound asks
// (P0-5). Seven restart transactions take longer than the bound, but each
// call runs only one: it returns pending with its progress committed, or the
// directory, and never an error that would fail the scan.
func TestScanDirectoryRestartCallsFitTheSmallestDatabaseBound(t *testing.T) {
	// Six batches of 50 rows, then the claim.
	const rows, batch = 300, 50
	for _, mode := range []string{"sequential", "concurrent"} {
		t.Run(mode, func(t *testing.T) {
			f := newJobFixture(t)
			job, d := interruptedInventory(t, f, "slow-restart", rows)
			resumed := f.claim(t, "restart-worker")
			next := f.s.NextScanDirectory
			if mode == "concurrent" {
				next = f.s.ClaimScanDirectory
			}
			f.s.restartRows = batch
			slowRestartRounds(t, f)
			restarted, calls := restartDirectory(t, f, smallestDatabaseBound, next, resumed)
			if restarted.RootID != d.RootID || restarted.Path != d.Path || calls != rows/batch+1 {
				t.Fatalf("restart chose %+v after %d calls, want %+v after %d", restarted, calls, d, rows/batch+1)
			}
			if got := readRestartCounts(t, f, job.ID); got != (restartCounts{directoryTotal: 1}) {
				t.Fatalf("after the restart %+v", got)
			}
		})
	}
	type ignoreNext = func(context.Context, domain.JobLease) (domain.ScanDirectory, error)
	ignore := []struct {
		name, table string
		// observe saves one batch of an ignore scan: one inventory row and
		// the batch's exclusions, whose number it returns with the next call.
		observe func(*testing.T) (jobFixture, domain.JobLease, domain.ScanDirectory, int, ignoreNext)
	}{
		{"ignore", "job_ignore_exclusions", func(t *testing.T) (jobFixture, domain.JobLease, domain.ScanDirectory, int, ignoreNext) {
			f, l, d, b := ignoreScanFixture(t)
			if err := f.s.SaveIgnoreScanBatch(f.ctx, l, d, b); err != nil {
				t.Fatal(err)
			}
			return f, l, d, len(b.Excluded), f.s.NextIgnoreScanDirectory
		}},
		{"family", "job_ignore_family_exclusions", func(t *testing.T) (jobFixture, domain.JobLease, domain.ScanDirectory, int, ignoreNext) {
			f, l, d, b := familyScanFixture(t)
			if err := f.s.SaveFamilyIgnoreScanBatch(f.ctx, l, d, b); err != nil {
				t.Fatal(err)
			}
			return f, l, d, len(b.Excluded), f.s.NextFamilyIgnoreScanDirectory
		}},
	}
	for _, c := range ignore {
		t.Run(c.name, func(t *testing.T) {
			// The inventory row and enough exclusions for the same six batches.
			f, l, d, excluded, next := c.observe(t)
			bulkExclusions(t, f, c.table, l.Job.ID, d.RootID, rows-1-excluded)
			requireExclusionCounters(t, f, l.Job.ID, c.table, rows-1)
			f.s.restartRows = batch
			slowRestartRounds(t, f)
			restarted, calls := restartDirectory(t, f, smallestDatabaseBound, next, l)
			if restarted.RootID != d.RootID || restarted.Path != d.Path || calls != rows/batch+1 {
				t.Fatalf("restart chose %+v after %d calls, want %+v after %d", restarted, calls, d, rows/batch+1)
			}
			requireExclusionCounters(t, f, l.Job.ID, c.table, 0)
			if got := readRestartCounts(t, f, l.Job.ID); got.inventory != 0 || got.files != 0 || got.bytes != 0 {
				t.Fatalf("inventory after the restart %+v", got)
			}
		})
	}
}

// TestResumedScanRestartSucceedsUnderTheSmallestDatabaseBound runs the
// production runner with the smallest database bound on a scan whose root
// directory was interrupted after it had observed many files, on a host
// where every restart transaction takes restartRoundDelay (P0-5). The worker
// asks again after every pending call and the resumed scan succeeds, with
// sequential and with concurrent directory scanning, instead of failing
// with scan_unavailable.
func TestResumedScanRestartSucceedsUnderTheSmallestDatabaseBound(t *testing.T) {
	for _, concurrency := range []int{1, 2} {
		t.Run(fmt.Sprintf("scan_concurrency_%d", concurrency), func(t *testing.T) {
			f := newJobFixture(t)
			job, _ := interruptedInventory(t, f, "resumed-restart", 300)
			f.s.restartRows = 50
			slowRestartRounds(t, f)
			opts := jobs.DefaultOptions()
			opts.Workers, opts.PollInterval, opts.ScanConcurrency, opts.DBOperationTimeout = 1, 100*time.Millisecond, concurrency, smallestDatabaseBound
			runner, err := jobs.New(f.s, scan.New(), opts, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			if err = runner.Start(f.ctx); err != nil {
				t.Fatal(err)
			}
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := runner.Stop(ctx); err != nil {
					t.Error(err)
				}
			}()
			if state, code := waitTerminalJob(t, f, job.ID); state != domain.JobSucceeded {
				t.Fatalf("the resumed scan ended %s/%s", state, code)
			}
			// The library root is empty: nothing of the earlier observation is left.
			if got := readRestartCounts(t, f, job.ID); got != (restartCounts{directoryTotal: 1}) {
				t.Fatalf("after the resumed scan %+v", got)
			}
		})
	}
}

// restartCounts reads what is left of a restarted directory: its inventory
// rows, unvisited child directories and exclusions, and the job's counters.
type restartCounts struct {
	inventory, children, files, bytes, directoryTotal int64
}

func readRestartCounts(t *testing.T, f jobFixture, job string) restartCounts {
	t.Helper()
	var c restartCounts
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM job_inventory WHERE job_id=$1::uuid),(SELECT count(*) FROM job_directories WHERE job_id=$1::uuid AND parent_path IS NOT NULL AND NOT done),files,bytes,directory_total FROM jobs WHERE id=$1::uuid`, job).Scan(&c.inventory, &c.children, &c.files, &c.bytes, &c.directoryTotal); err != nil {
		t.Fatal(err)
	}
	return c
}

// requireExclusionCounters checks the scan's exclusion counters against the
// exclusion rows left in table.
func requireExclusionCounters(t *testing.T, f jobFixture, job, table string, want int64) {
	t.Helper()
	var rows, files, dirs, counted int64
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT count(*),count(*) FILTER(WHERE kind<>'directory'),(SELECT excluded_files FROM job_ignore_scan_state WHERE job_id=$1::uuid),(SELECT excluded_directories FROM job_ignore_scan_state WHERE job_id=$1::uuid) FROM `+table+` WHERE job_id=$1::uuid`, job).Scan(&rows, &counted, &files, &dirs); err != nil {
		t.Fatal(err)
	}
	if rows != want || files != counted || dirs != rows-counted {
		t.Fatalf("%s rows=%d want %d, counters files=%d dirs=%d for %d files", table, rows, want, files, dirs, counted)
	}
}

// requirePendingRestart makes one directory request that must commit part
// of the restart and report domain.ErrScanRestartPending.
func requirePendingRestart(t *testing.T, f jobFixture, call int, next func(context.Context, domain.JobLease) (domain.ScanDirectory, error), l domain.JobLease) {
	t.Helper()
	if d, err := next(f.ctx, l); !errors.Is(err, domain.ErrScanRestartPending) {
		t.Fatalf("restart call %d returned %+v, %v; want a pending restart", call, d, err)
	}
}

// TestScanDirectoryRestartBatchesCommitProgress restarts directories with a
// small row budget (P0-5): every call removes one batch and commits it, the
// job and exclusion counters follow the rows really removed, and the next
// call goes on from there until the directory is claimed.
func TestScanDirectoryRestartBatchesCommitProgress(t *testing.T) {
	t.Run("inventory_and_children", func(t *testing.T) {
		f := newJobFixtureWithin(t, 3*time.Minute)
		job := f.submit(t, "batched-restart")
		l := f.claim(t, "restart-worker")
		f.directory(t, l)
		bulkInventory(t, f, job.ID, 5000)
		// Children the interrupted scan found but never visited.
		if _, err := f.s.Pool.Exec(f.ctx, `INSERT INTO job_directories(job_id,root_id,path,parent_path) SELECT $1::uuid,$2::uuid,'child-'||lpad(n::text,3,'0'),'.' FROM generate_series(1,300) n`, job.ID, f.registration.RootID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.Pool.Exec(f.ctx, `UPDATE jobs SET files=5000,bytes=35000,directory_total=directory_total+300 WHERE id=$1::uuid`, job.ID); err != nil {
			t.Fatal(err)
		}
		before := readRestartCounts(t, f, job.ID)
		if before != (restartCounts{inventory: 5000, children: 300, files: 5000, bytes: 35000, directoryTotal: 301}) {
			t.Fatalf("fixture %+v", before)
		}
		if err := f.s.PauseJob(f.ctx, l); err != nil {
			t.Fatal(err)
		}
		resumed := f.claim(t, "restart-worker")
		f.s.restartRows = 500
		// One batch of 500 inventory rows per call.
		requirePendingRestart(t, f, 1, f.s.NextScanDirectory, resumed)
		if got := readRestartCounts(t, f, job.ID); got != (restartCounts{inventory: 4500, children: 300, files: 4500, bytes: 31500, directoryTotal: 301}) {
			t.Fatalf("after the first call %+v", got)
		}
		for call := 2; call <= 10; call++ {
			requirePendingRestart(t, f, call, f.s.NextScanDirectory, resumed)
		}
		if got := readRestartCounts(t, f, job.ID); got != (restartCounts{children: 300, directoryTotal: 301}) {
			t.Fatalf("after the inventory batches %+v", got)
		}
		// The eleventh call removes the children and claims the directory.
		d, err := f.s.NextScanDirectory(f.ctx, resumed)
		if err != nil || d.Path != "." {
			t.Fatal("eleventh restart call", d, err)
		}
		if got := readRestartCounts(t, f, job.ID); got != (restartCounts{directoryTotal: 1}) {
			t.Fatalf("after the restart %+v", got)
		}
		if err = f.s.SaveScanBatch(f.ctx, resumed, d, domain.ScanBatch{Entries: []domain.InventoryEntry{scanEntry(d, "one.mkv", 7)}, Done: true}); err != nil {
			t.Fatal(err)
		}
		if err = f.s.FinishJob(f.ctx, resumed, domain.JobSucceeded, ""); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("ignore_exclusions", func(t *testing.T) {
		f, l, d, b := ignoreScanFixture(t)
		if err := f.s.SaveIgnoreScanBatch(f.ctx, l, d, b); err != nil {
			t.Fatal(err)
		}
		bulkExclusions(t, f, "job_ignore_exclusions", l.Job.ID, d.RootID, 1200)
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_exclusions", 1202)
		f.s.restartRows = 100
		// The first batch: the inventory row, then 99 exclusions.
		requirePendingRestart(t, f, 1, f.s.NextIgnoreScanDirectory, l)
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_exclusions", 1103)
		if got := readRestartCounts(t, f, l.Job.ID); got.inventory != 0 || got.files != 0 || got.bytes != 0 {
			t.Fatalf("inventory after the first call %+v", got)
		}
		requirePendingRestart(t, f, 2, f.s.NextIgnoreScanDirectory, l)
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_exclusions", 1003)
		// Ten more batches of 100, then the last 3 rows and the claim.
		restarted, calls := restartDirectory(t, f, jobs.DefaultOptions().DBOperationTimeout, f.s.NextIgnoreScanDirectory, l)
		if restarted.RootID != d.RootID || restarted.Path != d.Path || calls != 11 {
			t.Fatal("ignore restart", restarted, calls)
		}
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_exclusions", 0)
		if err := f.s.SaveIgnoreScanBatch(f.ctx, l, restarted, b); err != nil {
			t.Fatal("rescan after the restart", err)
		}
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_exclusions", 2)
	})
	t.Run("family_exclusions", func(t *testing.T) {
		f, l, d, b := familyScanFixture(t)
		if err := f.s.SaveFamilyIgnoreScanBatch(f.ctx, l, d, b); err != nil {
			t.Fatal(err)
		}
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_family_exclusions", 3)
		// One row per call: the inventory row, then one exclusion at a time.
		f.s.restartRows = 1
		requirePendingRestart(t, f, 1, f.s.NextFamilyIgnoreScanDirectory, l)
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_family_exclusions", 3)
		if got := readRestartCounts(t, f, l.Job.ID); got.inventory != 0 || got.files != 0 || got.bytes != 0 {
			t.Fatalf("family inventory after the first call %+v", got)
		}
		requirePendingRestart(t, f, 2, f.s.NextFamilyIgnoreScanDirectory, l)
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_family_exclusions", 2)
		// Two more exclusions, then the claim.
		restarted, calls := restartDirectory(t, f, jobs.DefaultOptions().DBOperationTimeout, f.s.NextFamilyIgnoreScanDirectory, l)
		if restarted.RootID != d.RootID || restarted.Path != d.Path || calls != 3 {
			t.Fatal("family restart", restarted, calls)
		}
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_family_exclusions", 0)
		if err := f.s.SaveFamilyIgnoreScanBatch(f.ctx, l, restarted, b); err != nil {
			t.Fatal("rescan after the restart", err)
		}
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_family_exclusions", 3)
	})
}
