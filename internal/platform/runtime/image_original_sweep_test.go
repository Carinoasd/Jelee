package runtime

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	imageadapter "github.com/MoYuanCN/Jelee/internal/adapter/images"
	"github.com/MoYuanCN/Jelee/internal/adapter/postgres"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/logging"
	"github.com/MoYuanCN/Jelee/internal/platform/resources"
)

// sweepReferences answers the reference queries of the image sweep.
type sweepReferences func(context.Context, [][32]byte) ([][32]byte, error)

func (f sweepReferences) UnreferencedImageOriginals(ctx context.Context, candidates [][32]byte) ([][32]byte, error) {
	return f(ctx, candidates)
}

func (sweepReferences) HasItemImages(context.Context) (bool, error) { return true, nil }

// emptyReferences is a database without any item_images row.
type emptyReferences struct{ sweepReferences }

func (emptyReferences) HasItemImages(context.Context) (bool, error) { return false, nil }

// imageSweepProcessor builds an image processor over private scratch, with a
// persistent store when withStore is set; it returns the store root.
func imageSweepProcessor(t *testing.T, withStore bool) (*imageadapter.Processor, *imageadapter.Store, string) {
	t.Helper()
	base := imagesIntegrationScratch(t)
	temp, root := filepath.Join(base, "temp"), filepath.Join(base, "store")
	for _, directory := range []string{temp, root} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	options := imageadapter.Options{TempRoot: temp, MaxConcurrent: 2, MaxImageBytes: 96 << 20, MaxSourceBytes: 16 << 20, MaxOutputBytes: 2 << 20,
		CacheBytes: 32 << 20, MaxOutputDimension: 1024, CacheEntries: 128, DefaultQuality: 85, Timeout: 15 * time.Second, CacheTTL: 300 * time.Second}
	var store *imageadapter.Store
	if withStore {
		var err error
		store, err = imageadapter.OpenStore(context.Background(), imageadapter.StoreOptions{Root: root, OriginalBytes: 64 << 20, VariantBytes: 16 << 20, MaxEntries: 1024})
		if err != nil {
			t.Fatal("open image store", err)
		}
		t.Cleanup(func() { _ = store.Close(context.Background()) })
		options.Store = store
	}
	processor, err := imageadapter.New(context.Background(), options)
	if err != nil {
		t.Fatal("create image processor", err)
	}
	t.Cleanup(func() { _ = processor.Shutdown(context.Background()) })
	return processor, store, root
}

// With a persistent store, the processor's image_original_sweep job goes on
// the background lane once, as a per-instance job that needs no cluster
// lock; without a store nothing is registered (G41.1, G40.5).
func TestRuntimeRegistersOriginalSweepWithStore(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	budget, err := resources.New(resources.Limits{CPU: 1, IO: 1, Total: 2, Queue: 4})
	if err != nil {
		t.Fatal(err)
	}
	without, _, _ := imageSweepProcessor(t, false)
	l := newLifetime(logger)
	if err := l.registerImageOriginalSweep(&postgres.Store{}, budget, without); err != nil || l.background != nil {
		t.Fatal("a processor without a store registered a job", err)
	}
	with, _, _ := imageSweepProcessor(t, true)
	if err := l.registerImageOriginalSweep(&postgres.Store{}, budget, with); err != nil || l.background == nil ||
		!slices.Equal(l.background.Kinds(), []string{domain.JobImageOriginalSweep}) {
		t.Fatalf("image original sweep not registered: %v", err)
	}
	if err := l.registerImageOriginalSweep(&postgres.Store{}, budget, with); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("second registration: %v", err)
	}
	if err := newLifetime(logger).registerImageOriginalSweep(nil, budget, with); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("registered without the reference index: %v", err)
	}
}

// A pass logs like the other background jobs: a failure while the service
// runs is one WARN with a fixed code, a pass cancelled with the service logs
// nothing, and a finished pass is a DEBUG summary with numbers only. No
// record names a digest or a path.
func TestImageOriginalSweepLogsFixedCodesAndNumbersOnly(t *testing.T) {
	processor, store, root := imageSweepProcessor(t, true)
	digest, _, err := store.PutOriginal(context.Background(), strings.NewReader("an orphan original of a failed upload"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	name := hex.EncodeToString(digest[:])
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Join(root, "originals", name[:2], name), old, old); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var warnings bytes.Buffer
	failing, err := imageOriginalSweepTask(processor, sweepReferences(func(context.Context, [][32]byte) ([][32]byte, error) {
		return nil, domain.ErrDatabase
	}), logging.New(&warnings))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := failing.Run(ctx, ctx); !errors.Is(err, domain.ErrDatabase) {
		t.Fatal("a failed pass", err)
	}
	if records := imageStoreWarnings(t, &warnings); len(records) != 1 || records["image_original_sweep_failed"] == nil ||
		records["image_original_sweep_failed"]["msg"] != "image original sweep failed" {
		t.Errorf("a failed pass logged %s", warnings.String())
	}
	logged := warnings.String()
	warnings.Reset()
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := failing.Run(stopped, stopped); err == nil || warnings.Len() != 0 {
		t.Errorf("a pass cancelled with the service logged %q (%v)", warnings.String(), err)
	}

	var summary bytes.Buffer
	swept, err := imageOriginalSweepTask(processor, sweepReferences(func(_ context.Context, candidates [][32]byte) ([][32]byte, error) {
		return candidates, nil
	}), slog.New(slog.NewJSONHandler(&summary, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := swept.Run(ctx, ctx); err != nil {
		t.Fatal("a pass", err)
	}
	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(summary.Bytes()), &record); err != nil {
		t.Fatal("the summary is not one JSON record", summary.String())
	}
	// The orphan was checked below originals/ and released, then checked
	// again below released/; nothing was deleted yet.
	if record["level"] != "DEBUG" || record["msg"] != "image originals swept" || record["component"] != "images" || record["count"] != float64(0) ||
		record["total"] != float64(2) || len(record) != 6 {
		t.Errorf("pass summary %v", record)
	}
	for _, secret := range []string{name, root, "originals" + string(filepath.Separator), "released" + string(filepath.Separator)} {
		if strings.Contains(logged+summary.String(), secret) {
			t.Fatal("a sweep record names a digest or a path")
		}
	}
	if _, err := imageOriginalSweepTask(processor, sweepReferences(nil), nil); !errors.Is(err, domain.ErrInvalid) {
		t.Error("a sweep task without a logger", err)
	}

	// A database without any image row skips the pass: one WARN with a
	// fixed code, and the orphan stays where it is.
	var skipped bytes.Buffer
	empty, err := imageOriginalSweepTask(processor, emptyReferences{sweepReferences(func(_ context.Context, candidates [][32]byte) ([][32]byte, error) {
		return candidates, nil
	})}, logging.New(&skipped))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := empty.Run(ctx, ctx); err != nil {
		t.Fatal("a skipped pass", err)
	}
	if records := imageStoreWarnings(t, &skipped); len(records) != 1 || records["image_original_sweep_skipped"] == nil ||
		records["image_original_sweep_skipped"]["msg"] != "image original sweep skipped" {
		t.Errorf("a skipped pass logged %s", skipped.String())
	}
	if strings.Contains(skipped.String(), name) || strings.Contains(skipped.String(), root) {
		t.Fatal("the skipped pass record names a digest or a path")
	}
	if _, err := os.Lstat(filepath.Join(root, "released", name[:2], name)); err != nil {
		t.Error("a skipped pass moved the released orphan", err)
	}
}
