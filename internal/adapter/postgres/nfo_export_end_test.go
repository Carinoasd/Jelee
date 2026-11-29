package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/adapter/nfo"
	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/resources"
)

// nfoExportChildRow reads the child pointer and failure count of an export.
func nfoExportChildRow(t *testing.T, f jobFixture, job string) (child *string, entries, failed int) {
	t.Helper()
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT child_job_id::text,child_entries,failed FROM nfo_export_job_state WHERE job_id=$1::uuid`, job).Scan(&child, &entries, &failed); err != nil {
		t.Fatal(err)
	}
	return
}

// expireJobLease moves the lease of a running job into the past.
func expireJobLease(t *testing.T, f jobFixture, job string) {
	t.Helper()
	if _, err := f.s.Pool.Exec(f.ctx, `UPDATE jobs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1::uuid`, job); err != nil {
		t.Error(err)
	}
}

// An export whose lease expired after its attempts were spent ends through
// the export's own child handling: no preparation or child is left behind,
// and a submitted child is stopped instead of writing for a failed export.
func TestNFOExportExpiredLeaseEndsThroughChildHandling(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after bool
	}{{"before the child was recorded", false}, {"after the child was recorded", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newJobFixtureWithin(t, 3*time.Minute)
			metadata := nfoApplyTestMetadata(t, f)
			nfoExportLibrary(t, f, metadata, f.registration.Library.ID, 40)
			f.policy.MaxAttempts = 1
			job := submitNFOExport(t, f, f.registration.Library.ID, "expired")
			expire := func(n int, lease domain.JobLease) {
				if n == 1 {
					expireJobLease(t, f, lease.Job.ID)
				}
			}
			repo := &hookedNFOExport{Store: f.s}
			if tc.after {
				repo.afterSubmit = expire
			} else {
				repo.beforeSubmit = expire
			}
			stop := startNFOExportRunner(t, f, metadata, repo)
			done := waitNFOExportJob(t, f, job.ID)
			stop()
			if done.State != domain.JobFailed || done.ErrorCode != "job_attempts_exhausted" {
				t.Fatal("expired export", done)
			}
			requireNFOExportClean(t, f, job.ID)
			if child, entries, failed := nfoExportChildRow(t, f, job.ID); child != nil || entries != 0 || tc.after && failed == 0 {
				t.Fatal("export kept its child", child != nil, entries, failed)
			}
			children := nfoExportChildren(t, f, job.ID)
			if tc.after != (len(children) == 1) {
				t.Fatal("children of the expired export", children)
			}
			for _, c := range children {
				if c.State != domain.JobCancelled {
					t.Fatal("child of the failed export was not stopped", c)
				}
			}
			if audits := jobFinishedAudits(t, f, job.ID); len(audits) != 1 || audits[0]["reason"] != "lease_expired" || audits[0]["errorCode"] != "job_attempts_exhausted" {
				t.Fatal("job.finished", audits)
			}
		})
	}
}

// nfoExportWithChild runs the first step of an export: it submits a child
// (queued) and yields, leaving the export's lease live.
func nfoExportWithChild(t *testing.T, f jobFixture) (domain.Job, domain.JobLease) {
	t.Helper()
	metadata := nfoApplyTestMetadata(t, f)
	nfoExportLibrary(t, f, metadata, f.registration.Library.ID, 40)
	job := submitNFOExport(t, f, f.registration.Library.ID, "with-child")
	budget, err := resources.New(resources.Limits{CPU: 1, IO: 1, Total: 1, Queue: 64})
	if err != nil {
		t.Fatal(err)
	}
	preparer, err := nfo.NewWritePreparer(budget)
	if err != nil {
		t.Fatal(err)
	}
	preparations, err := app.NewNFOWritePreparations(f.s, preparer)
	if err != nil {
		t.Fatal(err)
	}
	exporter, err := app.NewNFOExportWorker(metadata, preparations, f.s, 0)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := f.s.ClaimJobWithCapabilities(f.ctx, "exporter", false, time.Minute, domain.ScanCapabilities{NFOExport: true})
	if err != nil || lease.Job.ID != job.ID {
		t.Fatal("claim export", err)
	}
	if err := exporter.Run(f.ctx, lease); !errors.Is(err, app.ErrNFOExportYield) {
		t.Fatal("first step did not submit a child", err)
	}
	if child, entries, _ := nfoExportChildRow(t, f, job.ID); child == nil || entries == 0 {
		t.Fatal("first step recorded no child", entries)
	}
	return job, lease
}

// A generic release or pause that ends a cancelled export settles its child.
func TestNFOExportGenericReleaseEndsThroughChildHandling(t *testing.T) {
	for _, pause := range []bool{false, true} {
		name, reason := "release", "released"
		if pause {
			name, reason = "pause", "paused"
		}
		t.Run(name, func(t *testing.T) {
			f := newJobFixtureWithin(t, 3*time.Minute)
			job, lease := nfoExportWithChild(t, f)
			if _, err := f.s.CancelJob(f.ctx, f.a, job.ID); err != nil {
				t.Fatal(err)
			}
			release := f.s.ReleaseJob
			if pause {
				release = f.s.PauseJob
			}
			if err := release(f.ctx, lease); err != nil {
				t.Fatal(err)
			}
			if got := f.get(t, job.ID); got.State != domain.JobCancelled {
				t.Fatal("released cancelled export", got.State)
			}
			if child, entries, failed := nfoExportChildRow(t, f, job.ID); child != nil || entries != 0 || failed == 0 {
				t.Fatal("cancelled export kept an unsettled child", child != nil, entries, failed)
			}
			requireNFOExportClean(t, f, job.ID)
			if audits := jobFinishedAudits(t, f, job.ID); len(audits) != 1 || audits[0]["reason"] != reason || audits[0]["state"] != domain.JobCancelled {
				t.Fatal("job.finished", audits)
			}
		})
	}
}

// A cancelled export whose lease expired while its child still runs waits in
// the queue for the child, then ends cancelled with the child counted.
func TestNFOExportCancelledExpiredExportWaitsForRunningChild(t *testing.T) {
	f := newJobFixtureWithin(t, 3*time.Minute)
	job, lease := nfoExportWithChild(t, f)
	child, err := f.s.ClaimJobWithCapabilities(f.ctx, "writer", false, time.Minute, domain.ScanCapabilities{NFOWrite: true})
	if err != nil || child.Job.Kind != domain.JobNFOWrite {
		t.Fatal("claim child", err)
	}
	if _, err := f.s.CancelJob(f.ctx, f.a, job.ID); err != nil {
		t.Fatal(err)
	}
	expireJobLease(t, f, lease.Job.ID)
	if _, err := f.s.ClaimJobWithCapabilities(f.ctx, "sweeper", false, time.Minute, domain.ScanCapabilities{NFOExport: true, NFOWrite: true}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("export with a running child was claimable", err)
	}
	if got := f.get(t, job.ID); got.State != domain.JobQueued || !got.CancelRequested {
		t.Fatal("expired cancelled export did not wait for its child", got.State, got.CancelRequested)
	}
	if id, _, _ := nfoExportChildRow(t, f, job.ID); id == nil {
		t.Fatal("waiting export dropped its child")
	}
	// Requeued, not ended: nothing is recorded yet.
	if audits := jobFinishedAudits(t, f, job.ID); len(audits) != 0 {
		t.Fatal("requeued export recorded an end", audits)
	}
	if _, err := f.s.FinishNFOWriteJob(f.ctx, child, domain.JobCancelled, ""); err != nil {
		t.Fatal(err)
	}
	resumed, err := f.s.ClaimJobWithCapabilities(f.ctx, "finisher", false, time.Minute, domain.ScanCapabilities{NFOExport: true})
	if err != nil || resumed.Job.ID != job.ID {
		t.Fatal("export not claimable after its child ended", err)
	}
	if _, err := f.s.NextNFOExportStep(f.ctx, resumed, 50); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled export continued", err)
	}
	if err := f.s.FinishNFOExport(f.ctx, resumed, domain.JobCancelled, ""); err != nil {
		t.Fatal(err)
	}
	if id, entries, failed := nfoExportChildRow(t, f, job.ID); id != nil || entries != 0 || failed == 0 {
		t.Fatal("child not counted", id != nil, entries, failed)
	}
	requireNFOExportClean(t, f, job.ID)
}
