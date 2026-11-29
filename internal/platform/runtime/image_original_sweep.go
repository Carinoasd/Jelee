package runtime

import (
	"context"
	"log/slog"

	imageadapter "github.com/MoYuanCN/Jelee/internal/adapter/images"
	"github.com/MoYuanCN/Jelee/internal/adapter/postgres"
	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/resources"
)

// registerImageOriginalSweep puts the image_original_sweep job of a
// processor with a persistent store on the background lane (G41.1, G40.5):
// every six hours it releases the originals that no store-backed item_images
// row references and deletes those still unreferenced after a week in
// released/. The lane joins it before the pool and the store close. A
// processor without a store registers nothing.
func (l *lifetime) registerImageOriginalSweep(store *postgres.Store, budget *resources.Budget, processor *imageadapter.Processor) error {
	if processor.OriginalStore() == nil {
		return nil
	}
	if store == nil {
		return domain.ErrInvalid
	}
	task, err := imageOriginalSweepTask(processor, store, l.logger)
	if err != nil {
		return err
	}
	return l.registerBackground(store, budget, task)
}

// imageOriginalSweepTask is the processor's sweep job, logged like the other
// background jobs: a pass that fails while the service runs is one WARN with
// a fixed code, a pass skipped because the database has no image row while
// the store holds originals is one WARN with another, and a finished pass is
// a DEBUG summary of how many originals it deleted (count) and checked
// (total). No record names a digest or a path; the lane adds the kind.
func imageOriginalSweepTask(processor *imageadapter.Processor, refs app.ImageOriginalReferences, logger *slog.Logger) (app.BackgroundTask, error) {
	if logger == nil {
		return app.BackgroundTask{}, domain.ErrInvalid
	}
	return processor.OriginalSweepTask(refs, func(ctx context.Context, sweep imageadapter.OriginalSweep, err error) {
		if err != nil {
			if ctx.Err() == nil {
				logger.WarnContext(ctx, "image original sweep failed", "component", "images", "code", "image_original_sweep_failed")
			}
			return
		}
		if sweep.Skipped {
			logger.WarnContext(ctx, "image original sweep skipped", "component", "images", "code", "image_original_sweep_skipped")
			return
		}
		logger.DebugContext(ctx, "image originals swept", "component", "images", "count", sweep.Reclaimed, "total", sweep.Examined)
	})
}
