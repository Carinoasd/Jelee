package postgres

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/adapter/images"
	"github.com/MoYuanCN/Jelee/internal/domain"
)

// imageOriginalArea reports where a real store keeps an original:
// "originals", "released", "both" or "" when it is gone.
func imageOriginalArea(t *testing.T, root string, digest [32]byte) string {
	t.Helper()
	name := hex.EncodeToString(digest[:])
	var found []string
	for _, area := range []string{"originals", "released"} {
		info, err := os.Lstat(filepath.Join(root, area, name[:2], name))
		if err == nil && info.Mode().IsRegular() {
			found = append(found, area)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("stat stored original", err)
		}
	}
	switch len(found) {
	case 2:
		return "both"
	case 1:
		return found[0]
	}
	return ""
}

// imageOriginalAge sets the mtime of every file below one area of a real
// store to age ago.
func imageOriginalAge(t *testing.T, root, area string, age time.Duration) {
	t.Helper()
	when := time.Now().Add(-age)
	err := filepath.WalkDir(filepath.Join(root, area), func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		return os.Chtimes(name, when, when)
	})
	if err != nil {
		t.Fatal("age stored originals", err)
	}
}

// imageOriginalFiles counts the files and bytes below originals/ and
// released/ of a real store.
func imageOriginalFiles(t *testing.T, root string) (int, int64) {
	t.Helper()
	files, size := 0, int64(0)
	for _, area := range []string{"originals", "released"} {
		err := filepath.WalkDir(filepath.Join(root, area), func(_ string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			files, size = files+1, size+info.Size()
			return nil
		})
		if err != nil {
			t.Fatal("list stored originals", err)
		}
	}
	return files, size
}

