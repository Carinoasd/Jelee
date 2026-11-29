package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

// jobFinishedAudits returns the after_state of every job.finished audit row
// of job, oldest first.
func jobFinishedAudits(t *testing.T, f jobFixture, job string) []map[string]any {
	t.Helper()
	rows, err := f.s.Pool.Query(f.ctx, `SELECT after_state FROM audit_logs WHERE event='job.finished' AND target_id=$1::uuid ORDER BY id`, job)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var after map[string]any
		if err := rows.Scan(&after); err != nil {
			t.Fatal(err)
		}
		out = append(out, after)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Jobs that an expired-lease sweep ends are recorded like finished jobs:
// job.finished, and scan.failed for a failed inventory scan (G12.1). A
// requeued job records nothing.
func TestJobsExpirySweepRecordsEndedJobs(t *testing.T) {
	for _, tc := range []struct{ mode, state, code string }{
		{"exhausted", domain.JobFailed, "job_attempts_exhausted"},
		{"cancelled", domain.JobCancelled, ""},
		{"requeued", domain.JobQueued, ""},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newJobFixture(t)
			f.s.EnableWebhookEvents(true)
			createWebhook(t, f, nil)
			if tc.mode == "exhausted" {
				f.policy.MaxAttempts = 1
			}
			j := f.submit(t, "sweep-"+tc.mode)
			l := f.claim(t, "dead-worker")
			if tc.mode == "cancelled" {
				if _, err := f.s.CancelJob(f.ctx, f.a, j.ID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.s.Pool.Exec(f.ctx, `UPDATE jobs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1::uuid`, l.Job.ID); err != nil {
				t.Fatal(err)
			}
			if tc.state == domain.JobQueued {
				// The sweep requeues the scan and the same claim takes it again.
				if next, err := f.s.ClaimJob(f.ctx, "next-worker", false, time.Minute); err != nil || next.Job.ID != j.ID {
					t.Fatal("expired scan not requeued", err)
				}
			} else if _, err := f.s.ClaimJob(f.ctx, "sweeper", false, time.Minute); !errors.Is(err, domain.ErrNotFound) {
				t.Fatal(err)
			}
			end := f.get(t, j.ID)
			audits, failed := jobFinishedAudits(t, f, j.ID), outboxRows(t, f, "scan.failed")
			if tc.state == domain.JobQueued {
				if end.State != domain.JobRunning || len(audits) != 0 || len(failed) != 0 {
					t.Fatal("requeued scan recorded an end", end.State, audits, len(failed))
				}
				return
			}
			if end.State != tc.state || len(audits) != 1 || audits[0]["state"] != tc.state || audits[0]["errorCode"] != tc.code || audits[0]["reason"] != "lease_expired" {
				t.Fatal("swept scan", end.State, audits)
			}
			wantFailed := 0
			if tc.state == domain.JobFailed {
				wantFailed = 1
			}
			if len(failed) != wantFailed || wantFailed == 1 && (failed[0].data["jobId"] != j.ID || failed[0].data["errorCode"] != tc.code) {
				t.Fatal("scan.failed", failed)
			}
		})
	}
}

// A generic release or pause that ends the job records it the same way.
func TestJobsReleaseRecordsEndedJobs(t *testing.T) {
	f := newJobFixture(t)
	f.s.EnableWebhookEvents(true)
	createWebhook(t, f, nil)
	f.policy.MaxAttempts = 1
	j := f.submit(t, "release-exhausted")
	if err := f.s.ReleaseJob(f.ctx, f.claim(t, "stopping-worker")); err != nil {
		t.Fatal(err)
	}
	if audits := jobFinishedAudits(t, f, j.ID); f.get(t, j.ID).State != domain.JobFailed || len(audits) != 1 || audits[0]["reason"] != "released" || audits[0]["errorCode"] != "job_attempts_exhausted" || len(outboxRows(t, f, "scan.failed")) != 1 {
		t.Fatal("released exhausted scan", audits)
	}
	f.policy.MaxAttempts = 3
	paused := f.submit(t, "pause-cancelled")
	l := f.claim(t, "pausing-worker")
	if _, err := f.s.CancelJob(f.ctx, f.a, paused.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PauseJob(f.ctx, l); err != nil {
		t.Fatal(err)
	}
	// A cancelled scan raises no scan.failed.
	if audits := jobFinishedAudits(t, f, paused.ID); f.get(t, paused.ID).State != domain.JobCancelled || len(audits) != 1 || audits[0]["reason"] != "paused" || len(outboxRows(t, f, "scan.failed")) != 1 {
		t.Fatal("paused cancelled scan", audits)
	}
}
