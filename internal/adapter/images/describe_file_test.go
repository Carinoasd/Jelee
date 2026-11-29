package images

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

// describeTestRow is a scanned row of a library file: it carries the size
// and modification time the scan recorded.
func describeTestRow(t *testing.T, source domain.LocalImageSource, relative string) domain.ItemImage {
	t.Helper()
	row := assetTestRow(source, domain.ImageSourceLocal, "Primary", 0, relative)
	info, err := os.Stat(filepath.Join(source.RootPath, filepath.FromSlash(relative)))
	if err != nil {
		size, modified := int64(1), int64(1)
		row.SourceSize, row.SourceModifiedUnixNano = &size, &modified
		return row
	}
	size, modified := info.Size(), info.ModTime().UnixNano()
	row.SourceSize, row.SourceModifiedUnixNano = &size, &modified
	return row
}

// G40.7: a library file is read in place with the decoder and color
// sampling of an upload; the result names the file's own bytes, nothing is
// stored and the file is never changed.
func TestDescribeItemImageFileReadsInPlace(t *testing.T) {
	source, scratch := imageSourceFixture(t)
	p := processorTestNew(t, processorTestOptions(scratch))
	path := filepath.Join(source.RootPath, "movie", ".actors", "Jane_Doe.jpg")
	digest := assetTestJPEG(t, path, 96, 48, 40)
	row := describeTestRow(t, source, "movie/.actors/Jane_Doe.jpg")
	row.SourceKind, row.Type, row.Index = domain.ImageSourceNFO, "Profile", 3
	content, err := p.DescribeItemImageFile(context.Background(), row)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if !bytes.Equal(content.SHA256, digest[:]) || content.Width != 96 || content.Height != 48 || content.Format != "jpeg" || content.Bytes != info.Size() ||
		content.AverageColor == nil || content.DominantColor == nil || content.FetchedAt.IsZero() {
		t.Fatalf("content %+v", content)
	}
	// The same file uploaded gives the same colors: one sampling routine.
	data, _ := os.ReadFile(path)
	_, colors, err := p.verifyUpload(context.Background(), data)
	if err != nil || colors.average != *content.AverageColor || colors.dominant != *content.DominantColor {
		t.Fatal("colors differ from the upload path", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, data) {
		t.Fatal("file changed")
	}
	imageScratchEmpty(t, scratch)

	// Another file version than the scan recorded is a conflict, not a
	// failure: the next scan updates the row. It is told from the file's
	// metadata alone: no slot is taken and nothing is staged or decoded.
	admitted, decodes := p.Stats().Admitted, p.Stats().Decodes
	stale := row
	size := *row.SourceSize + 1
	stale.SourceSize = &size
	if _, err := p.DescribeItemImageFile(context.Background(), stale); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("stale size", err)
	}
	modified := *row.SourceModifiedUnixNano + 1
	stale = row
	stale.SourceModifiedUnixNano = &modified
	if _, err := p.DescribeItemImageFile(context.Background(), stale); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("stale time", err)
	}
	if p.Stats().Admitted != admitted || p.Stats().Decodes != decodes {
		t.Fatal("a stale row was read before it was found stale")
	}
	// A row without the scanned file version, or with an unsafe path, never
	// reaches the filesystem.
	bare := row
	bare.SourceSize = nil
	if _, err := p.DescribeItemImageFile(context.Background(), bare); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal("row without stamp", err)
	}
	for _, unsafe := range []string{"../escape.jpg", "/abs.jpg", "movie/poster.txt"} {
		bad := row
		bad.RelativePath = unsafe
		if _, err := p.DescribeItemImageFile(context.Background(), bad); !errors.Is(err, domain.ErrInvalid) {
			t.Fatal("unsafe path", unsafe, err)
		}
	}
	imageScratchEmpty(t, scratch)
}

