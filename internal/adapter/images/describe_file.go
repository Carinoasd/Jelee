package images

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
)

var _ app.ItemImageFileReader = (*ItemImageFileDescriber)(nil)

// DescribeItemImageFile reads the library file of one local or NFO
// item_images row and returns its G40.7 content metadata: the SHA-256 of
// its bytes, display size, format, byte size, the sampled average and
// dominant colors and the time it was read. It is the background
// counterpart of rendering the row: the file is staged through the same
// confined open (os.OpenRoot, every component checked with Lstat, no
// symbolic link followed), inspected, budget-checked and decoded once with
// the same decoder and color sampling as an upload, and the staged bytes
// are bound to the current file again before the result is returned.
// Nothing is written to the library or to the image store.
//
// The file must still have the size and modification time the scan
// recorded in the row; otherwise the result is domain.ErrConflict, because
// the content would describe another version than the row. That is decided
// from the file's metadata before any byte is read or a slot is taken, so a
// row the scan has not caught up with costs one lookup per run; an empty
// file is domain.ErrImageUnsupported the same way. It runs under
// the processor's admission (a full processor is domain.ErrImageBusy at
// once), deadline and shared work budget.
func (p *Processor) DescribeItemImageFile(ctx context.Context, value domain.ItemImage) (domain.ItemImageContent, error) {
	return p.describeItemImageFile(ctx, value, nil)
}

// describeItemImageFile is DescribeItemImageFile that also sets *admitted
// once the read holds a processor slot, so a caller waiting for a slot can
// tell a deadline that passed before admission from one that cut a read.
func (p *Processor) describeItemImageFile(ctx context.Context, value domain.ItemImage, admitted *bool) (content domain.ItemImageContent, err error) {
	if p == nil || ctx == nil {
		return content, domain.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return content, err
	}
	if !validItemImageFile(value) || value.SourceSize == nil || value.SourceModifiedUnixNano == nil {
		return content, domain.ErrInvalid
	}
	if info, ok := itemImageFileInfo(value.RootPath, value.RelativePath); ok {
		if info.Size() != *value.SourceSize || info.ModTime().UnixNano() != *value.SourceModifiedUnixNano {
			return content, domain.ErrConflict
		}
		if info.Size() == 0 {
			return content, domain.ErrImageUnsupported
		}
	}
	if err = p.admit(); err != nil {
		return content, err
	}
	defer p.release()
	if admitted != nil {
		*admitted = true
	}
	operation, cancel := context.WithTimeout(ctx, p.options.Timeout)
	defer cancel()
	stopLifetime := context.AfterFunc(p.lifetime, cancel) //nolint:contextcheck // the processor lifetime also cancels the read
	defer stopLifetime()
	defer func() {
		if err != nil {
			p.failed.Add(1)
		}
	}()
	release, err := p.acquireWork(operation, app.WorkIO)
	if err != nil {
		return content, err
	}
	staged, err := stageItemImage(operation, value, p.options.TempRoot, p.ItemImageLimit())
	release()
	if err != nil {
		return content, err
	}
	defer func() {
		if closeErr := staged.Close(); closeErr != nil && err == nil {
			err = domain.ErrImageUnavailable
		}
	}()
	if staged.size != *value.SourceSize || staged.asset.image.ModTime().UnixNano() != *value.SourceModifiedUnixNano {
		return content, domain.ErrConflict
	}
	release, err = p.acquireWork(operation, app.WorkCPU)
	if err != nil {
		return content, err
	}
	inspected, colors, err := p.verifyImage(operation, staged.Reader(), staged.size)
	release()
	if err != nil {
		switch {
		case operation.Err() != nil:
			return content, operation.Err()
		case errors.Is(err, domain.ErrImageTooLarge), errors.Is(err, domain.ErrImageUnavailable):
			return content, err
		}
		return content, domain.ErrImageUnsupported
	}
	// The decoded bytes must still be the file's: a writer that changed it
	// while it was read must not leave a digest of other bytes behind.
	if err = staged.Verify(operation); err != nil {
		return content, imageError(operation, err)
	}
	width, height := inspected.displaySize()
	p.completed.Add(1)
	return domain.ItemImageContent{SHA256: append([]byte(nil), staged.content[:]...), Width: width, Height: height, Format: inspected.format,
		Bytes: staged.size, AverageColor: &colors.average, DominantColor: &colors.dominant, FetchedAt: time.Now().UTC()}, nil
}

// ItemImageFileDescriber reads library image files for the image_refresh
// job (G40.7). It waits for a processor slot while viewers hold them, within
// a per-file deadline, and turns every failure that concerns only this file
// into a stable, log-safe *domain.ImageFetchFailure.
type ItemImageFileDescriber struct {
	processor *Processor
	deadline  time.Duration
	busyWait  time.Duration
	// wait sleeps between admission attempts; nil means waitFetch.
	wait func(context.Context, time.Duration) error
}

