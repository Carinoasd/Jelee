package domain

import (
	"strconv"
	"time"
)

// Image refresh (G40.9, G40.10, G40.7): one image_refresh job fills the
// content columns of the image rows of one library that have none yet, in
// ascending image row order, and records a resumable cursor with its
// counters. Remote rows are fetched into the image store (only where remote
// fetching is configured); local and NFO rows, which name a library file,
// are read in place to learn their size, format, digest and colors. Locked
// and manual rows are never candidates and never written.

// JobImageRefresh is the job kind of an image refresh.
const JobImageRefresh = "image_refresh"

// ImageRefreshBatchSize is how many candidate rows one read covers. Every
// fetch is checkpointed on its own, so this only bounds a read.
const ImageRefreshBatchSize = 32

// ImageRefreshScope selects the candidate rows a worker can handle: Remote
// rows need a fetcher, Local (local and NFO file) rows a file reader.
type ImageRefreshScope struct {
	Remote, Local bool
}

// ImageRefreshCounts classifies the rows a run finished with. Fetched rows
// received content (downloaded, or read from the library file); Failed rows
// recorded a failure; Deferred rows were still inside the retry delay of an
// earlier failure and were not tried; Skipped rows changed while they were
// handled (locked, manual, another URL or file, content already present or
// deleted) and were left alone.
type ImageRefreshCounts struct {
	Fetched  int
	Failed   int
	Deferred int
	Skipped  int
}

