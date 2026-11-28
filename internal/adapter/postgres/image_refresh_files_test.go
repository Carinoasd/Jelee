//go:build linux || windows

package postgres

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/adapter/images"
	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
)

func (w refreshWorld) rootPath(t *testing.T) string {
	t.Helper()
	var root string
	if err := w.s.Pool.QueryRow(w.ctx, `SELECT path FROM library_roots WHERE id=$1::uuid`, w.registration.RootID).Scan(&root); err != nil {
		t.Fatal(err)
	}
	return root
}

// writeLibraryImage writes one file below the library root.
func (w refreshWorld) writeLibraryImage(t *testing.T, relative string, data []byte) {
	t.Helper()
	path := filepath.Join(w.rootPath(t), filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// fileRow inserts a library file row of a new item the way scan ingestion
// writes it: with the file size and time it observed. A missing file gets
// a made-up version.
func (w refreshWorld) fileRow(t *testing.T, kind, imageType string, index int, relative string, locked, manual bool) (item, image string) {
	t.Helper()
	item = metadataItem(t, w.jobFixture)
	size, modified := int64(1), int64(1)
	if info, err := os.Stat(filepath.Join(w.rootPath(t), filepath.FromSlash(relative))); err == nil {
		size, modified = info.Size(), info.ModTime().UnixNano()
	}
	if err := w.s.Pool.QueryRow(w.ctx, `INSERT INTO item_images(item_id,library_id,image_type,image_index,source_kind,root_id,relative_path,source_size,source_mtime_unix_nano,locked,manual)
 VALUES($1::uuid,$2::uuid,$3,$4,$5,$6::uuid,$7,$8,$9,$10,$11) RETURNING id::text`, item, w.registration.Library.ID, imageType, index, kind, w.registration.RootID, relative,
		size, modified, locked, manual).Scan(&image); err != nil {
		t.Fatal(err)
	}
	return item, image
}

func (w refreshWorld) fileWorker(t *testing.T, fetch bool) *app.ImageRefreshWorker {
	t.Helper()
	var fetcher app.ItemImageFetcher
	if fetch {
		fetcher = w.refresher
	}
	worker, err := app.NewImageRefreshWorker(fetcher, w.s, 0)
	if err != nil {
		t.Fatal(err)
	}
	describer, err := images.NewItemImageFileDescriber(w.processor)
	if err != nil {
		t.Fatal(err)
	}
	return worker.WithFileReader(describer)
}

type fileFailure struct {
	reason         string
	failures       int
	url            *string
	size, modified *int64
	wait           time.Duration
}

func (w refreshWorld) fileFailure(t *testing.T, image string) (fileFailure, bool) {
	t.Helper()
	var f fileFailure
	var seconds float64
	err := w.s.Pool.QueryRow(w.ctx, `SELECT reason,failures,remote_url,source_size,source_mtime_unix_nano,extract(epoch FROM retry_at-attempted_at)
 FROM item_image_fetch_failures WHERE image_id=$1::uuid`, image).Scan(&f.reason, &f.failures, &f.url, &f.size, &f.modified, &seconds)
	if err != nil {
		return f, false
	}
	f.wait = time.Duration(seconds * float64(time.Second))
	return f, true
}

// rowSource renders every column of a row except its content columns and
// updated_at: the part a backfill must never change.
func (w refreshWorld) rowSource(t *testing.T, image string) string {
	t.Helper()
	var value string
	if err := w.s.Pool.QueryRow(w.ctx, `SELECT (to_jsonb(g)-'content_sha256'-'width'-'height'-'format'-'byte_size'-'average_color'-'dominant_color'-'fetched_at'-'updated_at')::text
 FROM item_images g WHERE id=$1::uuid`, image).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// G40.7: an image refresh reads the library file of every unlocked,
// non-manual local and NFO row without content in place, with the decoder
// and color sampling of an upload, and fills only its content columns. It
// runs in the local-only image mode (no fetcher), never stores the bytes,
// never changes a file, records a stable failure per unreadable file without
// stopping, skips a file that no longer matches its row, and is idempotent.
func TestImageRefreshJobReadsLibraryFiles(t *testing.T) {
	w := newRefreshWorld(t)
	poster, fanart, actor := refreshPNG("local-poster"), refreshPNG("local-fanart"), refreshPNG("nfo-actor")
	w.writeLibraryImage(t, "Movie A/poster.png", poster)
	w.writeLibraryImage(t, "Movie B/fanart.png", fanart)
	w.writeLibraryImage(t, "Movie C/.actors/Jane_Doe.png", actor)
	w.writeLibraryImage(t, "Movie D/poster.jpg", []byte("this is not an image"))
	w.writeLibraryImage(t, "Movie E/poster.png", refreshPNG("changed"))
	w.writeLibraryImage(t, "Movie F/poster.png", refreshPNG("locked"))
	w.writeLibraryImage(t, "Movie G/poster.png", refreshPNG("manual"))
	w.writeLibraryImage(t, "Movie I/poster.png", refreshPNG("scan-locked"))
	_, posterRow := w.fileRow(t, domain.ImageSourceLocal, "Primary", 0, "Movie A/poster.png", false, false)
	_, fanartRow := w.fileRow(t, domain.ImageSourceLocal, "Backdrop", 2, "Movie B/fanart.png", false, false)
	_, actorRow := w.fileRow(t, domain.ImageSourceNFO, "Profile", 3, "Movie C/.actors/Jane_Doe.png", false, false)
	_, textRow := w.fileRow(t, domain.ImageSourceLocal, "Primary", 0, "Movie D/poster.jpg", false, false)
	_, missingRow := w.fileRow(t, domain.ImageSourceLocal, "Primary", 0, "Movie H/poster.jpg", false, false)
	_, changedRow := w.fileRow(t, domain.ImageSourceLocal, "Primary", 0, "Movie E/poster.png", false, false)
	_, lockedRow := w.fileRow(t, domain.ImageSourceLocal, "Primary", 0, "Movie F/poster.png", true, true)
	_, manualRow := w.fileRow(t, domain.ImageSourceLocal, "Primary", 0, "Movie G/poster.png", false, true)
	// A scan row a person locked (SetItemImageLock sets only locked): the
	// lock alone keeps it out.
	_, scanLockedRow := w.fileRow(t, domain.ImageSourceNFO, "Primary", 0, "Movie I/poster.png", true, false)
	_, remoteRow := w.remote(t, "ok-remote.png", false, false)
	// The scan recorded another version of Movie E than the one on disk.
	if _, err := w.s.Pool.Exec(w.ctx, `UPDATE item_images SET source_size=source_size+1 WHERE id=$1::uuid`, changedRow); err != nil {
		t.Fatal(err)
	}
	files := imageChecksums(t, w.rootPath(t))
	before := w.rows(t)
	sources := map[string]string{}
	for _, image := range []string{posterRow, fanartRow, actorRow} {
		sources[image] = w.rowSource(t, image)
	}

	// The default local-only image mode: no fetcher, so remote rows stay.
	stop := w.startWith(t, w.fileWorker(t, false))
	job := w.wait(t, w.submit(t, "files-1").ID)
	state := w.state(t, job.ID)
	if job.State != domain.JobSucceeded || state.Fetched != 3 || state.Failed != 2 || state.Skipped != 1 || state.Deferred != 0 {
		t.Fatalf("local-only run: job=%+v state=%+v", job, state)
	}
	if job.Progress == nil || job.Progress.Total == nil || *job.Progress.Total != 7 {
		t.Fatalf("progress total counts both kinds: %+v", job.Progress)
	}
	for image, data := range map[string][]byte{posterRow: poster, fanartRow: fanart, actorRow: actor} {
		digest := sha256.Sum256(data)
		if !bytes.Equal(w.content(t, image), digest[:]) {
			t.Fatal("row content is not its file", image)
		}
		var width, height, bytesRead int
		var format string
		var average, dominant *int
		var fetched time.Time
		if err := w.s.Pool.QueryRow(w.ctx, `SELECT width,height,format,byte_size,average_color,dominant_color,fetched_at FROM item_images WHERE id=$1::uuid`, image).
			Scan(&width, &height, &format, &bytesRead, &average, &dominant, &fetched); err != nil {
			t.Fatal(err)
		}
		if width != 12 || height != 8 || format != "png" || bytesRead != len(data) || average == nil || dominant == nil || fetched.IsZero() {
			t.Fatal("content columns", image, width, height, format, bytesRead)
		}
		// Reading in place keeps nothing in the image store.
		if w.store.HasOriginal(digest) {
			t.Fatal("a library file was copied into the store", image)
		}
		// The colors are the upload path's own sampling of the same bytes.
		uploaded, err := w.processor.IngestFetchedItemImage(w.ctx, data)
		if err != nil || *uploaded.AverageColor != *average || *uploaded.DominantColor != *dominant {
			t.Fatal("colors differ from the shared sampling", err)
		}
		if w.rowSource(t, image) != sources[image] {
			t.Fatal("a backfill changed a source column", image)
		}
	}
	if text, ok := w.fileFailure(t, textRow); !ok || text.reason != domain.ImageFetchUnsupported || text.failures != 1 || text.url != nil ||
		text.size == nil || text.modified == nil || text.wait != domain.ImageFetchPermanentRetryDelay {
		t.Fatalf("unsupported file failure: %+v %t", text, ok)
	}
	if missing, ok := w.fileFailure(t, missingRow); !ok || missing.reason != domain.ImageFetchNotFound || missing.url != nil {
		t.Fatalf("missing file failure: %+v %t", missing, ok)
	}
	if _, ok := w.fileFailure(t, changedRow); ok {
		t.Fatal("a changed file was recorded as a failure")
	}
	after := w.rows(t)
	for _, image := range []string{textRow, missingRow, changedRow, lockedRow, manualRow, scanLockedRow, remoteRow} {
		if after[image] != before[image] {
			t.Fatal("refresh rewrote a row it must not change", image)
		}
	}
	if w.origin.total() != 0 {
		t.Fatal("the local-only mode sent a request")
	}
	if got := imageChecksums(t, w.rootPath(t)); len(got) != len(files) {
		t.Fatal("library files changed in number")
	} else {
		for name, sum := range files {
			if got[name] != sum {
				t.Fatal("library file changed", name)
			}
		}
	}

	// A second run tries nothing again: failures wait for their retry time,
	// and the changed file is skipped again, from its metadata alone, until a
	// scan updates its row.
	job = w.wait(t, w.submit(t, "files-2").ID)
	if state = w.state(t, job.ID); state.Fetched != 0 || state.Failed != 0 || state.Deferred != 2 || state.Skipped != 1 {
		t.Fatalf("second run: %+v", state)
	}
	again := w.rows(t)
	for id, row := range after {
		if again[id] != row {
			t.Fatal("idempotent run changed a row", id)
		}
	}

	// The scan sees new versions of two files: the failure is pinned to the
	// old version, so both are read at once.
	w.writeLibraryImage(t, "Movie D/poster.jpg", refreshPNG("fixed"))
	for _, image := range []string{textRow, changedRow} {
		var relative string
		if err := w.s.Pool.QueryRow(w.ctx, `SELECT relative_path FROM item_images WHERE id=$1::uuid`, image).Scan(&relative); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(w.rootPath(t), filepath.FromSlash(relative)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.s.Pool.Exec(w.ctx, `UPDATE item_images SET source_size=$2,source_mtime_unix_nano=$3 WHERE id=$1::uuid`, image, info.Size(), info.ModTime().UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	job = w.wait(t, w.submit(t, "files-3").ID)
	if state = w.state(t, job.ID); state.Fetched != 2 || state.Deferred != 1 || state.Skipped != 0 {
		t.Fatalf("new file versions: %+v", state)
	}
	if _, ok := w.fileFailure(t, textRow); ok {
		t.Fatal("a read row kept its failure")
	}
	stop()

	// With remote fetching configured one job handles both kinds.
	stop = w.startWith(t, w.fileWorker(t, true))
	job = w.wait(t, w.submit(t, "files-4").ID)
	if state = w.state(t, job.ID); state.Fetched != 1 || w.origin.count("ok-remote.png") != 1 || len(w.content(t, remoteRow)) != 32 {
		t.Fatalf("mixed run: %+v", state)
	}
	stop()
}

// A lock, a manual write or a new file version that lands while a file is
// read wins: the content is not written and the result counts as skipped.
func TestImageRefreshFileResultLosesToConcurrentChange(t *testing.T) {
	w := newRefreshWorld(t)
	w.writeLibraryImage(t, "A/poster.png", refreshPNG("a"))
	w.writeLibraryImage(t, "B/poster.png", refreshPNG("b"))
	w.writeLibraryImage(t, "C/poster.png", refreshPNG("c"))
	w.writeLibraryImage(t, "D/poster.png", refreshPNG("d"))
	_, a := w.fileRow(t, domain.ImageSourceLocal, "Primary", 0, "A/poster.png", false, false)
	_, b := w.fileRow(t, domain.ImageSourceLocal, "Primary", 0, "B/poster.png", false, false)
	_, c := w.fileRow(t, domain.ImageSourceNFO, "Primary", 0, "C/poster.png", false, false)
	_, d := w.fileRow(t, domain.ImageSourceLocal, "Primary", 0, "D/poster.png", false, false)
	job := w.submit(t, "files-race")
	lease, err := w.s.ClaimJobWithCapabilities(w.ctx, "files-worker", false, time.Minute, domain.ScanCapabilities{ImageRefresh: true})
	if err != nil || lease.Job.ID != job.ID {
		t.Fatal("claim", err)
	}
	batch, err := w.s.NextImageRefreshBatch(w.ctx, lease, 10, domain.ImageRefreshScope{Local: true})
	if err != nil || len(batch) != 4 {
		t.Fatal("batch", len(batch), err)
	}
	if remote, err := w.s.NextImageRefreshBatch(w.ctx, lease, 10, domain.ImageRefreshScope{Remote: true}); err != nil || len(remote) != 0 {
		t.Fatal("remote scope returned file rows", len(remote), err)
	}
	if _, err := w.s.NextImageRefreshBatch(w.ctx, lease, 10, domain.ImageRefreshScope{}); err == nil {
		t.Fatal("empty scope accepted")
	}
	describer, err := images.NewItemImageFileDescriber(w.processor)
	if err != nil {
		t.Fatal(err)
	}
	results := make([]domain.ImageRefreshResult, len(batch))
	for i, candidate := range batch {
		if candidate.File == nil || candidate.File.RootPath != w.rootPath(t) || candidate.URL != "" {
			t.Fatal("file candidate", i)
		}
		content, err := describer.DescribeItemImageFile(w.ctx, *candidate.File)
		if err != nil {
			t.Fatal(err)
		}
		results[i] = domain.ImageRefreshResult{Candidate: candidate, Content: &content}
	}
	// Meanwhile: a person locks A and makes it manual, the scan sees a new
	// version of B, C becomes a manual row and D is locked as a scan row
	// (lock only, as SetItemImageLock does).
	if _, err := w.s.Pool.Exec(w.ctx, `UPDATE item_images SET locked=true,manual=true WHERE id=$1::uuid`, a); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Pool.Exec(w.ctx, `UPDATE item_images SET source_mtime_unix_nano=source_mtime_unix_nano+1 WHERE id=$1::uuid`, b); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Pool.Exec(w.ctx, `UPDATE item_images SET manual=true WHERE id=$1::uuid`, c); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Pool.Exec(w.ctx, `UPDATE item_images SET locked=true WHERE id=$1::uuid`, d); err != nil {
		t.Fatal(err)
	}
	if err := w.s.RecordImageRefresh(w.ctx, lease, results); err != nil {
		t.Fatal(err)
	}
	state := w.state(t, job.ID)
	if state.Fetched != 0 || state.Skipped != 4 {
		t.Fatalf("concurrent changes: %+v", state)
	}
	for _, image := range []string{a, b, c, d} {
		if w.content(t, image) != nil {
			t.Fatal("content written over a concurrent change", image)
		}
	}
}

// Schema 116 (G40.1, G40.7): Profile holds a gallery of cast headshots and a
// file read failure is pinned to the file version. Downgrading drops the
// scan-written headshots and the file failures, keeps remote failures and
// read content, and refuses while a person's headshot choice exists.
func TestItemImageFilesAndProfilesMigrationRoundTrip(t *testing.T) {
	f, item := itemImageFixture(t)
	mtime, size := int64(1_700_000_000_000_000_000), int64(2048)
	headshot := domain.ItemImageInput{ItemID: item, Type: "Profile", Index: 5, SourceKind: domain.ImageSourceLocal, RootID: f.registration.RootID,
		RelativePath: "movie/.actors/Jane_Doe.jpg", SourceModifiedUnixNano: &mtime, SourceSize: &size}
	itemImageUpsert(t, f, headshot)
	read := itemImageLocal(f, item, "poster.jpg")
	read.Content = itemImageContent("read")
	itemImageUpsert(t, f, read)
	remote := itemImageRemote(item, domain.ImageSourceRemote, "https://art.example/a.png")
	itemImageUpsert(t, f, remote)
	ids := map[string]string{}
	rows, err := f.s.Pool.Query(f.ctx, `SELECT image_type||'/'||source_kind,id::text FROM item_images WHERE item_id=$1::uuid`, item)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			t.Fatal(err)
		}
		ids[key] = id
	}
	rows.Close()
	if _, err := f.s.Pool.Exec(f.ctx, `INSERT INTO item_image_fetch_failures(image_id,source_size,source_mtime_unix_nano,failures,reason,attempted_at,retry_at) VALUES($1::uuid,1,1,1,'unsupported',now(),now())`, ids["Profile/local"]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Pool.Exec(f.ctx, `INSERT INTO item_image_fetch_failures(image_id,remote_url,failures,reason,attempted_at,retry_at) VALUES($1::uuid,'https://art.example/a.png',1,'timeout',now(),now())`, ids["Primary/remote"]); err != nil {
		t.Fatal(err)
	}
	// Exactly one pin.
	for _, bad := range []string{
		`INSERT INTO item_image_fetch_failures(image_id,remote_url,source_size,source_mtime_unix_nano,failures,reason,attempted_at,retry_at) VALUES($1::uuid,'https://art.example/a.png',1,1,1,'timeout',now(),now())`,
		`INSERT INTO item_image_fetch_failures(image_id,failures,reason,attempted_at,retry_at) VALUES($1::uuid,1,'timeout',now(),now())`,
		`INSERT INTO item_image_fetch_failures(image_id,source_size,failures,reason,attempted_at,retry_at) VALUES($1::uuid,1,1,'timeout',now(),now())`,
	} {
		if _, err := f.s.Pool.Exec(f.ctx, bad, ids["Primary/local"]); itemImageSQLState(err) != "23514" {
			t.Fatal("failure pin accepted", err)
		}
	}
	if _, err := f.s.Pool.Exec(f.ctx, `INSERT INTO item_images(item_id,library_id,image_type,image_index,source_kind,remote_url) VALUES($1::uuid,$2::uuid,'Logo',1,'remote','https://art.example/l.png')`, item, f.registration.Library.ID); itemImageSQLState(err) != "23514" {
		t.Fatal("a single type accepted an index", err)
	}

	// Position 0: the scan writes headshots there too (local and remote),
	// while a manual or uploaded Profile/0 was legal before this schema.
	other, third := metadataItem(t, f), metadataItem(t, f)
	first := headshot
	first.ItemID, first.Index = other, 0
	itemImageUpsert(t, f, first)
	itemImageUpsert(t, f, domain.ItemImageInput{ItemID: other, Type: "Profile", SourceKind: domain.ImageSourceRemote, RemoteURL: "https://art.example/p0.png"})
	itemImageUpsert(t, f, domain.ItemImageInput{ItemID: other, Type: "Profile", SourceKind: domain.ImageSourceUpload, Content: itemImageContent("upload-0"), Manual: true, Locked: true})
	itemImageUpsert(t, f, domain.ItemImageInput{ItemID: third, Type: "Profile", SourceKind: domain.ImageSourceNFO, RootID: f.registration.RootID,
		RelativePath: "movie/profile.jpg", Manual: true})

	version := downgradeAboveMigration(t, f, "item_image_files_and_profiles")
	jobMetricMigration(t, f, "down", previousMigration(t, version))
	var kept string
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT string_agg(source_kind||'/'||image_index||'/'||manual||'/'||locked,',' ORDER BY source_kind) FROM item_images WHERE image_type='Profile'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != "nfo/0/true/false,upload/0/true/true" {
		t.Fatal("downgrade kept or dropped the wrong headshots:", kept)
	}
	if _, err := f.s.Pool.Exec(f.ctx, `DELETE FROM item_images WHERE image_type='Profile'`); err != nil {
		t.Fatal(err)
	}
	var headshots, fileFailures, remoteFailures int
	var content []byte
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM item_images WHERE image_type='Profile'),
 (SELECT count(*) FROM item_image_fetch_failures WHERE image_id=$1::uuid),(SELECT count(*) FROM item_image_fetch_failures WHERE image_id=$2::uuid),
 (SELECT content_sha256 FROM item_images WHERE id=$3::uuid)`, ids["Profile/local"], ids["Primary/remote"], ids["Primary/local"]).Scan(&headshots, &fileFailures, &remoteFailures, &content); err != nil {
		t.Fatal(err)
	}
	if headshots != 0 || fileFailures != 0 || remoteFailures != 1 || !bytes.Equal(content, itemImageDigest("read")) {
		t.Fatal("downgrade", headshots, fileFailures, remoteFailures)
	}
	if _, err := f.s.Pool.Exec(f.ctx, `INSERT INTO item_images(item_id,library_id,image_type,image_index,source_kind,remote_url) VALUES($1::uuid,$2::uuid,'Profile',1,'remote','https://art.example/p.png')`, item, f.registration.Library.ID); itemImageSQLState(err) != "23514" {
		t.Fatal("schema below 116 accepted a Profile gallery", err)
	}
	jobMetricMigration(t, f, "up", SchemaVersion)
	itemImageUpsert(t, f, headshot)

	// A person's headshot choice blocks the downgrade.
	manual := headshot
	manual.Index, manual.SourceKind, manual.RootID, manual.RelativePath, manual.SourceModifiedUnixNano, manual.SourceSize = 6, domain.ImageSourceUpload, "", "", nil, nil
	manual.Content, manual.Manual, manual.Locked = itemImageContent("upload"), true, true
	itemImageUpsert(t, f, manual)
	refuseRetainedDowngrade(t, f, "item_image_files_and_profiles", "a chosen cast headshot was downgraded")
}