// The reclamation of a real image store follows the real item_images
// references (G40.5): originals that upload, remote and embedded rows use are
// kept; a copy only a local row's digest names and an orphan are released;
// deleting the upload row, or the item of an embedded cover, releases its
// original; a row that references a released original again (a database
// restore writes rows without a put) brings it back; and only originals
// still unreferenced after a week in released/ are deleted.
func TestImageOriginalSweepFollowsReferencesPostgres(t *testing.T) {
	f, uploadItem := itemImageFixture(t)
	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := images.OpenStore(f.ctx, images.StoreOptions{Root: root, OriginalBytes: 64 << 20, VariantBytes: 16 << 20, MaxEntries: 1024})
	if err != nil {
		t.Fatal("open image store", err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	contents := map[string]string{"upload": "uploaded artwork bytes", "remote": "fetched remote artwork bytes",
		"embedded": "embedded cover bytes", "local": "library poster copied by an older version", "orphan": "bytes of an upload whose row was never written"}
	digests := make(map[string][32]byte)
	for label, content := range contents {
		digest, _, err := store.PutOriginal(f.ctx, strings.NewReader(content), 1<<20)
		if err != nil {
			t.Fatal("put original", label, err)
		}
		digests[label] = digest
	}
	content := func(label string) *domain.ItemImageContent {
		value := itemImageContent(label)
		digest := digests[label]
		value.SHA256 = append([]byte(nil), digest[:]...)
		return value
	}
	if _, err := f.s.UploadItemImage(f.ctx, f.a, domain.ItemImageInput{ItemID: uploadItem, Type: "Primary", Content: content("upload")}, false); err != nil {
		t.Fatal("upload row", err)
	}
	remote := itemImageRemote(metadataItem(t, f), domain.ImageSourceRemote, "https://art.example/remote.jpg")
	remote.Content = content("remote")
	itemImageUpsert(t, f, remote)
	embeddedItem := metadataItem(t, f)
	itemImageUpsert(t, f, domain.ItemImageInput{ItemID: embeddedItem, Type: "Primary", SourceKind: domain.ImageSourceEmbedded,
		RootID: f.registration.RootID, RelativePath: "movie/Film.mkv", Content: content("embedded")})
	local := itemImageLocal(f, metadataItem(t, f), "poster.jpg")
	local.Content = content("local")
	itemImageUpsert(t, f, local)

	sweep := func(when string) images.OriginalSweep {
		t.Helper()
		result, err := images.SweepOriginals(f.ctx, store, f.s, 24*time.Hour, 7*24*time.Hour)
		if err != nil {
			t.Fatal("sweep", when, err)
		}
		return result
	}
	check := func(when string, want map[string]string) {
		t.Helper()
		for label, area := range want {
			if got := imageOriginalArea(t, root, digests[label]); got != area {
				t.Errorf("%s: the %s original is in %q, want %q", when, label, got, area)
			}
		}
	}
	imageOriginalAge(t, root, "originals", 48*time.Hour)
	if got := sweep("first pass"); got.Released != 2 || got.Restored != 0 || got.Reclaimed != 0 {
		t.Errorf("first pass %+v", got)
	}
	check("first pass", map[string]string{"upload": "originals", "remote": "originals", "embedded": "originals", "local": "released", "orphan": "released"})

	// Deleting the upload row releases its original.
	change, err := f.s.DeleteItemImages(f.ctx, f.a, uploadItem, "Primary", 0, domain.ImageSourceUpload)
	if err != nil || len(change.Released) != 1 || change.Released[0] != digests["upload"] {
		t.Fatal("delete the upload row", err)
	}
	if got := sweep("after the delete"); got.Released != 1 {
		t.Errorf("pass after the delete %+v", got)
	}
	check("after the delete", map[string]string{"upload": "released"})

	// A row written without a put references it again: it moves back.
	again := itemImageRemote(metadataItem(t, f), domain.ImageSourceRemote, "https://art.example/restored.jpg")
	again.Content = content("upload")
	itemImageUpsert(t, f, again)
	if got := sweep("after the new reference"); got.Restored != 1 || got.Released != 0 {
		t.Errorf("pass after the new reference %+v", got)
	}
	check("after the new reference", map[string]string{"upload": "originals"})

	// Deleting the item cascades to its embedded row.
	if _, err := f.s.Pool.Exec(f.ctx, `DELETE FROM items WHERE id=$1::uuid`, embeddedItem); err != nil {
		t.Fatal(err)
	}
	if got := sweep("after the cascade"); got.Released != 1 {
		t.Errorf("pass after the cascade %+v", got)
	}
	check("after the cascade", map[string]string{"embedded": "released", "remote": "originals"})

	// Within the week nothing is deleted; after it, every unreferenced
	// released original is.
	imageOriginalAge(t, root, "released", 6*24*time.Hour)
	if got := sweep("six days later"); got.Reclaimed != 0 {
		t.Errorf("an original was deleted before a week in released/ %+v", got)
	}
	imageOriginalAge(t, root, "released", 8*24*time.Hour)
	if got := sweep("eight days later"); got.Reclaimed != 3 || got.Restored != 0 || got.Released != 0 {
		t.Errorf("reclaim pass %+v", got)
	}
	check("after the week", map[string]string{"upload": "originals", "remote": "originals", "embedded": "", "local": "", "orphan": ""})
	for _, label := range []string{"upload", "remote"} {
		object, err := store.OpenOriginal(f.ctx, digests[label], true)
		if err != nil {
			t.Fatal("open a kept original", label, err)
		}
		data, err := io.ReadAll(object)
		_ = object.Close()
		if err != nil || string(data) != contents[label] {
			t.Error("a kept original changed", label, err)
		}
	}
	files, size := imageOriginalFiles(t, root)
	if stats := store.Stats(); stats.Released != 4 || stats.Restored != 1 || stats.Reclaimed != 3 || stats.OriginalEntries != 2 || files != 2 ||
		stats.OriginalBytes != int64(len(contents["upload"])+len(contents["remote"])) || stats.OriginalBytes != size || stats.RemoveErrors != 0 {
		t.Errorf("store after the sweeps %+v; %d files, %d bytes on disk", stats, files, size)
	}
}