// NewItemImageFileDescriber reads through processor. No image store is
// needed: the file stays where it is and nothing is kept.
func NewItemImageFileDescriber(processor *Processor) (*ItemImageFileDescriber, error) {
	if processor == nil {
		return nil, domain.ErrInvalid
	}
	return &ItemImageFileDescriber{processor: processor, deadline: 2 * time.Minute, busyWait: 250 * time.Millisecond}, nil
}

// DescribeItemImageFile implements app.ItemImageFileReader.
func (d *ItemImageFileDescriber) DescribeItemImageFile(ctx context.Context, file domain.ItemImage) (domain.ItemImageContent, error) {
	if d == nil || ctx == nil {
		return domain.ItemImageContent{}, domain.ErrInvalid
	}
	wait := d.wait
	if wait == nil {
		wait = waitFetch
	}
	attempt, cancel := context.WithTimeout(ctx, d.deadline)
	defer cancel()
	sawBusy := false
	for {
		admitted := false
		content, err := d.processor.describeItemImageFile(attempt, file, &admitted)
		if errors.Is(err, domain.ErrImageBusy) {
			sawBusy = true
			if wait(attempt, d.busyWait) == nil {
				continue
			}
		}
		if err == nil || errors.Is(err, domain.ErrConflict) {
			return content, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return domain.ItemImageContent{}, ctxErr
		}
		// The deadline can pass between a wait ending and the next
		// admission attempt. The file never got a slot, so it is busy,
		// not a read that ran out of time.
		if sawBusy && !admitted && attempt.Err() != nil {
			return domain.ItemImageContent{}, &domain.ImageFetchFailure{Reason: domain.ImageFetchBusy}
		}
		return domain.ItemImageContent{}, fileFailure(err, file)
	}
}

// fileFailure maps a read error onto a stored failure reason. A file that
// is gone, is not a regular file or sits behind a symbolic link is
// not_found; a root that cannot be opened (an unmounted disk, say) or any
// other read error is transient.
func fileFailure(err error, file domain.ItemImage) *domain.ImageFetchFailure {
	switch {
	case errors.Is(err, domain.ErrImageBusy):
		return &domain.ImageFetchFailure{Reason: domain.ImageFetchBusy}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return &domain.ImageFetchFailure{Reason: domain.ImageFetchTimeout}
	case errors.Is(err, domain.ErrImageTooLarge):
		return &domain.ImageFetchFailure{Reason: domain.ImageFetchTooLarge, Permanent: true}
	case errors.Is(err, domain.ErrImageUnsupported):
		return &domain.ImageFetchFailure{Reason: domain.ImageFetchUnsupported, Permanent: true}
	case errors.Is(err, domain.ErrInvalid), itemImageFileGone(file.RootPath, file.RelativePath):
		return &domain.ImageFetchFailure{Reason: domain.ImageFetchNotFound, Permanent: true}
	}
	return &domain.ImageFetchFailure{Reason: domain.ImageFetchUnavailable}
}

// itemImageFileGone reports whether the root opens but the relative path
// does not lead, component by component and without symbolic links, to a
// regular file. It only classifies a failed read; it never opens the file.
func itemImageFileGone(rootPath, relative string) bool {
	_, state := lookupItemImageFile(rootPath, relative)
	return state == itemImageFileMissing
}

// itemImageFileInfo returns the metadata of the regular file the relative
// path leads to, component by component and without symbolic links, like
// the confined open; ok is false when there is none or it cannot be told.
func itemImageFileInfo(rootPath, relative string) (os.FileInfo, bool) {
	info, state := lookupItemImageFile(rootPath, relative)
	return info, state == itemImageFileFound
}

const (
	itemImageFileUnknown = iota
	itemImageFileFound
	itemImageFileMissing
)

// lookupItemImageFile walks relative below rootPath with Lstat only. A root
// that cannot be opened is unknown, so an unmounted disk never reads as a
// missing file.
func lookupItemImageFile(rootPath, relative string) (os.FileInfo, int) {
	info, err := os.Lstat(filepath.Clean(rootPath))
	if err != nil || info.Mode().Type() != os.ModeDir {
		return nil, itemImageFileUnknown
	}
	root, err := os.OpenRoot(filepath.Clean(rootPath) + string(os.PathSeparator) + ".")
	if err != nil {
		return nil, itemImageFileUnknown
	}
	defer func() { _ = root.Close() }()
	components := strings.Split(relative, "/")
	prefix := ""
	for index, component := range components {
		if prefix != "" {
			prefix += "/"
		}
		prefix += component
		info, err = root.Lstat(filepath.FromSlash(prefix))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, itemImageFileMissing
		}
		if err != nil {
			return nil, itemImageFileUnknown
		}
		want := os.ModeDir
		if index == len(components)-1 {
			want = 0
		}
		if info.Mode().Type() != want {
			return nil, itemImageFileMissing
		}
	}
	return info, itemImageFileFound
}
