package app

import (
	"context"
	"errors"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

// ImageRefreshExecutionRepository is the durable side of an image_refresh
// run. Every method is fenced by the job lease.
type ImageRefreshExecutionRepository interface {
	// NextImageRefreshBatch returns up to limit rows of the job's library
	// without content, neither locked nor manual, after the job's cursor in
	// ascending ID order: remote rows when scope.Remote, local and NFO file
	// rows when scope.Local. It answers context.Canceled once cancellation
	// was requested.
	NextImageRefreshBatch(ctx context.Context, lease domain.JobLease, limit int, scope domain.ImageRefreshScope) ([]domain.ImageRefreshCandidate, error)
	// RecordImageRefresh applies results in one transaction: content goes
	// into a row only while it is still an unlocked, non-manual row of the
	// same URL, or the same file and file version, without content, a
	// failure is remembered with its retry time, and the cursor moves to the
	// last result with the counters.
	RecordImageRefresh(ctx context.Context, lease domain.JobLease, results []domain.ImageRefreshResult) error
	FinishImageRefresh(ctx context.Context, lease domain.JobLease, state, code string) error
}

// ItemImageFetcher downloads one remote image into the persistent image
// store. A failure that concerns only this image is an
// *domain.ImageFetchFailure; cancellation is the context error; anything else
// stops the run.
type ItemImageFetcher interface {
	FetchItemImage(ctx context.Context, url string) (domain.ItemImageContent, error)
}

// ItemImageFileReader reads the library file a local or NFO row names
// (G40.7) and describes it: digest, display size, format, byte size and the
// sampled colors. It never follows the path out of its root, never writes
// the file and keeps nothing. A file whose size or modification time no
// longer matches the row is domain.ErrConflict; a failure that concerns
// only this file is an *domain.ImageFetchFailure; cancellation is the
// context error; anything else stops the run.
type ItemImageFileReader interface {
	DescribeItemImageFile(ctx context.Context, file domain.ItemImage) (domain.ItemImageContent, error)
}

// ImageRefreshWorker runs one image_refresh job. It handles one row at a
// time: remote rows through the governed fetcher (address policy, per-host
// spacing, retries and size limits live there), local and NFO rows through
// the file reader, and checkpoints every row, so a cancelled or resumed job
// never handles a recorded row again.
type ImageRefreshWorker struct {
	fetcher   ItemImageFetcher
	reader    ItemImageFileReader
	repo      ImageRefreshExecutionRepository
	dbTimeout time.Duration
}

// NewImageRefreshWorker accepts a nil fetcher: without remote fetching or an
// image store remote rows are left alone, and a worker without a file
// reader either (see WithFileReader) fails every job it runs with
// domain.ErrImageUnavailable, so a job queued under another configuration
// ends instead of waiting forever. dbTimeout bounds each repository call;
// zero uses two seconds.
func NewImageRefreshWorker(fetcher ItemImageFetcher, repository ImageRefreshExecutionRepository, dbTimeout time.Duration) (*ImageRefreshWorker, error) {
	if repository == nil || dbTimeout < 0 {
		return nil, domain.ErrInvalid
	}
	if dbTimeout == 0 {
		dbTimeout = 2 * time.Second
	}
	return &ImageRefreshWorker{fetcher: fetcher, repo: repository, dbTimeout: dbTimeout}, nil
}

// WithFileReader returns a copy of w that also fills local and NFO rows
// through reader (G40.7). A nil reader leaves them alone.
func (w *ImageRefreshWorker) WithFileReader(reader ItemImageFileReader) *ImageRefreshWorker {
	value := *w
	value.reader = reader
	return &value
}

// Scope reports which rows the worker handles.
func (w *ImageRefreshWorker) Scope() domain.ImageRefreshScope {
	return domain.ImageRefreshScope{Remote: w.fetcher != nil, Local: w.reader != nil}
}

func (w *ImageRefreshWorker) db(ctx context.Context, call func(context.Context) error) error {
	c, cancel := context.WithTimeout(ctx, w.dbTimeout)
	defer cancel()
	return call(c)
}

// Run handles the library's candidates after the stored cursor until none
// remain. A failed fetch or read is recorded for its row and never ends the
// run; storage, lease and context errors do, keeping every recorded row.
func (w *ImageRefreshWorker) Run(ctx context.Context, lease domain.JobLease) error {
	if ctx == nil || lease.Job.Kind != domain.JobImageRefresh {
		return domain.ErrInvalid
	}
	scope := w.Scope()
	if !scope.Remote && !scope.Local {
		return domain.ErrImageUnavailable
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var batch []domain.ImageRefreshCandidate
		if err := w.db(ctx, func(c context.Context) (err error) {
			batch, err = w.repo.NextImageRefreshBatch(c, lease, domain.ImageRefreshBatchSize, scope)
			return err
		}); err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		var pending []domain.ImageRefreshResult
		// Results are recorded even when the run stops, so a cancelled job
		// keeps exact counts and a resume never fetches a recorded row again.
		flush := func() error {
			if len(pending) == 0 {
				return nil
			}
			results := pending
			pending = nil
			return w.db(context.WithoutCancel(ctx), func(c context.Context) error {
				return w.repo.RecordImageRefresh(c, lease, results)
			})
		}
		var stop error
		for _, candidate := range batch {
			if stop = ctx.Err(); stop != nil {
				break
			}
			if candidate.Deferred {
				pending = append(pending, domain.ImageRefreshResult{Candidate: candidate, Deferred: true})
				continue
			}
			var result domain.ImageRefreshResult
			var err error
			if candidate.File != nil {
				result, err = w.read(ctx, candidate)
			} else {
				result, err = w.fetch(ctx, candidate)
			}
			if err != nil {
				stop = err
				break
			}
			pending = append(pending, result)
			if err := flush(); err != nil {
				return err
			}
		}
		if err := flush(); err != nil {
			return err
		}
		if stop != nil {
			return stop
		}
	}
}

// read classifies one library file read; like fetch, the error is non-nil
// only when the run must stop.
func (w *ImageRefreshWorker) read(ctx context.Context, candidate domain.ImageRefreshCandidate) (domain.ImageRefreshResult, error) {
	if w.reader == nil {
		return domain.ImageRefreshResult{}, domain.ErrImageUnavailable
	}
	content, err := w.reader.DescribeItemImageFile(ctx, *candidate.File)
	if err == nil {
		return domain.ImageRefreshResult{Candidate: candidate, Content: &content}, nil
	}
	if ctx.Err() != nil {
		return domain.ImageRefreshResult{}, ctx.Err()
	}
	if errors.Is(err, domain.ErrConflict) {
		// The scan recorded another version of the file; the next scan
		// updates the row and a later refresh reads it.
		return domain.ImageRefreshResult{Candidate: candidate, Changed: true}, nil
	}
	return w.failed(candidate, err)
}

// fetch classifies one fetch. The error is non-nil only when the run must
// stop: cancellation, an expired runtime or an error that is not about this
// image.
func (w *ImageRefreshWorker) fetch(ctx context.Context, candidate domain.ImageRefreshCandidate) (domain.ImageRefreshResult, error) {
	if w.fetcher == nil {
		return domain.ImageRefreshResult{}, domain.ErrImageUnavailable
	}
	content, err := w.fetcher.FetchItemImage(ctx, candidate.URL)
	if err == nil {
		return domain.ImageRefreshResult{Candidate: candidate, Content: &content}, nil
	}
	if ctx.Err() != nil {
		return domain.ImageRefreshResult{}, ctx.Err()
	}
	return w.failed(candidate, err)
}

// failed turns a per-row failure into its result; any other error stops the
// run.
func (w *ImageRefreshWorker) failed(candidate domain.ImageRefreshCandidate, err error) (domain.ImageRefreshResult, error) {
	var failure *domain.ImageFetchFailure
	if !errors.As(err, &failure) || !domain.ValidImageFetchReason(failure.Reason) {
		return domain.ImageRefreshResult{}, err
	}
	failures := min(candidate.Failures+1, domain.ImageFetchMaxFailures)
	return domain.ImageRefreshResult{Candidate: candidate, Failure: failure, Failures: failures,
		RetryDelay: domain.ImageFetchRetryDelay(failures, failure.Permanent)}, nil
}
