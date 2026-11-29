package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

// restartDirectory asks for the next directory until the restart of an
// interrupted one has removed all of its earlier observation. Every call must
// return within the worker's database operation bound.
func restartDirectory(t *testing.T, f jobFixture, next func(context.Context, domain.JobLease) (domain.ScanDirectory, error), l domain.JobLease) (domain.ScanDirectory, int) {
	t.Helper()
	for calls := 1; calls <= 64; calls++ {
		start := time.Now()
		d, err := next(f.ctx, l)
		if elapsed := time.Since(start); elapsed >= 2*time.Second {
			t.Fatalf("restart call %d took %s: %v", calls, elapsed, err)
		}
		if errors.Is(err, domain.ErrScanRestartPending) {
			continue
		}
		if err != nil {
			t.Fatalf("restart call %d: %v", calls, err)
		}
		return d, calls
	}
	t.Fatal("the restart never finished")
	return domain.ScanDirectory{}, 0
}

// TestScanDirectoryRestartLargeObservation resumes a scan whose interrupted
// root directory had observed 100000 files (P0-5): the next directory call
// removes them within the job transaction bound instead of failing the
// whole scan with scan_unavailable.
func TestScanDirectoryRestartLargeObservation(t *testing.T) {
	for _, mode := range []string{"sequential", "concurrent"} {
		t.Run(mode, func(t *testing.T) {
			f := newJobFixtureWithin(t, 3*time.Minute)
			f.policy.MaxEntries = 200000
			job := f.submit(t, "large-restart")
			l := f.claim(t, "restart-worker")
			d := f.directory(t, l)
			bulkInventory(t, f, job.ID, 100000)
			if _, err := f.s.Pool.Exec(f.ctx, `UPDATE jobs SET files=100000,bytes=700000 WHERE id=$1::uuid`, job.ID); err != nil {
				t.Fatal(err)
			}
			// The operating window closes while the directory is unfinished.
			if err := f.s.PauseJob(f.ctx, l); err != nil {
				t.Fatal(err)
			}
			resumed := f.claim(t, "restart-worker")
			next := f.s.NextScanDirectory
			if mode == "concurrent" {
				next = f.s.ClaimScanDirectory
			}
			restarted, _ := restartDirectory(t, f, next, resumed)
			if restarted.RootID != d.RootID || restarted.Path != d.Path {
				t.Fatalf("restart chose %+v, want %+v", restarted, d)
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

// TestScanDirectoryRestartBatchesCommitProgress restarts directories with a
// small row budget (P0-5): every call commits what it removed, the job and
// exclusion counters follow the rows really removed, and the next call goes
// on from there until the directory is claimed.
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
		// Eight rounds of 500 rows, all inventory.
		if _, err := f.s.NextScanDirectory(f.ctx, resumed); !errors.Is(err, domain.ErrScanRestartPending) {
			t.Fatal("first restart call", err)
		}
		if got := readRestartCounts(t, f, job.ID); got != (restartCounts{inventory: 1000, children: 300, files: 1000, bytes: 7000, directoryTotal: 301}) {
			t.Fatalf("after the first call %+v", got)
		}
		// Two more inventory rounds, then the children and the claim.
		d, err := f.s.NextScanDirectory(f.ctx, resumed)
		if err != nil || d.Path != "." {
			t.Fatal("second restart call", d, err)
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
		if _, err := f.s.Pool.Exec(f.ctx, `INSERT INTO job_ignore_exclusions(job_id,root_id,parent_path,path,kind,rule_directory,rule_line,matched_path) SELECT $1::uuid,$2::uuid,'.','bulk-'||lpad(n::text,4,'0')||'.mkv','video','.',1,'bulk-'||lpad(n::text,4,'0')||'.mkv' FROM generate_series(1,1200) n`, l.Job.ID, d.RootID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.Pool.Exec(f.ctx, `UPDATE job_ignore_scan_state SET excluded_files=excluded_files+1200 WHERE job_id=$1::uuid`, l.Job.ID); err != nil {
			t.Fatal(err)
		}
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_exclusions", 1202)
		f.s.restartRows = 100
		// Eight rounds of 100 rows: the inventory row, then exclusions.
		if _, err := f.s.NextIgnoreScanDirectory(f.ctx, l); !errors.Is(err, domain.ErrScanRestartPending) {
			t.Fatal("first restart call", err)
		}
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_exclusions", 403)
		if got := readRestartCounts(t, f, l.Job.ID); got.inventory != 0 || got.files != 0 || got.bytes != 0 {
			t.Fatalf("inventory after the first call %+v", got)
		}
		restarted, err := f.s.NextIgnoreScanDirectory(f.ctx, l)
		if err != nil || restarted.RootID != d.RootID || restarted.Path != d.Path {
			t.Fatal("second restart call", restarted, err)
		}
		d = restarted
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_exclusions", 0)
		if err = f.s.SaveIgnoreScanBatch(f.ctx, l, d, b); err != nil {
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
		// One row per round: the inventory row and three exclusions take four
		// pending rounds before the claim, within one call.
		f.s.restartRows = 1
		restarted, err := f.s.NextFamilyIgnoreScanDirectory(f.ctx, l)
		if err != nil || restarted.RootID != d.RootID || restarted.Path != d.Path {
			t.Fatal("family restart", restarted, err)
		}
		requireExclusionCounters(t, f, l.Job.ID, "job_ignore_family_exclusions", 0)
		if got := readRestartCounts(t, f, l.Job.ID); got.inventory != 0 || got.files != 0 {
			t.Fatalf("family inventory after the restart %+v", got)
		}
	})
}
