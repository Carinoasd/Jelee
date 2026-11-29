package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

type trimResult struct {
	id  string
	err error
}

// fakeHistoryTrim answers TrimOldestTerminalJob from a script; once the
// script ends it reports nothing beyond the limit.
type fakeHistoryTrim struct {
	mu      sync.Mutex
	script  []trimResult
	limits  []int
	skips   [][]string
	onCall  func(call int)
	ctxDone bool
}

func (f *fakeHistoryTrim) TrimOldestTerminalJob(ctx context.Context, limit int, skip []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits = append(f.limits, limit)
	sorted := slices.Clone(skip)
	sort.Strings(sorted)
	f.skips = append(f.skips, sorted)
	if f.onCall != nil {
		f.onCall(len(f.limits))
	}
	if len(f.script) == 0 {
		return "", ctx.Err()
	}
	r := f.script[0]
	f.script = f.script[1:]
	if ctx.Err() != nil {
		// The deletion of that job was cancelled and rolled back.
		f.ctxDone = true
		return r.id, ctx.Err()
	}
	return r.id, r.err
}

func (f *fakeHistoryTrim) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.limits)
}

func trimJobID(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

// newTestHistoryTrim builds a trim with a manual clock and a JSON log.
func newTestHistoryTrim(t *testing.T, repo JobHistoryTrimRepository) (*JobHistoryTrim, *time.Time, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	trim, err := NewJobHistoryTrim(repo, 3, slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	trim.now = func() time.Time { return now }
	return trim, &now, &logs
}

// logRecords decodes the JSON log lines.
func logRecords(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	return records
}

func TestJobHistoryTrimRunBoundsSkipsAndFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("full_run_asks_for_another", func(t *testing.T) {
		repo := &fakeHistoryTrim{}
		for i := range 40 {
			repo.script = append(repo.script, trimResult{id: trimJobID(i)})
		}
		trim, _, logs := newTestHistoryTrim(t, repo)
		again, err := trim.run(ctx, ctx)
		if err != nil || !again || repo.calls() != jobHistoryTrimPerRun {
			t.Fatal("full run", again, err, repo.calls())
		}
		for _, limit := range repo.limits {
			if limit != 3 {
				t.Fatal("limit", limit)
			}
		}
		records := logRecords(t, logs)
		if len(records) != 1 || records[0]["level"] != "DEBUG" || records[0]["msg"] != "job history trimmed" || records[0]["count"] != float64(32) || records[0]["component"] != "jobs" {
			t.Fatal("trimmed record", records)
		}
		if _, ok := records[0]["durationMs"]; !ok {
			t.Fatal("trimmed record without duration", records)
		}
	})
	t.Run("nothing_beyond_the_limit_ends_the_run", func(t *testing.T) {
		repo := &fakeHistoryTrim{script: []trimResult{{id: trimJobID(1)}}}
		trim, _, logs := newTestHistoryTrim(t, repo)
		again, err := trim.run(ctx, ctx)
		if err != nil || again || repo.calls() != 2 {
			t.Fatal("drained run", again, err, repo.calls())
		}
		if records := logRecords(t, logs); len(records) != 1 || records[0]["count"] != float64(1) {
			t.Fatal("records", records)
		}
		// An empty run logs nothing.
		logs.Reset()
		if again, err = trim.run(ctx, ctx); err != nil || again || logs.Len() != 0 {
			t.Fatal("empty run", again, err, logs.String())
		}
	})
	t.Run("failed_job_is_skipped_for_a_while", func(t *testing.T) {
		failed := trimJobID(7)
		repo := &fakeHistoryTrim{script: []trimResult{{id: failed, err: domain.ErrDatabase}, {id: trimJobID(8)}}}
		trim, now, logs := newTestHistoryTrim(t, repo)
		again, err := trim.run(ctx, ctx)
		if err != nil || again || repo.calls() != 3 {
			t.Fatal("run with a failed job", again, err, repo.calls())
		}
		if len(repo.skips[0]) != 0 || !slices.Equal(repo.skips[1], []string{failed}) || !slices.Equal(repo.skips[2], []string{failed}) {
			t.Fatal("skip lists", repo.skips)
		}
		var warn map[string]any
		for _, record := range logRecords(t, logs) {
			if record["level"] == "WARN" {
				warn = record
			}
		}
		keys := make([]string, 0, len(warn))
		for key := range warn {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if !slices.Equal(keys, []string{"code", "component", "level", "msg", "taskId", "time"}) || warn["msg"] != "job history trim failed" || warn["code"] != "job_history_trim_failed" || warn["taskId"] != failed || warn["component"] != "jobs" {
			t.Fatal("failure record", warn)
		}
		// Within ten minutes the job stays skipped; then it is tried again.
		*now = now.Add(jobHistoryTrimSkipFor - time.Second)
		if _, err = trim.run(ctx, ctx); err != nil || !slices.Equal(repo.skips[3], []string{failed}) {
			t.Fatal("skip expired early", repo.skips, err)
		}
		*now = now.Add(time.Second)
		if _, err = trim.run(ctx, ctx); err != nil || len(repo.skips[4]) != 0 {
			t.Fatal("skip kept", repo.skips, err)
		}
	})
	t.Run("skip_list_is_bounded", func(t *testing.T) {
		repo := &fakeHistoryTrim{}
		trim, now, _ := newTestHistoryTrim(t, repo)
		for i := range jobHistoryTrimSkipMax + 10 {
			*now = now.Add(time.Second)
			trim.avoid(trimJobID(i))
		}
		skipped := trim.skipped()
		if len(skipped) != jobHistoryTrimSkipMax || slices.Contains(skipped, trimJobID(0)) || !slices.Contains(skipped, trimJobID(jobHistoryTrimSkipMax+9)) {
			t.Fatal("skip list", len(skipped))
		}
	})
	t.Run("failures_count_towards_the_bound", func(t *testing.T) {
		repo := &fakeHistoryTrim{}
		for i := range 40 {
			repo.script = append(repo.script, trimResult{id: trimJobID(i), err: domain.ErrDatabase})
		}
		trim, _, _ := newTestHistoryTrim(t, repo)
		if again, err := trim.run(ctx, ctx); err != nil || again || repo.calls() != jobHistoryTrimPerRun {
			t.Fatal("failing run", again, err, repo.calls())
		}
	})
	t.Run("busy_queue_ends_the_run", func(t *testing.T) {
		repo := &fakeHistoryTrim{script: []trimResult{{id: trimJobID(1)}, {err: domain.ErrResourceBusy}, {id: trimJobID(2)}}}
		trim, _, _ := newTestHistoryTrim(t, repo)
		if again, err := trim.run(ctx, ctx); err != nil || again || repo.calls() != 2 {
			t.Fatal("busy run", again, err, repo.calls())
		}
	})
	t.Run("storage_failure_fails_the_run", func(t *testing.T) {
		repo := &fakeHistoryTrim{script: []trimResult{{err: domain.ErrDatabase}, {id: trimJobID(2)}}}
		trim, _, logs := newTestHistoryTrim(t, repo)
		if again, err := trim.run(ctx, ctx); !errors.Is(err, domain.ErrDatabase) || again || repo.calls() != 1 || logs.Len() != 0 {
			t.Fatal("failed run", again, err, repo.calls(), logs.String())
		}
	})
	t.Run("run_budget_and_stop", func(t *testing.T) {
		repo := &fakeHistoryTrim{}
		for i := range 40 {
			repo.script = append(repo.script, trimResult{id: trimJobID(i)})
		}
		trim, now, _ := newTestHistoryTrim(t, repo)
		repo.onCall = func(call int) { *now = now.Add(7 * time.Second) }
		// No deletion starts after twenty seconds: 0, 7 and 14 s.
		if again, err := trim.run(ctx, ctx); err != nil || again || repo.calls() != 3 {
			t.Fatal("budget", again, err, repo.calls())
		}
		stop, cancel := context.WithCancel(ctx)
		cancel()
		if again, err := trim.run(stop, stop); err != nil || again || repo.calls() != 3 {
			t.Fatal("stopped run called the store", again, err, repo.calls())
		}
		// Cancelled during a deletion: the run ends without skipping the job.
		work, stopWork := context.WithCancel(ctx)
		repo.onCall = func(int) { stopWork() }
		if _, err := trim.run(ctx, work); !errors.Is(err, context.Canceled) || len(trim.skipped()) != 0 || !repo.ctxDone {
			t.Fatal("cancelled run", err, trim.skipped())
		}
	})
}

func TestJobHistoryTrimTaskAndValidation(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	repo := &fakeHistoryTrim{}
	for _, bad := range []func() (*JobHistoryTrim, error){
		func() (*JobHistoryTrim, error) { return NewJobHistoryTrim(nil, 20, logger) },
		func() (*JobHistoryTrim, error) { return NewJobHistoryTrim(repo, 20, nil) },
		func() (*JobHistoryTrim, error) { return NewJobHistoryTrim(repo, 0, logger) },
		func() (*JobHistoryTrim, error) { return NewJobHistoryTrim(repo, 101, logger) },
	} {
		if trim, err := bad(); trim != nil || !errors.Is(err, domain.ErrInvalid) {
			t.Fatal("invalid trim accepted", err)
		}
	}
	trim, err := NewJobHistoryTrim(repo, 20, logger)
	if err != nil {
		t.Fatal(err)
	}
	task := trim.Task()
	if err = task.Validate(); err != nil || task.Kind != domain.JobHistoryTrim || task.Cluster || task.Class != 0 || !task.IdleWait || task.Interval != 30*time.Second || task.StopGrace != 0 {
		t.Fatalf("task %+v: %v", task, err)
	}
}
