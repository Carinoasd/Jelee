//go:build linux || windows

package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/adapter/images"
	"github.com/MoYuanCN/Jelee/internal/adapter/scan"
	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/jobs"
)

// seedActors stores an actors fact: from an NFO (source names the media
// file or folder source it was read from) or, with source empty, a manual
// edit without an NFO folder.
func seedActors(t *testing.T, f jobFixture, item, source string, actors []domain.NFOActor) {
	t.Helper()
	raw, err := json.Marshal(actors)
	if err != nil {
		t.Fatal(err)
	}
	fact := domain.ItemMetadataFact{Field: "actors", Value: raw, Source: "manual"}
	if source != "" {
		digest := strings.Repeat("cd", 32)
		fact.Source = "nfo"
		fact.NFOOrigin = &domain.NFOItemOrigin{SourceID: source, RootID: f.registration.RootID, Generation: 1, SHA256: digest, IdentityDigest: digest,
			Projection: domain.NFOItemActorFieldsVersion, ReadAt: time.Now().UTC().Truncate(time.Microsecond)}
	}
	tx, err := f.s.Pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if err = writeItemMetadataFact(f.ctx, tx, item, fact, time.Now().UTC()); err != nil {
		t.Fatal("seed actors fact", err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
}

// G40.1: the catalog sync records the headshot of the actor at position N
// of an item's actors fact as Profile/N: a .actors/<name>.<ext> file (Kodi
// and Jellyfin naming, spaces as underscores, any letter case) next to the
// movie, in the episode, season or series folder, and the actor's NFO
// <thumb> (a root file or an https URL, never fetched). A cast change moves
// the rows with the positions and drops the ones no actor names any more.
// An image refresh then reads the headshot files in place, and the image
// API serves them by position; listings do not advertise them as the
// item's own images.
func TestCatalogSyncIngestsCastHeadshots(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Setenv("TMPDIR", "/tmp")
	}
	f := newJobFixtureWithin(t, 4*time.Minute)
	root := syncRootPath(t, f)
	for i, name := range []string{
		"Heat (1995)/Heat (1995).mkv", "Show/Season 01/Show S01E01.mkv", "outside.jpg",
	} {
		writeSidecarFile(t, root, name, []byte{byte(i), 'x'})
	}
	for _, name := range []string{
		// Two formats of one actor: the .jpg wins over the .png.
		"Heat (1995)/.actors/Al_Pacino.jpg", "Heat (1995)/.actors/Al Pacino.png", "Heat (1995)/.actors/Robert De Niro.png",
		"Heat (1995)/.actors/val_kilmer.jpg", "Heat (1995)/.actors/Val Kilmer.JPG", "Heat (1995)/actors/judd.jpg",
		"Show/.actors/Jane_Doe.jpg", "Show/Season 01/.actors/Guest_Star.jpg",
	} {
		writeSidecarFile(t, root, name, refreshPNG(name))
	}
	before := imageChecksums(t, root)
	enableAutoSync(t, f)
	stop := startImageIngestWorker(t, f)
	defer func() { stop() }()
	f.submit(t, "cast-scan-1")
	waitJobsIdle(t, f)

	const (
		heat = "Heat (1995)/Heat (1995).mkv"
		show = "Show"
		e01  = "Show/Season 01/Show S01E01.mkv"
	)
	heatItem, showItem, episode := ingestItemAt(t, f, heat), ingestItemAt(t, f, show), ingestItemAt(t, f, e01)
	seedActors(t, f, heatItem, sourceOf(t, f, heat), []domain.NFOActor{
		{Name: "Al Pacino", Thumb: "https://images.invalid/pacino.jpg"},
		{Name: "Robert De Niro"},
		// Two files of one format name him: the slot is left alone.
		{Name: "Val Kilmer"},
		{Name: "Ashley Judd", Thumb: "actors/judd.jpg"},
		{Name: "Tom Sizemore", Thumb: "../../outside.jpg"},
	})
	// A manual cast has no NFO folder: names still find .actors files, a
	// relative thumb has nothing to resolve against.
	seedActors(t, f, showItem, "", []domain.NFOActor{{Name: "Jane Doe", Thumb: "jane.jpg"}})
	seedActors(t, f, episode, sourceOf(t, f, e01), []domain.NFOActor{{Name: "Guest Star"}, {Name: "jane doe"}})
	f.submit(t, "cast-scan-2")
	waitJobsIdle(t, f)
	want := map[string]string{
		heat + "|Profile/0/local":  "Heat (1995)/.actors/Al_Pacino.jpg",
		heat + "|Profile/0/remote": "https://images.invalid/pacino.jpg",
		heat + "|Profile/1/local":  "Heat (1995)/.actors/Robert De Niro.png",
		heat + "|Profile/3/nfo":    "Heat (1995)/actors/judd.jpg",
		show + "|Profile/0/local":  "Show/.actors/Jane_Doe.jpg",
		e01 + "|Profile/0/local":   "Show/Season 01/.actors/Guest_Star.jpg",
		e01 + "|Profile/1/local":   "Show/.actors/Jane_Doe.jpg",
	}
	got := ingestedImages(t, f)
	expectIngested(t, "cast", got, want)
	if got[heat+"|Profile/0/remote"].content {
		t.Fatal("an actor thumb URL was fetched during the sync")
	}

	// Listings do not advertise headshots as the item's own images.
	summaries, err := f.s.ItemImageSummaries(f.ctx, f.a.UserID, []string{heatItem}, domain.ItemImageSummaryGalleryMax)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range summaries[heatItem] {
		if s.Type == "Profile" {
			t.Fatal("a cast headshot was summarized as an item image")
		}
	}

	// The cast changes: rows follow the positions, the Pacino URL moves to
	// position 1 and the rows of positions no actor holds any more go.
	seedActors(t, f, heatItem, sourceOf(t, f, heat), []domain.NFOActor{{Name: "Robert De Niro"}, {Name: "Al Pacino", Thumb: "https://images.invalid/pacino.jpg"}})
	f.submit(t, "cast-scan-3")
	waitJobsIdle(t, f)
	want = map[string]string{
		heat + "|Profile/0/local":  "Heat (1995)/.actors/Robert De Niro.png",
		heat + "|Profile/1/local":  "Heat (1995)/.actors/Al_Pacino.jpg",
		heat + "|Profile/1/remote": "https://images.invalid/pacino.jpg",
		show + "|Profile/0/local":  "Show/.actors/Jane_Doe.jpg",
		e01 + "|Profile/0/local":   "Show/Season 01/.actors/Guest_Star.jpg",
		e01 + "|Profile/1/local":   "Show/.actors/Jane_Doe.jpg",
	}
	expectIngested(t, "recast", ingestedImages(t, f), want)
	stop()

	// An image refresh in the local-only mode reads every headshot file in
	// place; the image API then serves the actor at position 1.
	temp := filepath.Join(t.TempDir(), "image-work")
	if err := os.Mkdir(temp, 0o700); err != nil {
		t.Fatal(err)
	}
	processor, err := images.New(context.Background(), images.Options{TempRoot: temp, MaxConcurrent: 2, MaxImageBytes: 96 << 20, MaxSourceBytes: 16 << 20,
		MaxOutputBytes: 2 << 20, CacheBytes: 32 << 20, MaxOutputDimension: 1024, CacheEntries: 128, DefaultQuality: 85, Timeout: 15 * time.Second, CacheTTL: 300 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = processor.Shutdown(ctx)
	})
	describer, err := images.NewItemImageFileDescriber(processor)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := app.NewImageRefreshWorker(nil, f.s, 0)
	if err != nil {
		t.Fatal(err)
	}
	opts := jobs.DefaultOptions()
	opts.Workers, opts.PollInterval = 1, 100*time.Millisecond
	opts.ImageRefresh = &jobs.ImageRefreshOptions{Worker: worker.WithFileReader(describer), Repository: f.s}
	runner, err := jobs.New(f.s, scan.New(), opts, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err = runner.Start(f.ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = runner.Stop(ctx)
	}()
	if _, _, err := f.s.SubmitImageRefreshJob(f.ctx, f.a, f.registration.Library.ID, "cast-refresh", domain.JobPriorityManual, f.policy); err != nil {
		t.Fatal(err)
	}
	waitJobsIdle(t, f)
	for key, v := range ingestedImages(t, f) {
		if v.content != !strings.HasSuffix(key, "/remote") {
			t.Fatalf("after the refresh %s content=%t", key, v.content)
		}
	}
	sources, err := f.s.ResolveItemImageSources(f.ctx, f.a, heatItem, "Profile", 1)
	if err != nil || len(sources) == 0 || sources[0].RelativePath != "Heat (1995)/.actors/Al_Pacino.jpg" {
		t.Fatal("resolve the headshot at position 1", err)
	}
	result, err := processor.RenderItemImage(f.ctx, sources[0], domain.ImageRequest{Type: "Profile", Index: 1, Width: 6})
	if err != nil {
		t.Fatal("render the headshot", err)
	}
	_ = result.Body.Close()
	digest := sha256.Sum256(refreshPNG("Heat (1995)/.actors/Al_Pacino.jpg"))
	if result.ContentSHA256 != digest || !bytes.Equal(sources[0].Content.SHA256, digest[:]) {
		t.Fatal("served another file than the headshot")
	}

	after := imageChecksums(t, root)
	if len(after) != len(before) {
		t.Fatal("image files changed in number")
	}
	for name, sum := range before {
		if after[name] != sum {
			t.Fatal("image file changed", name)
		}
	}
}