// Every per-file failure has a stable reason; a symbolic link is never
// followed and a missing root is transient.
func TestItemImageFileDescriberFailureReasons(t *testing.T) {
	source, scratch := imageSourceFixture(t)
	p := processorTestNew(t, processorTestOptions(scratch))
	d, err := NewItemImageFileDescriber(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewItemImageFileDescriber(nil); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal(err)
	}
	movie := filepath.Join(source.RootPath, "movie")
	if err := os.MkdirAll(movie, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(movie, "text.jpg"), []byte("not an image at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(source.RootPath), "outside.jpg")
	assetTestJPEG(t, outside, 16, 16, 1)
	assetTestJPEG(t, filepath.Join(movie, "real.jpg"), 16, 16, 2)
	if err := os.WriteFile(filepath.Join(movie, "empty.jpg"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path, reason string
		permanent    bool
	}{
		{"movie/missing.jpg", domain.ImageFetchNotFound, true},
		{"movie/text.jpg", domain.ImageFetchUnsupported, true},
		// An empty file is not an image, not an oversized one.
		{"movie/empty.jpg", domain.ImageFetchUnsupported, true},
	}
	// Creating a link needs a privilege on Windows; where it cannot be made
	// there is nothing to follow.
	if os.Symlink(outside, filepath.Join(movie, "link.jpg")) == nil {
		cases = append(cases, struct {
			path, reason string
			permanent    bool
		}{"movie/link.jpg", domain.ImageFetchNotFound, true})
	}
	for _, test := range cases {
		row := describeTestRow(t, source, test.path)
		_, err := d.DescribeItemImageFile(context.Background(), row)
		var failure *domain.ImageFetchFailure
		if !errors.As(err, &failure) || failure.Reason != test.reason || failure.Permanent != test.permanent || failure.Status != 0 {
			t.Fatalf("%s: %v", test.path, err)
		}
		if text := failure.Error(); bytes.Contains([]byte(text), []byte("movie")) {
			t.Fatal("failure text names the path", text)
		}
	}
	// A root that cannot be opened (an unmounted disk) is transient.
	row := describeTestRow(t, source, "movie/real.jpg")
	row.RootPath = filepath.Join(filepath.Dir(source.RootPath), "unmounted")
	_, err = d.DescribeItemImageFile(context.Background(), row)
	var failure *domain.ImageFetchFailure
	if !errors.As(err, &failure) || failure.Reason != domain.ImageFetchUnavailable || failure.Permanent {
		t.Fatal("missing root", err)
	}
	// Too large for one image's budget.
	big := describeTestRow(t, source, "movie/real.jpg")
	small := processorTestOptions(scratch)
	small.MaxSourceBytes = 64
	tiny, err := NewItemImageFileDescriber(processorTestNew(t, small))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tiny.DescribeItemImageFile(context.Background(), big); !errors.As(err, &failure) || failure.Reason != domain.ImageFetchTooLarge || !failure.Permanent {
		t.Fatal("too large", err)
	}
	// A cancelled job is the context error, not a failure of the file.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = d.DescribeItemImageFile(ctx, big); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled", err)
	}
	imageScratchEmpty(t, scratch)
}

// Viewers own the processor slots: the reader waits for one within its
// deadline and records busy only when none frees up.
func TestItemImageFileDescriberWaitsForASlot(t *testing.T) {
	source, scratch := imageSourceFixture(t)
	options := processorTestOptions(scratch)
	options.MaxConcurrent = 1
	p := processorTestNew(t, options)
	assetTestJPEG(t, filepath.Join(source.RootPath, "movie", "poster.jpg"), 16, 16, 9)
	row := describeTestRow(t, source, "movie/poster.jpg")
	if err := p.admit(); err != nil {
		t.Fatal(err)
	}
	d := &ItemImageFileDescriber{processor: p, deadline: 300 * time.Millisecond, busyWait: 10 * time.Millisecond}
	_, err := d.DescribeItemImageFile(context.Background(), row)
	var failure *domain.ImageFetchFailure
	if !errors.As(err, &failure) || failure.Reason != domain.ImageFetchBusy || failure.Permanent {
		t.Fatal("busy", err)
	}
	time.AfterFunc(50*time.Millisecond, p.release)
	d.deadline = 5 * time.Second
	if content, err := d.DescribeItemImageFile(context.Background(), row); err != nil || content.Width != 16 {
		t.Fatal("after the slot freed", err)
	}
}

// The per-file deadline can run out between a busy wait ending and the
// next admission attempt. No slot was ever taken, so the outcome is busy,
// not a timeout of a read that never started.
func TestItemImageFileDescriberDeadlineWhileWaitingIsBusy(t *testing.T) {
	source, scratch := imageSourceFixture(t)
	options := processorTestOptions(scratch)
	options.MaxConcurrent = 1
	p := processorTestNew(t, options)
	assetTestJPEG(t, filepath.Join(source.RootPath, "movie", "poster.jpg"), 16, 16, 9)
	row := describeTestRow(t, source, "movie/poster.jpg")
	if err := p.admit(); err != nil {
		t.Fatal(err)
	}
	defer p.release()
	waits := 0
	// The timer wins the race with the deadline: the wait reports success
	// only once the attempt's deadline has already passed.
	wait := func(ctx context.Context, _ time.Duration) error {
		waits++
		<-ctx.Done()
		return nil
	}
	d := &ItemImageFileDescriber{processor: p, deadline: 20 * time.Millisecond, busyWait: time.Millisecond, wait: wait}
	_, err := d.DescribeItemImageFile(context.Background(), row)
	var failure *domain.ImageFetchFailure
	if !errors.As(err, &failure) || failure.Reason != domain.ImageFetchBusy || failure.Permanent || waits != 1 {
		t.Fatal("deadline while waiting for a slot", err, waits)
	}
	// A cancelled job is still the job's own error.
	ctx, cancel := context.WithCancel(context.Background())
	cancelWait := func(context.Context, time.Duration) error {
		cancel()
		return nil
	}
	d = &ItemImageFileDescriber{processor: p, deadline: time.Minute, busyWait: time.Millisecond, wait: cancelWait}
	if _, err = d.DescribeItemImageFile(ctx, row); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled while waiting", err)
	}
}