// ImageRefreshJobState is the public progress of an image_refresh job.
// CursorImageID is null until the first checkpoint.
type ImageRefreshJobState struct {
	JobID         string    `json:"jobId"`
	LibraryID     string    `json:"libraryId"`
	CursorImageID *string   `json:"cursorImageId"`
	Fetched       int       `json:"fetched"`
	Failed        int       `json:"failed"`
	Deferred      int       `json:"deferred"`
	Skipped       int       `json:"skipped"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// ImageRefreshCandidate is one row without content. A remote row carries
// its URL; a local or NFO row carries File, the row as the file reader needs
// it (root path, relative path and the file size and time the scan
// recorded). Failures counts the earlier failures of the same URL or file
// version; Deferred is true while the retry delay of the last one has not
// passed.
type ImageRefreshCandidate struct {
	ImageID  string
	ItemID   string
	URL      string
	File     *ItemImage
	Failures int
	Deferred bool
}

// String keeps the URL out of logs and errors.
func (ImageRefreshCandidate) String() string { return "image refresh candidate (redacted)" }

// GoString keeps the URL out of %#v output.
func (ImageRefreshCandidate) GoString() string { return "image refresh candidate (redacted)" }

// ImageRefreshResult is the outcome of one candidate. Exactly one of Content
// (fetched or read), Failure (failed), Deferred or Changed (the library file
// no longer matched the row, which the next scan updates) is set.
// RetryDelay is how long a failure defers the next attempt and Failures the
// failure count to store.
type ImageRefreshResult struct {
	Candidate  ImageRefreshCandidate
	Content    *ItemImageContent
	Failure    *ImageFetchFailure
	Deferred   bool
	Changed    bool
	Failures   int
	RetryDelay time.Duration
}

// ValidImageRefreshCandidate checks that a candidate is either a remote row
// with its URL or a local or NFO row naming a library file it was scanned
// with.
func ValidImageRefreshCandidate(c ImageRefreshCandidate) bool {
	if !ValidID(c.ImageID) || !ValidID(c.ItemID) {
		return false
	}
	if c.File == nil {
		return ValidItemImageRemoteURL(c.URL)
	}
	f := c.File
	return c.URL == "" && f.ID == c.ImageID && f.ItemID == c.ItemID && ValidID(f.LibraryID) &&
		(f.SourceKind == ImageSourceLocal || f.SourceKind == ImageSourceNFO) && ValidID(f.RootID) && f.RootPath != "" &&
		ValidItemImageRelativePath(f.RelativePath) && ValidItemImageFileName(f.RelativePath) &&
		f.SourceSize != nil && f.SourceModifiedUnixNano != nil && *f.SourceSize >= 0
}

// ValidImageRefreshResult checks one result before it reaches storage.
func ValidImageRefreshResult(r ImageRefreshResult) bool {
	if !ValidImageRefreshCandidate(r.Candidate) || r.Changed && r.Candidate.File == nil {
		return false
	}
	set := 0
	for _, present := range []bool{r.Content != nil, r.Failure != nil, r.Deferred, r.Changed} {
		if present {
			set++
		}
	}
	if set != 1 {
		return false
	}
	switch {
	case r.Content != nil:
		return validItemImageContent(r.Content)
	case r.Failure != nil:
		return ValidImageFetchReason(r.Failure.Reason) && (r.Failure.Status == 0 || r.Failure.Status >= 100 && r.Failure.Status <= 599) &&
			r.Failures >= 1 && r.Failures <= ImageFetchMaxFailures && r.RetryDelay > 0 && r.RetryDelay <= ImageFetchMaxRetryDelay
	}
	return true
}

// ImageFetchFailure is a per-row failure with a stable, log-safe reason. It
// never carries the URL, host, path, headers or response bytes. Reading a
// library file uses the same reasons: not_found (missing, not a regular
// file or outside its root), too_large, unsupported (not a decodable image),
// busy, timeout and unavailable (any other read error).
// Permanent failures (the source answered and refused, or sent something
// that is not a usable image) wait longer before the next attempt than
// transient ones (rate limits, outages, timeouts, a busy processor).
type ImageFetchFailure struct {
	Reason    string
	Status    int
	Permanent bool
}

func (e *ImageFetchFailure) Error() string {
	text := "image fetch failed: " + e.Reason
	if e.Status != 0 {
		text += " status=" + strconv.Itoa(e.Status)
	}
	return text
}

// Image fetch failure reasons stored with a failed row.
const (
	ImageFetchURLRejected         = "url_rejected"
	ImageFetchTargetDenied        = "target_denied"
	ImageFetchRedirectDenied      = "redirect_denied"
	ImageFetchTooLarge            = "too_large"
	ImageFetchContentTypeRejected = "content_type_rejected"
	ImageFetchFormatRejected      = "format_rejected"
	ImageFetchNotFound            = "not_found"
	ImageFetchStatusRejected      = "status_rejected"
	ImageFetchRateLimited         = "rate_limited"
	ImageFetchUnavailable         = "unavailable"
	ImageFetchTimeout             = "timeout"
	ImageFetchStoreFailed         = "store_failed"
	ImageFetchUnsupported         = "unsupported"
	ImageFetchBusy                = "busy"
	ImageFetchLocalOnly           = "local_only"
)

var imageFetchReasons = map[string]bool{ImageFetchURLRejected: true, ImageFetchTargetDenied: true, ImageFetchRedirectDenied: true,
	ImageFetchTooLarge: true, ImageFetchContentTypeRejected: true, ImageFetchFormatRejected: true, ImageFetchNotFound: true,
	ImageFetchStatusRejected: true, ImageFetchRateLimited: true, ImageFetchUnavailable: true, ImageFetchTimeout: true,
	ImageFetchStoreFailed: true, ImageFetchUnsupported: true, ImageFetchBusy: true, ImageFetchLocalOnly: true}

// ValidImageFetchReason reports whether reason is a stored failure reason.
func ValidImageFetchReason(reason string) bool { return imageFetchReasons[reason] }

// Retry delays after a failed fetch: transient failures start at one hour
// and permanent ones at one day; each further failure of the same URL
// doubles the delay up to seven and thirty days.
const (
	ImageFetchTransientRetryDelay = time.Hour
	ImageFetchPermanentRetryDelay = 24 * time.Hour
	ImageFetchTransientMaxDelay   = 7 * 24 * time.Hour
	ImageFetchMaxRetryDelay       = 30 * 24 * time.Hour
	ImageFetchMaxFailures         = 1000000
)

// ImageFetchRetryDelay is the delay after the failures-th failed fetch of
// one URL (failures counts from one).
func ImageFetchRetryDelay(failures int, permanent bool) time.Duration {
	base, limit := ImageFetchTransientRetryDelay, ImageFetchTransientMaxDelay
	if permanent {
		base, limit = ImageFetchPermanentRetryDelay, ImageFetchMaxRetryDelay
	}
	delay := base
	for i := 1; i < failures && delay < limit; i++ {
		delay *= 2
	}
	return min(delay, limit)
}
