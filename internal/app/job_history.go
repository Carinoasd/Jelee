package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

// JobHistoryTrimRepository removes terminal jobs beyond the history limit.
type JobHistoryTrimRepository interface {
	// TrimOldestTerminalJob deletes the oldest terminal job beyond the newest
	// limit, except the jobs in skip, in a transaction of its own. It
	// returns the deleted job's id, "" when no job is beyond the limit, and
	// domain.ErrResourceBusy when the queue stayed busy. An error with an id
	// means that job's deletion failed and was rolled back.
	TrimOldestTerminalJob(ctx context.Context, limit int, skip []string) (string, error)
}

const (
	jobHistoryTrimInterval    = 30 * time.Second // idle wait between runs
	jobHistoryTrimPerRun      = 32               // jobs deleted before yielding
	jobHistoryTrimRunBudget   = 20 * time.Second // no new job after this
	jobHistoryTrimCallTimeout = 90 * time.Second // one job, above the 60 s statement bound
	jobHistoryTrimSkipFor     = 10 * time.Minute // a job whose delete failed waits this long
	jobHistoryTrimSkipMax     = 64
)

// JobHistoryTrim is the job_history_trim background job (G13.3, G41.1): it
// keeps terminal job history at the configured limit outside the job
// transactions, one job per transaction, oldest first. Submitting, claiming
// and ending jobs never delete history, so a large job leaving the window
// cannot make them time out.
type JobHistoryTrim struct {
	repo   JobHistoryTrimRepository
	limit  int
	logger *slog.Logger
	now    func() time.Time

	mu   sync.Mutex
	skip map[string]time.Time
}

// NewJobHistoryTrim trims history to limit terminal jobs (1 to 100, the
// job policy's history limit).
func NewJobHistoryTrim(repo JobHistoryTrimRepository, limit int, logger *slog.Logger) (*JobHistoryTrim, error) {
	if repo == nil || logger == nil || limit < 1 || limit > 100 {
		return nil, domain.ErrInvalid
	}
	return &JobHistoryTrim{repo: repo, limit: limit, logger: logger, now: time.Now, skip: map[string]time.Time{}}, nil
}

// Task is the job_history_trim background job: a run starts at once, an
// idle wait of 30 seconds follows each run, and a run that deleted a full
// batch asks for the next one at once. It holds no shared budget permit: it
// only deletes rows, a bounded number per run, and a long scan holding the
// budget must not let history grow without bound.
func (t *JobHistoryTrim) Task() BackgroundTask {
	return BackgroundTask{Kind: domain.JobHistoryTrim, Interval: jobHistoryTrimInterval, IdleWait: true, Run: t.run}
}

// run deletes at most jobHistoryTrimPerRun jobs, and starts no deletion
// after jobHistoryTrimRunBudget. A job whose deletion failed counts towards
// the bound and is left alone for jobHistoryTrimSkipFor, so it cannot hold
// the older-first order up; any other failure ends the run as failed.
func (t *JobHistoryTrim) run(stop, work context.Context) (bool, error) {
	deleted := 0
	started := t.now()
	for attempts := 0; attempts < jobHistoryTrimPerRun && stop.Err() == nil && t.now().Sub(started) < jobHistoryTrimRunBudget; attempts++ {
		call, cancel := context.WithTimeout(work, jobHistoryTrimCallTimeout)
		id, err := t.repo.TrimOldestTerminalJob(call, t.limit, t.skipped())
		cancel()
		if (err == nil && id == "") || errors.Is(err, domain.ErrResourceBusy) {
			// Nothing is beyond the limit, or the queue stays busy: the
			// next run continues.
			break
		}
		if err == nil {
			deleted++
			continue
		}
		if id == "" || work.Err() != nil {
			return false, err
		}
		t.avoid(id)
		t.logger.WarnContext(work, "job history trim failed", "component", "jobs", "taskId", id, "code", "job_history_trim_failed")
	}
	if deleted > 0 {
		t.logger.DebugContext(work, "job history trimmed", "component", "jobs", "count", deleted, "durationMs", t.now().Sub(started).Milliseconds())
	}
	return deleted == jobHistoryTrimPerRun, nil
}

// skipped lists the jobs still left alone, dropping expired entries.
func (t *JobHistoryTrim) skipped() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	ids := make([]string, 0, len(t.skip))
	for id, until := range t.skip {
		if !now.Before(until) {
			delete(t.skip, id)
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

// avoid leaves id alone for jobHistoryTrimSkipFor. When the list is full
// the entry that expires first makes room.
func (t *JobHistoryTrim) avoid(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.skip[id]; !ok && len(t.skip) >= jobHistoryTrimSkipMax {
		first := ""
		for other, until := range t.skip {
			if first == "" || until.Before(t.skip[first]) {
				first = other
			}
		}
		delete(t.skip, first)
	}
	t.skip[id] = t.now().Add(jobHistoryTrimSkipFor)
}
