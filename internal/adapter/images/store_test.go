package images

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

type storeFixture struct {
	base, media, root string
}

func newStoreFixture(t *testing.T) storeFixture {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("private store directories are supported on Linux and Windows only")
	}
	base := imageSourceTestBase(t)
	fixture := storeFixture{base: base, media: filepath.Join(base, "media"), root: filepath.Join(base, "store")}
	for _, directory := range []string{fixture.media, fixture.root} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal("create store fixture")
		}
	}
	return fixture
}

func (f storeFixture) options(original, variant int64, entries int) StoreOptions {
	return StoreOptions{Root: f.root, MediaRoots: []string{f.media}, OriginalBytes: original, VariantBytes: variant, MaxEntries: entries}
}

func openTestStore(t *testing.T, options StoreOptions) *Store {
	t.Helper()
	store, err := openStore(context.Background(), options)
	if err != nil {
		t.Fatal("open store", err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	return store
}

// storeFiles lists every regular file below root, relative and slash-separated.
func storeFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			relative, _ := filepath.Rel(root, name)
			files = append(files, filepath.ToSlash(relative))
		}
		return nil
	})
	if err != nil {
		t.Fatal("walk store", err)
	}
	slices.Sort(files)
	return files
}

func storeRead(t *testing.T, object *StoreObject) []byte {
	t.Helper()
	data, err := io.ReadAll(object)
	if err != nil {
		t.Fatal("read stored object", err)
	}
	if int64(len(data)) != object.Size() {
		t.Fatal("stored object size mismatch")
	}
	if err := object.Close(); err != nil {
		t.Fatal("close stored object", err)
	}
	return data
}

// storeVariantPath names a variant in the store's live generation.
func storeVariantPath(store *Store, source, variant [32]byte) string {
	return "variants/" + storeGenerationName(store.generation.Load()) + "/" + hex.EncodeToString(source[:]) + "/" + hex.EncodeToString(variant[:])
}

func TestStoreOriginalsAreContentAddressedAndDeduplicated(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	content := bytes.Repeat([]byte("poster"), 1000)
	digest, size, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20)
	if err != nil || size != int64(len(content)) || digest != sha256.Sum256(content) {
		t.Fatal("original put", err, size)
	}
	again, _, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20)
	if err != nil || again != digest {
		t.Fatal("duplicate original", err)
	}
	name := hex.EncodeToString(digest[:])
	if files := storeFiles(t, fixture.root); !slices.Equal(files, []string{"originals/" + name[:2] + "/" + name}) {
		t.Fatal("unexpected store layout", files)
	}
	info, err := os.Stat(filepath.Join(fixture.root, "originals", name[:2], name))
	if err != nil || info.Mode().Perm() != 0600 && runtime.GOOS == "linux" {
		t.Fatal("original is not private", err)
	}
	object, err := store.OpenOriginal(context.Background(), digest, true)
	if err != nil || !bytes.Equal(storeRead(t, object), content) {
		t.Fatal("original round trip", err)
	}
	stats := store.Stats()
	if stats.Deduplicated != 1 || stats.OriginalEntries != 1 || stats.OriginalBytes != int64(len(content)) || stats.OriginalHits != 1 {
		t.Fatalf("original stats %+v", stats)
	}
	if _, err := store.OpenOriginal(context.Background(), [32]byte{1}, false); !errors.Is(err, domain.ErrNotFound) || store.Stats().OriginalMisses != 1 {
		t.Fatal("absent original was not a miss", err)
	}
}

func TestStoreVariantsRoundTripAndKeysBindParameters(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	source := sha256.Sum256([]byte("source"))
	small, large := StoreVariantKey("primary-v1", "jpeg", 320, 480, 85), StoreVariantKey("primary-v1", "jpeg", 640, 960, 85)
	for _, other := range [][32]byte{StoreVariantKey("primary-v1", "webp", 320, 480, 85), StoreVariantKey("primary-v1", "jpeg", 320, 480, 90), StoreVariantKey("primary-v2", "jpeg", 320, 480, 85)} {
		if other == small {
			t.Fatal("variant key ignores a parameter")
		}
	}
	if size, err := store.PutVariant(context.Background(), source, small, bytes.NewReader([]byte("small")), 1024); err != nil || size != 5 {
		t.Fatal("variant put", err)
	}
	if _, err := store.PutVariant(context.Background(), source, large, bytes.NewReader([]byte("large!")), 1024); err != nil {
		t.Fatal("second variant put", err)
	}
	object, err := store.OpenVariant(context.Background(), source, small)
	if err != nil || !bytes.Equal(storeRead(t, object), []byte("small")) {
		t.Fatal("variant round trip", err)
	}
	files := storeFiles(t, fixture.root)
	if !slices.Equal(files, []string{storeVariantPath(store, source, large), storeVariantPath(store, source, small)}) && !slices.Equal(files, []string{storeVariantPath(store, source, small), storeVariantPath(store, source, large)}) {
		t.Fatal("unexpected variant layout", files)
	}
	if store.Stats().VariantBytes != 2*storeHeaderBytes+11 {
		t.Fatal("variant bytes include the header", store.Stats())
	}
}

type failingReader struct {
	data []byte
	err  error
	read func()
}

func (r *failingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if r.read != nil {
		r.read()
	}
	return n, nil
}

func TestStoreInterruptedWritesLeaveNoPartialObject(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	source := sha256.Sum256([]byte("source"))
	key := StoreVariantKey("primary-v1", "jpeg", 1, 1, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cases := map[string]struct {
		want error
		run  func() error
	}{
		"reader error": {domain.ErrImageUnavailable, func() error {
			_, err := store.PutVariant(context.Background(), source, key, &failingReader{data: make([]byte, 64<<10), err: io.ErrUnexpectedEOF}, 1<<19)
			return err
		}},
		"cancel during copy": {context.Canceled, func() error {
			reader := &failingReader{data: make([]byte, 128<<10), err: io.EOF, read: cancel}
			_, err := store.PutVariant(ctx, source, key, reader, 1<<19)
			return err
		}},
		"over limit": {domain.ErrImageTooLarge, func() error {
			_, _, err := store.PutOriginal(context.Background(), bytes.NewReader(make([]byte, 2049)), 2048)
			return err
		}},
		"empty": {domain.ErrInvalid, func() error {
			_, _, err := store.PutOriginal(context.Background(), bytes.NewReader(nil), 2048)
			return err
		}},
		"fsync failure": {domain.ErrImageUnavailable, func() error {
			store.syncFile = func(*os.File) error { return errors.New("injected fsync failure") }
			defer func() { store.syncFile = (*os.File).Sync }()
			_, _, err := store.PutOriginal(context.Background(), bytes.NewReader([]byte("never durable")), 2048)
			return err
		}},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			if err := test.run(); !errors.Is(err, test.want) {
				t.Fatal("interrupted write result", err)
			}
			if files := storeFiles(t, fixture.root); len(files) != 0 {
				t.Fatal("interrupted write left files", files)
			}
			if stats := store.Stats(); stats.OriginalEntries != 0 || stats.VariantEntries != 0 || stats.OriginalBytes != 0 || stats.VariantBytes != 0 {
				t.Fatalf("interrupted write was indexed %+v", stats)
			}
		})
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("cancellation case did not run")
	}
}

func TestStoreStartupRemovesOnlyOwnLeftovers(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	source := sha256.Sum256([]byte("source"))
	sourceName := hex.EncodeToString(source[:])
	trash := filepath.Join(fixture.root, "tmp", "trash-"+sourceName[:32])
	if err := os.MkdirAll(filepath.Join(trash, sourceName), 0700); err != nil {
		t.Fatal(err)
	}
	owned := []string{filepath.Join("tmp", "put-"+sourceName[:32]+".partial"), filepath.Join("tmp", "trash-"+sourceName[:32], sourceName, sourceName)}
	foreign := []string{filepath.Join("tmp", "notes.txt"), filepath.Join("tmp", "put-not-hex.partial"), filepath.Join("originals", "operator.jpg"), filepath.Join("variants", "README")}
	for _, name := range append(slices.Clone(owned), foreign...) {
		if err := os.WriteFile(filepath.Join(fixture.root, name), []byte("half written"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reopened := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	files := storeFiles(t, fixture.root)
	for _, name := range owned {
		if slices.Contains(files, filepath.ToSlash(name)) {
			t.Fatal("stale owned file kept", name)
		}
	}
	for _, name := range foreign {
		if !slices.Contains(files, filepath.ToSlash(name)) {
			t.Fatal("foreign file removed", name)
		}
	}
	if _, err := os.Stat(trash); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("detached tree kept", err)
	}
	if stats := reopened.Stats(); stats.Foreign < uint64(len(foreign)) || stats.OriginalEntries != 0 || stats.VariantEntries != 0 {
		t.Fatalf("foreign files were accounted as objects %+v", stats)
	}
}

func storeCorrupt(t *testing.T, name string, change func([]byte) []byte) {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, change(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestStoreCorruptObjectsMissAndRebuild(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	source := sha256.Sum256([]byte("source"))
	content := []byte("encoded variant bytes")
	for name, change := range map[string]func([]byte) []byte{
		"payload bit": func(data []byte) []byte { data[len(data)-1] ^= 1; return data },
		"truncated":   func(data []byte) []byte { return data[:len(data)-3] },
		"header":      func(data []byte) []byte { data[0] = 'X'; return data },
		"length":      func(data []byte) []byte { data[len(storeHeaderMagic)+7]++; return data },
	} {
		t.Run(name, func(t *testing.T) {
			key := StoreVariantKey("primary-v1", name, 1, 1, 1)
			if _, err := store.PutVariant(context.Background(), source, key, bytes.NewReader(content), 1024); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(fixture.root, filepath.FromSlash(storeVariantPath(store, source, key)))
			storeCorrupt(t, path, change)
			before := store.Stats().Corrupt
			if _, err := store.OpenVariant(context.Background(), source, key); !errors.Is(err, domain.ErrNotFound) {
				t.Fatal("corrupt variant served", err)
			}
			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) || store.Stats().Corrupt != before+1 {
				t.Fatal("corrupt variant kept", err)
			}
			if _, err := store.PutVariant(context.Background(), source, key, bytes.NewReader(content), 1024); err != nil {
				t.Fatal("rebuild", err)
			}
			object, err := store.OpenVariant(context.Background(), source, key)
			if err != nil || !bytes.Equal(storeRead(t, object), content) {
				t.Fatal("rebuilt variant", err)
			}
		})
	}
	original := bytes.Repeat([]byte{7}, 4096)
	digest, _, err := store.PutOriginal(context.Background(), bytes.NewReader(original), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	name := hex.EncodeToString(digest[:])
	path := filepath.Join(fixture.root, "originals", name[:2], name)
	storeCorrupt(t, path, func(data []byte) []byte { data[10] ^= 1; return data })
	// Size-only checks cannot see a same-length change; verification can.
	object, err := store.OpenOriginal(context.Background(), digest, false)
	if err != nil {
		t.Fatal("size check rejected an intact length", err)
	}
	_ = object.Close()
	if _, err := store.OpenOriginal(context.Background(), digest, true); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("verified open served a corrupt original", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("corrupt original stayed under its name", err)
	}
	// Originals are irreplaceable: the damaged copy is kept for inspection.
	if quarantine := storeQuarantined(t, fixture.root, digest); len(quarantine) != 1 {
		t.Fatal("corrupt original was not quarantined", quarantine)
	}
	if _, _, err := store.PutOriginal(context.Background(), bytes.NewReader(original), 1<<20); err != nil {
		t.Fatal(err)
	}
	// Originals have no index, so no expected size: only verification, which
	// every production read asks for, sees a truncation.
	storeCorrupt(t, path, func(data []byte) []byte { return data[:100] })
	if _, err := store.OpenOriginal(context.Background(), digest, true); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("truncated original served", err)
	}
	// After a restart the index takes sizes from disk; the content hash still
	// catches a variant damaged while the process was down.
	key := StoreVariantKey("primary-v1", "restart", 1, 1, 1)
	if _, err := store.PutVariant(context.Background(), source, key, bytes.NewReader(content), 1024); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	storeCorrupt(t, filepath.Join(fixture.root, filepath.FromSlash(storeVariantPath(store, source, key))), func(data []byte) []byte { data[len(data)-1] ^= 1; return data })
	reopened := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	if _, err := reopened.OpenVariant(context.Background(), source, key); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("corrupt variant served after restart", err)
	}
}

type storeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *storeClock) advance() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(2 * storeTouchInterval)
	return c.now
}

func (c *storeClock) get() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func TestStoreEvictsLeastRecentlyUsedWithinBounds(t *testing.T) {
	fixture := newStoreFixture(t)
	object := storeHeaderBytes + 10
	store := openTestStore(t, fixture.options(1<<20, 3*object, 16))
	clock := &storeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	store.now = clock.get
	source := sha256.Sum256([]byte("source"))
	keys := [4][32]byte{}
	put := func(index int) {
		clock.advance()
		keys[index] = StoreVariantKey("primary-v1", "jpeg", index+1, 1, 85)
		if _, err := store.PutVariant(context.Background(), source, keys[index], bytes.NewReader(bytes.Repeat([]byte{byte(index)}, 10)), 10); err != nil {
			t.Fatal(err)
		}
	}
	put(0)
	put(1)
	put(2)
	clock.advance()
	held, err := store.OpenVariant(context.Background(), source, keys[0])
	if err != nil {
		t.Fatal(err)
	}
	put(3) // Key 1 is now least recently used.
	if _, err := store.OpenVariant(context.Background(), source, keys[1]); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("least recently used variant kept", err)
	}
	if _, err := os.Stat(filepath.Join(fixture.root, filepath.FromSlash(storeVariantPath(store, source, keys[1])))); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("evicted file kept", err)
	}
	if !bytes.Equal(storeRead(t, held), bytes.Repeat([]byte{0}, 10)) {
		t.Fatal("held object changed")
	}
	stats := store.Stats()
	if stats.VariantEntries != 3 || stats.VariantBytes != 3*object || stats.Evictions != 1 {
		t.Fatalf("eviction accounting %+v", stats)
	}
	if _, err := store.PutVariant(context.Background(), source, keys[1], bytes.NewReader(make([]byte, 3*object)), 3*object); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal("object larger than the class limit accepted", err)
	}
	// Recency survives restart through mtime: key 0 was touched after key 2.
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	reopened := openTestStore(t, fixture.options(1<<20, 2*object, 16))
	for index, kept := range []bool{true, false, false, true} {
		object, err := reopened.OpenVariant(context.Background(), source, keys[index])
		if kept != (err == nil) {
			t.Fatal("restart eviction order", index, err)
		}
		if err == nil {
			_ = object.Close()
		}
	}
}

func TestStoreEntryBoundIsIndependentOfBytes(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 2))
	clock := &storeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	store.now = clock.get
	source := sha256.Sum256([]byte("source"))
	var keys [][32]byte
	for index := range 3 {
		clock.advance()
		key := StoreVariantKey("primary-v1", "jpeg", index+1, 1, 85)
		if _, err := store.PutVariant(context.Background(), source, key, bytes.NewReader([]byte{byte(index)}), 16); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if stats := store.Stats(); stats.VariantEntries != 2 || stats.Evictions != 1 || len(storeFiles(t, fixture.root)) != 2 {
		t.Fatalf("entry bound %+v", stats)
	}
	if _, err := store.OpenVariant(context.Background(), source, keys[0]); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("oldest variant kept", err)
	}
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A rebuild with a smaller bound keeps memory at the bound and removes
	// the oldest variant files instead of indexing the whole tree.
	reopened := openTestStore(t, fixture.options(1<<20, 1<<20, 1))
	if stats := reopened.Stats(); stats.VariantEntries != 1 || len(storeFiles(t, fixture.root)) != 1 {
		t.Fatalf("rebuild bound %+v", stats)
	}
	if got, err := storeVariantContent(t, reopened, source, keys[2]); err != nil || got != string([]byte{2}) {
		t.Fatal("the newest variant was not the one kept", err)
	}
}

func TestStoreClearVariantsKeepsOriginalsAndRebuilds(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	digest, _, err := store.PutOriginal(context.Background(), bytes.NewReader([]byte("original")), 1024)
	if err != nil {
		t.Fatal(err)
	}
	key := StoreVariantKey("primary-v1", "jpeg", 1, 1, 85)
	if _, err := store.PutVariant(context.Background(), digest, key, bytes.NewReader([]byte("variant")), 1024); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(fixture.root, filepath.Dir(filepath.FromSlash(storeVariantPath(store, digest, key))), "operator-note")
	if err := os.WriteFile(foreign, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	held, err := store.OpenVariant(context.Background(), digest, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ClearVariants(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Clearing removes the file under the reader on every platform: os.Root
	// opens with FILE_SHARE_DELETE and removes with POSIX semantics on NTFS.
	if !bytes.Equal(storeRead(t, held), []byte("variant")) {
		t.Fatal("held variant changed during clear")
	}
	if _, err := store.OpenVariant(context.Background(), digest, key); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("cleared variant served", err)
	}
	object, err := store.OpenOriginal(context.Background(), digest, true)
	if err != nil || !bytes.Equal(storeRead(t, object), []byte("original")) {
		t.Fatal("clear touched originals", err)
	}
	files := storeFiles(t, fixture.root)
	name := hex.EncodeToString(digest[:])
	if len(files) != 2 || files[0] != "originals/"+name[:2]+"/"+name || filepath.Base(files[1]) != "operator-note" {
		t.Fatal("clear removed a foreign file or kept a variant", files)
	}
	if stats := store.Stats(); stats.VariantEntries != 0 || stats.VariantBytes != 0 || stats.Cleared != 1 {
		t.Fatalf("clear accounting %+v", stats)
	}
	if _, err := store.PutVariant(context.Background(), digest, key, bytes.NewReader([]byte("variant")), 1024); err != nil {
		t.Fatal("rebuild after clear", err)
	}
	object, err = store.OpenVariant(context.Background(), digest, key)
	if err != nil || !bytes.Equal(storeRead(t, object), []byte("variant")) {
		t.Fatal("rebuilt variant", err)
	}
	// Removing the whole variants directory while stopped is also safe.
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(fixture.root, "variants")); err != nil {
		t.Fatal(err)
	}
	reopened := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	if stats := reopened.Stats(); stats.OriginalEntries != 1 || stats.VariantEntries != 0 {
		t.Fatalf("restart after manual clear %+v", stats)
	}
}

func TestStoreRejectsUnsafeRoots(t *testing.T) {
	fixture := newStoreFixture(t)
	nested := filepath.Join(fixture.media, "store")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	cases := map[string]StoreOptions{
		"inside media":   {Root: nested, MediaRoots: []string{fixture.media}},
		"equal to media": {Root: fixture.media, MediaRoots: []string{fixture.media}},
		"media inside":   {Root: fixture.base, MediaRoots: []string{fixture.media}},
		"second media":   {Root: fixture.root, MediaRoots: []string{filepath.Join(fixture.base, "other"), filepath.Join(fixture.root, "library")}},
		"missing":        {Root: filepath.Join(fixture.base, "missing"), MediaRoots: []string{fixture.media}},
		"relative":       {Root: "store", MediaRoots: []string{fixture.media}},
	}
	if runtime.GOOS == "linux" {
		alias, aliasParent := filepath.Join(fixture.base, "alias"), filepath.Join(fixture.base, "parent-alias")
		if os.Symlink(fixture.root, alias) != nil || os.Symlink(fixture.base, aliasParent) != nil {
			t.Fatal("create symlink fixture")
		}
		cases["symlink alias"] = StoreOptions{Root: alias, MediaRoots: []string{fixture.media}}
		cases["symlink ancestor"] = StoreOptions{Root: filepath.Join(aliasParent, "store"), MediaRoots: []string{fixture.media}}
		// A media root reached through a symlink is compared by its target.
		mediaAlias := filepath.Join(fixture.base, "media-alias")
		if os.Symlink(fixture.root, mediaAlias) != nil {
			t.Fatal("create media symlink fixture")
		}
		cases["media symlink to store"] = StoreOptions{Root: fixture.root, MediaRoots: []string{mediaAlias}}
		shared := filepath.Join(fixture.base, "shared")
		if os.Mkdir(shared, 0700) != nil || os.Chmod(shared, 0750) != nil {
			t.Fatal("create shared fixture")
		}
		cases["group readable"] = StoreOptions{Root: shared, MediaRoots: []string{fixture.media}}
		linked := filepath.Join(fixture.base, "linked")
		if os.Mkdir(linked, 0700) != nil || os.Symlink(fixture.media, filepath.Join(linked, "variants")) != nil {
			t.Fatal("create linked fixture")
		}
		cases["symlinked subdirectory"] = StoreOptions{Root: linked, MediaRoots: []string{filepath.Join(fixture.base, "other")}}
		open := filepath.Join(fixture.base, "open-sub")
		if os.MkdirAll(filepath.Join(open, "originals"), 0700) != nil || os.Chmod(filepath.Join(open, "originals"), 0755) != nil {
			t.Fatal("create open subdirectory fixture")
		}
		cases["shared subdirectory"] = StoreOptions{Root: open, MediaRoots: []string{filepath.Join(fixture.base, "other")}}
	}
	for name, options := range cases {
		t.Run(name, func(t *testing.T) {
			options.OriginalBytes, options.VariantBytes, options.MaxEntries = 1<<20, 1<<20, 16
			if store, err := openStore(context.Background(), options); err == nil {
				_ = store.Close(context.Background())
				t.Fatal("unsafe store root accepted")
			}
		})
	}
	if _, err := os.Stat(filepath.Join(fixture.media, "variants")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("store wrote through a media symlink", err)
	}
	for name, options := range map[string]StoreOptions{
		"public small originals": fixture.options(1<<20, 16<<20, 1024),
		"public small variants":  fixture.options(64<<20, 1<<20, 1024),
		"public small index":     fixture.options(64<<20, 16<<20, 16),
	} {
		if _, err := OpenStore(context.Background(), options); !errors.Is(err, domain.ErrInvalid) {
			t.Fatal("public bounds", name, err)
		}
	}
	// A fresh installation has no library roots yet; later roots are checked
	// with CheckMediaRoot on every request that reads them.
	empty, err := OpenStore(context.Background(), StoreOptions{Root: fixture.root, OriginalBytes: 64 << 20, VariantBytes: 16 << 20, MaxEntries: 1024})
	if err != nil || empty.CheckMediaRoot(fixture.base) == nil {
		t.Fatal("store without media roots", err)
	}
	if err := empty.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(context.Background(), fixture.options(64<<20, 16<<20, 1024))
	if err != nil {
		t.Fatal("valid public store", err)
	}
	defer store.Close(context.Background())
	if store.CheckMediaRoot(fixture.base) == nil || store.CheckMediaRoot(filepath.Join(fixture.root, "x")) == nil || store.CheckMediaRoot(fixture.media) != nil {
		t.Fatal("later media root overlap check")
	}
}

func TestStoreConcurrentWritersKeepOneCopy(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	content := bytes.Repeat([]byte("concurrent"), 4096)
	source := sha256.Sum256(content)
	key := StoreVariantKey("primary-v1", "jpeg", 1, 1, 85)
	const writers = 16
	var wait sync.WaitGroup
	errs := make(chan error, 3*writers)
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				object, err := store.OpenVariant(context.Background(), source, key)
				if errors.Is(err, domain.ErrNotFound) {
					continue
				}
				if err != nil {
					errs <- err
					return
				}
				data, err := io.ReadAll(object)
				_ = object.Close()
				if err != nil || !bytes.Equal(data, content) {
					errs <- errors.New("reader saw a partial variant")
					return
				}
			}
		}()
	}
	for range writers {
		wait.Add(2)
		go func() {
			defer wait.Done()
			if _, err := store.PutVariant(context.Background(), source, key, bytes.NewReader(content), 1<<19); err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wait.Done()
			if digest, _, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20); err != nil || digest != source {
				errs <- errors.New("concurrent original put failed")
			}
		}()
	}
	wait.Wait()
	close(stop)
	readers.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	name := hex.EncodeToString(source[:])
	want := []string{"originals/" + name[:2] + "/" + name, storeVariantPath(store, source, key)}
	if files := storeFiles(t, fixture.root); !slices.Equal(files, want) {
		t.Fatal("concurrent writers left extra files", files)
	}
	stats := store.Stats()
	if stats.OriginalEntries != 1 || stats.VariantEntries != 1 || stats.Deduplicated != 2*writers-2 {
		t.Fatalf("concurrent accounting %+v", stats)
	}
	store.mu.Lock()
	locks := len(store.locks)
	store.mu.Unlock()
	if locks != 0 {
		t.Fatal("key locks leaked", locks)
	}
}

func TestStoreCancellationAndClose(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	source, key := sha256.Sum256([]byte("source")), StoreVariantKey("primary-v1", "jpeg", 1, 1, 85)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.PutVariant(cancelled, source, key, bytes.NewReader([]byte("x")), 16); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled put", err)
	}
	if _, _, err := store.PutOriginal(cancelled, bytes.NewReader([]byte("x")), 16); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled original put", err)
	}
	if _, err := store.OpenOriginal(cancelled, source, true); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled open", err)
	}
	if err := store.ClearVariants(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled clear", err)
	}
	// A writer waiting behind the same key can give up.
	unlock, err := store.lockKey(context.Background(), storeKey{class: storeVariants, source: source, variant: key})
	if err != nil {
		t.Fatal(err)
	}
	waiting, stopWaiting := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stopWaiting()
	if _, err := store.PutVariant(waiting, source, key, bytes.NewReader([]byte("x")), 16); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("waiting writer was not cancelled", err)
	}
	// Close waits for the in-flight operation that holds the key.
	entered := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		close(entered)
		_, err := store.PutVariant(context.Background(), source, key, bytes.NewReader([]byte("late")), 16)
		finished <- err
	}()
	<-entered
	for {
		store.mu.Lock()
		active := store.active
		store.mu.Unlock()
		if active == 1 {
			break
		}
		runtime.Gosched()
	}
	short, stopShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stopShort()
	if err := store.Close(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("close did not wait for an active writer", err)
	}
	unlock()
	if err := <-finished; err != nil {
		t.Fatal("in-flight writer failed", err)
	}
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenVariant(context.Background(), source, key); !errors.Is(err, domain.ErrImageUnavailable) {
		t.Fatal("closed store served", err)
	}
	if files := storeFiles(t, filepath.Join(fixture.root, "tmp")); len(files) != 0 {
		t.Fatal("cancelled writes left staging files", files)
	}
}

func TestStoreConcurrentEvictionAndClearStayConsistent(t *testing.T) {
	storeConcurrentEvictionAndClear(t, nil)
}

// Directory renames are refused as on Windows while readers hold variants.
func TestStoreConcurrentEvictionAndClearUnderWindowsRules(t *testing.T) {
	storeConcurrentEvictionAndClear(t, newStoreWindowsRules().install)
}

func storeConcurrentEvictionAndClear(t *testing.T, configure func(*Store)) {
	fixture := newStoreFixture(t)
	object := storeHeaderBytes + 64
	store, err := openStoreWith(context.Background(), fixture.options(1<<20, 8*object, 6), configure)
	if err != nil {
		t.Fatal("open store", err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	sources := [3][32]byte{{1}, {2}, {3}}
	var wait sync.WaitGroup
	errs := make(chan error, 64)
	for worker := range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for step := range 60 {
				source := sources[(worker+step)%len(sources)]
				key := StoreVariantKey("primary-v1", "jpeg", step%10, worker%3, 85)
				payload := bytes.Repeat([]byte{byte(step % 10), byte(worker % 3)}, 32)
				if _, err := store.PutVariant(context.Background(), source, key, bytes.NewReader(payload), 64); err != nil {
					errs <- err
					return
				}
				if object, err := store.OpenVariant(context.Background(), source, key); err == nil {
					data, readErr := io.ReadAll(object)
					_ = object.Close()
					if readErr != nil || !bytes.Equal(data, payload) {
						errs <- errors.New("reader saw wrong variant bytes")
						return
					}
				} else if !errors.Is(err, domain.ErrNotFound) {
					errs <- err
					return
				}
				if worker == 0 && step%15 == 0 {
					if err := store.ClearVariants(context.Background()); err != nil {
						errs <- err
						return
					}
				}
			}
		}()
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	files := storeFiles(t, fixture.root)
	store.mu.Lock()
	indexed := len(store.variants.entries)
	bytesIndexed := store.variants.bytes
	for key := range store.variants.entries {
		if !slices.Contains(files, storeVariantPath(store, key.source, key.variant)) {
			t.Error("indexed variant missing on disk")
		}
	}
	store.mu.Unlock()
	if len(files) != indexed || bytesIndexed != int64(indexed)*object || indexed > 6 || bytesIndexed > 8*object {
		t.Fatal("store and index diverged", files, indexed, bytesIndexed)
	}
}

func TestProcessorStoreStatsReportsAttachedStore(t *testing.T) {
	scratch := t.TempDir()
	without := processorTestNew(t, processorTestOptions(scratch))
	if stats, ok := without.StoreStats(); ok || stats != (StoreStats{}) {
		t.Fatal("processor without a store reported store stats")
	}
	var nilProcessor *Processor
	if _, ok := nilProcessor.StoreStats(); ok {
		t.Fatal("nil processor reported a store")
	}
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(64<<20, 16<<20, 1024))
	var missing [32]byte
	if _, err := store.OpenVariant(context.Background(), missing, missing); err == nil {
		t.Fatal("missing variant opened")
	}
	options := processorTestOptions(scratch)
	options.Store = store
	with := processorTestNew(t, options)
	stats, ok := with.StoreStats()
	if !ok || stats != store.Stats() || stats.VariantMisses != 1 {
		t.Fatalf("processor store stats: %+v %v", stats, ok)
	}
}

// storeSyncRecorder records every directory sync below the store root and
// fails the syncs of one chosen directory.
type storeSyncRecorder struct {
	mu     sync.Mutex
	synced []string
	fail   string
}

func (r *storeSyncRecorder) install(s *Store) {
	next := s.syncDir
	s.syncDir = func(name string) error {
		name = filepath.ToSlash(filepath.Clean(name))
		r.mu.Lock()
		r.synced = append(r.synced, name)
		failing := r.fail != "" && name == r.fail
		r.mu.Unlock()
		if failing {
			return errors.New("injected directory sync failure")
		}
		return next(name)
	}
}

// reset forgets the recorded syncs and fails the syncs of fail from now on.
func (r *storeSyncRecorder) reset(fail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.synced, r.fail = nil, fail
}

func (r *storeSyncRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.synced)
}

// storeOriginalBucket names the directory that holds an original.
func storeOriginalBucket(digest [32]byte) string {
	return "originals/" + hex.EncodeToString(digest[:1])
}

// A successful original put implies a durable name: the bucket that holds
// the new name and the directory that holds the bucket are flushed, and a
// failed flush is reported instead of success. The complete file stays, so
// a retry succeeds and flushes again. Startup flushes the store root after
// creating its top-level directories.
func TestStoreOriginalNameIsDurableBeforePutReturns(t *testing.T) {
	fixture := newStoreFixture(t)
	recorder := &storeSyncRecorder{}
	store, err := openStoreWith(context.Background(), fixture.options(1<<20, 1<<20, 16), recorder.install)
	if err != nil {
		t.Fatal("open store", err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	if synced := recorder.recorded(); !slices.Contains(synced, ".") {
		t.Error("startup created the top-level directories without flushing the store root", synced)
	}
	// Two originals in two different buckets.
	var contents [][]byte
	for index := 0; len(contents) < 2; index++ {
		content := []byte("upload bytes whose name must be durable " + strconv.Itoa(index))
		digest := sha256.Sum256(content)
		if len(contents) == 0 || storeOriginalBucket(digest) != storeOriginalBucket(sha256.Sum256(contents[0])) {
			contents = append(contents, content)
		}
	}
	// A put into a new bucket flushes the bucket and, for the new bucket
	// itself, the originals directory.
	first := sha256.Sum256(contents[0])
	recorder.reset("")
	if digest, _, err := store.PutOriginal(context.Background(), bytes.NewReader(contents[0]), 1<<20); err != nil || digest != first {
		t.Fatal("put original", err)
	}
	if synced := recorder.recorded(); !slices.Contains(synced, storeOriginalBucket(first)) || !slices.Contains(synced, "originals") {
		t.Error("a put into a new bucket did not flush the bucket and its parent", synced)
	}
	// A failed bucket flush is reported; the complete bytes are kept.
	second := sha256.Sum256(contents[1])
	name := hex.EncodeToString(second[:])
	path := filepath.Join(fixture.root, "originals", name[:2], name)
	recorder.reset(storeOriginalBucket(second))
	if _, _, err := store.PutOriginal(context.Background(), bytes.NewReader(contents[1]), 1<<20); !errors.Is(err, domain.ErrImageUnavailable) {
		t.Error("put reported success although its name is not durable", err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, contents[1]) {
		t.Error("the complete original was not kept after a failed flush", err)
	}
	// A retry with a working flush succeeds and flushes the name again.
	recorder.reset("")
	if digest, _, err := store.PutOriginal(context.Background(), bytes.NewReader(contents[1]), 1<<20); err != nil || digest != second {
		t.Fatal("retry after a failed flush", err)
	}
	if synced := recorder.recorded(); !slices.Contains(synced, storeOriginalBucket(second)) || !slices.Contains(synced, "originals") {
		t.Error("the retry did not flush the bucket and its parent", synced)
	}
	if stats := store.Stats(); stats.Deduplicated != 1 || stats.OriginalEntries != 2 {
		t.Errorf("the retry did not deduplicate the kept file %+v", stats)
	}
	// A duplicate put proves a durable name too: it flushes the existing name
	// again and reports a failed flush.
	recorder.reset(storeOriginalBucket(second))
	if _, _, err := store.PutOriginal(context.Background(), bytes.NewReader(contents[1]), 1<<20); !errors.Is(err, domain.ErrImageUnavailable) {
		t.Error("a duplicate put reported success although its name was not flushed", err)
	}
	recorder.reset("")
	object, err := store.OpenOriginal(context.Background(), second, true)
	if err != nil || !bytes.Equal(storeRead(t, object), contents[1]) {
		t.Fatal("original after the retry", err)
	}
	if files := storeFiles(t, filepath.Join(fixture.root, "tmp")); len(files) != 0 {
		t.Error("staging files left", files)
	}
}

// A variant whose name cannot be flushed is not kept: the put reports the
// failure, nothing is indexed and no file is left; a later put rebuilds it.
// A new bucket is flushed into its generation before a name is put in it.
func TestStoreVariantNameSyncFailureIsReported(t *testing.T) {
	fixture := newStoreFixture(t)
	recorder := &storeSyncRecorder{}
	store, err := openStoreWith(context.Background(), fixture.options(1<<20, 1<<20, 16), recorder.install)
	if err != nil {
		t.Fatal("open store", err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	generation := filepath.ToSlash(storeGenerationDir(store.generation.Load()))
	key := StoreVariantKey("primary-v1", "jpeg", 1, 1, 85)
	kept := sha256.Sum256([]byte("kept source"))
	recorder.reset("")
	storePutTestVariant(t, store, kept, key, "kept")
	if synced := recorder.recorded(); !slices.Contains(synced, generation) || !slices.Contains(synced, generation+"/"+hex.EncodeToString(kept[:])) {
		t.Error("a put into a new bucket did not flush the bucket and its generation", synced)
	}
	source := sha256.Sum256([]byte("source"))
	recorder.reset(generation + "/" + hex.EncodeToString(source[:]))
	if _, err := store.PutVariant(context.Background(), source, key, bytes.NewReader([]byte("variant")), 1024); !errors.Is(err, domain.ErrImageUnavailable) {
		t.Error("variant put reported success although its name is not durable", err)
	}
	if stats := store.Stats(); stats.VariantEntries != 1 || stats.VariantBytes != storeHeaderBytes+4 {
		t.Errorf("a variant whose name is not durable was indexed %+v", stats)
	}
	if files := storeFiles(t, fixture.root); !slices.Equal(files, []string{storeVariantPath(store, kept, key)}) {
		t.Error("a variant whose name is not durable was left on disk", files)
	}
	recorder.reset("")
	storePutTestVariant(t, store, source, key, "variant")
	if got, err := storeVariantContent(t, store, source, key); err != nil || got != "variant" {
		t.Fatal("rebuilt variant", got, err)
	}
}

// A directory the store creates is flushed into its parent before anything
// is put in it, and a failed flush is an error, never ignored: startup fails
// when the store root cannot be flushed after creating a top-level
// directory, and a retry flushes it when it creates the rest; a variant put
// into a new bucket fails, and leaves no file or index entry, when the
// bucket cannot be flushed into its generation; a release into a new bucket
// of released/ that cannot be flushed into released/ keeps the original
// below originals/, with its mtime, for the next pass.
func TestStoreDirectoryCreationReportsAFailedParentFlush(t *testing.T) {
	fixture := newStoreFixture(t)
	options := fixture.options(1<<20, 1<<20, 16)
	recorder := &storeSyncRecorder{fail: "."}
	if store, err := openStoreWith(context.Background(), options, recorder.install); !errors.Is(err, domain.ErrImageUnavailable) || store != nil {
		if store != nil {
			_ = store.Close(context.Background())
		}
		t.Fatal("startup succeeded although the store root was not flushed", err)
	}
	if synced := recorder.recorded(); !slices.Equal(synced, []string{"."}) {
		t.Error("the failed startup did not stop at the failed root flush", synced)
	}
	recorder.reset("")
	clock := newSweepClock()
	store := sweepStore(t, fixture, clock, recorder.install)
	if synced := recorder.recorded(); !slices.Contains(synced, ".") {
		t.Error("the retried startup did not flush the store root", synced)
	}

	generation := filepath.ToSlash(storeGenerationDir(store.generation.Load()))
	source, key := sha256.Sum256([]byte("source of a new bucket")), StoreVariantKey("primary-v1", "jpeg", 1, 1, 85)
	recorder.reset(generation)
	if _, err := store.PutVariant(context.Background(), source, key, strings.NewReader("variant"), 1024); !errors.Is(err, domain.ErrImageUnavailable) {
		t.Error("a variant put into a new bucket succeeded although the bucket was not flushed into its generation", err)
	}
	if synced := recorder.recorded(); !slices.Contains(synced, generation) {
		t.Error("the new bucket was not flushed into its generation", synced)
	}
	if stats := store.Stats(); stats.VariantEntries != 0 || stats.VariantBytes != 0 {
		t.Errorf("a variant whose bucket is not durable was indexed %+v", stats)
	}
	if files := storeFiles(t, fixture.root); len(files) != 0 {
		t.Error("a variant whose bucket is not durable left files", files)
	}
	recorder.reset("")
	storePutTestVariant(t, store, source, key, "variant")

	digest := sweepPut(t, store, "an original released into a new bucket")
	written := clock.get()
	clock.add(48 * time.Hour)
	refs := newSweepRefs()
	recorder.reset(storeReleasedDir)
	if got := sweepPass(t, store, refs); got.Released != 0 || sweepArea(t, fixture.root, digest) != "originals" {
		t.Errorf("a release into a bucket that is not durable moved the original %+v", got)
	}
	if synced := recorder.recorded(); !slices.Contains(synced, storeReleasedDir) {
		t.Error("the new bucket was not flushed into released/", synced)
	}
	if !sweepModified(t, fixture.root, storeOriginalsDir, digest).Equal(written) || store.Stats().RemoveErrors != 1 {
		t.Errorf("a refused release kept a new mtime or was not counted %+v", store.Stats())
	}
	recorder.reset("")
	if got := sweepPass(t, store, refs); got.Released != 1 || sweepArea(t, fixture.root, digest) != "released" {
		t.Errorf("the next pass did not release the original %+v", got)
	}
	sweepAccounting(t, fixture.root, store)
}

// storeQuarantined lists the quarantine copies of one original below tmp/.
func storeQuarantined(t *testing.T, root string, digest [32]byte) []string {
	t.Helper()
	prefix := "corrupt-" + hex.EncodeToString(digest[:]) + "-"
	var names []string
	for _, name := range storeFiles(t, filepath.Join(root, "tmp")) {
		if strings.HasPrefix(name, prefix) && storeHexName(strings.TrimPrefix(name, prefix), 32) {
			names = append(names, name)
		}
	}
	return names
}

// Originals are irreplaceable: neither the byte limit nor the entry bound
// evicts one while the store runs, and a restart with lower limits deletes
// none of them, even one larger than the new byte limit. The byte limit is
// only reported as exceeded.
func TestStoreOriginalsAreNeverEvicted(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(4096, 1<<20, 2))
	var digests [][32]byte
	contents := make(map[[32]byte][]byte)
	for index := range 5 {
		content := bytes.Repeat([]byte{byte(index + 1)}, 2048)
		digest, _, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 4096)
		if err != nil {
			t.Fatal("put original", index, err)
		}
		digests = append(digests, digest)
		contents[digest] = content
	}
	check := func(s *Store, when string) {
		t.Helper()
		for index, digest := range digests {
			object, err := s.OpenOriginal(context.Background(), digest, true)
			if err != nil {
				t.Errorf("%s: original %d is gone: %v", when, index, err)
				continue
			}
			if !bytes.Equal(storeRead(t, object), contents[digest]) {
				t.Errorf("%s: original %d changed", when, index)
			}
		}
	}
	check(store, "running above both bounds")
	if stats := store.Stats(); stats.Evictions != 0 || stats.OriginalEntries != 5 || stats.OriginalBytes != 5*2048 {
		t.Errorf("originals were evicted %+v", stats)
	}
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	reopened := openTestStore(t, fixture.options(1024, 1<<20, 1))
	check(reopened, "after a restart with lower limits")
	usage, entries, limit, damaged := reopened.OriginalUsage()
	if usage != 5*2048 || entries != 5 || limit != 1024 || damaged != 0 || usage <= limit {
		t.Errorf("original usage after the restart: %d bytes in %d files, soft limit %d, %d damaged", usage, entries, limit, damaged)
	}
	if stats := reopened.Stats(); stats.Corrupt != 0 || stats.Evictions != 0 || stats.OriginalEntries != 5 {
		t.Errorf("restart accounting %+v", stats)
	}
	if files := storeFiles(t, fixture.root); len(files) != 5 {
		t.Error("original files after the restart", files)
	}
}

// A read error while verifying an original is not corruption: the only copy
// is kept untouched and the open fails as unavailable, so the caller falls
// back, and a put of the same bytes fails rather than keep a copy it could
// not rehash; a later open serves the original again.
func TestStoreReadErrorKeepsOriginal(t *testing.T) {
	fixture := newStoreFixture(t)
	content := bytes.Repeat([]byte("irreplaceable"), 512)
	digest := sha256.Sum256(content)
	name := hex.EncodeToString(digest[:])
	file := filepath.Join("originals", name[:2], name)
	var failReads atomic.Bool
	store, err := openStoreWith(context.Background(), fixture.options(1<<20, 1<<20, 16), func(s *Store) {
		next := s.openName
		s.openName = func(opened string) (*os.File, error) {
			if failReads.Load() && filepath.Clean(opened) == file {
				// A handle whose reads fail, as with EIO from a flaky disk.
				return os.OpenFile(filepath.Join(fixture.root, opened), os.O_WRONLY, 0)
			}
			return next(opened)
		}
	})
	if err != nil {
		t.Fatal("open store", err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	if _, _, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20); err != nil {
		t.Fatal(err)
	}
	failReads.Store(true)
	if _, err := store.OpenOriginal(context.Background(), digest, true); !errors.Is(err, domain.ErrImageUnavailable) {
		t.Error("a read error was not reported as unavailable", err)
	}
	if data, err := os.ReadFile(filepath.Join(fixture.root, file)); err != nil || !bytes.Equal(data, content) {
		t.Error("a read error removed or changed the only copy", err)
	}
	if quarantine := storeQuarantined(t, fixture.root, digest); len(quarantine) != 0 {
		t.Error("a read error quarantined the original", quarantine)
	}
	// A put of the same bytes cannot rehash the copy it would keep: it fails
	// instead of trusting it, and leaves it as it is.
	if _, _, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20); !errors.Is(err, domain.ErrImageUnavailable) {
		t.Error("a put kept a copy it could not read", err)
	}
	if data, err := os.ReadFile(filepath.Join(fixture.root, file)); err != nil || !bytes.Equal(data, content) {
		t.Error("a put that could not read the copy changed it", err)
	}
	if quarantine := storeQuarantined(t, fixture.root, digest); len(quarantine) != 0 {
		t.Error("a read error during a put quarantined the original", quarantine)
	}
	if stats := store.Stats(); stats.Corrupt != 0 || stats.OriginalEntries != 1 || stats.Deduplicated != 0 {
		t.Errorf("a read error was counted as corruption %+v", stats)
	}
	failReads.Store(false)
	object, err := store.OpenOriginal(context.Background(), digest, true)
	if err != nil || !bytes.Equal(storeRead(t, object), content) {
		t.Fatal("the original after the read error", err)
	}
	if _, _, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20); err != nil || store.Stats().Deduplicated != 1 {
		t.Error("a put after the read error", err, store.Stats())
	}
}

// An original that fails verification is never deleted: it is moved to
// tmp/corrupt-<sha256>-<nonce> for inspection, kept across a restart without
// being counted foreign, and a put of the correct bytes stores a fresh copy.
func TestStoreCorruptOriginalIsQuarantinedNotDeleted(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	content := bytes.Repeat([]byte{7}, 4096)
	digest, _, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	name := hex.EncodeToString(digest[:])
	path := filepath.Join(fixture.root, "originals", name[:2], name)
	storeCorrupt(t, path, func(data []byte) []byte { data[10] ^= 1; return data })
	damaged, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenOriginal(context.Background(), digest, true); !errors.Is(err, domain.ErrNotFound) {
		t.Error("a corrupt original was served", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a corrupt original stayed under its name", err)
	}
	kept := storeQuarantined(t, fixture.root, digest)
	if len(kept) != 1 {
		t.Fatal("the corrupt original was not quarantined", storeFiles(t, fixture.root))
	}
	if data, err := os.ReadFile(filepath.Join(fixture.root, "tmp", kept[0])); err != nil || !bytes.Equal(data, damaged) {
		t.Error("the quarantine copy does not hold the damaged bytes", err)
	}
	if stats := store.Stats(); stats.Corrupt != 1 || stats.OriginalEntries != 0 || stats.OriginalBytes != 0 || stats.RemoveErrors != 0 {
		t.Errorf("quarantine accounting %+v", stats)
	}
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	reopened := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	if got := storeQuarantined(t, fixture.root, digest); !slices.Equal(got, kept) {
		t.Error("restart did not keep the quarantine copy", got)
	}
	if stats := reopened.Stats(); stats.Foreign != 0 || stats.OriginalEntries != 0 || stats.Corrupt != 0 {
		t.Errorf("restart accounted the quarantine copy %+v", stats)
	}
	if again, _, err := reopened.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20); err != nil || again != digest {
		t.Fatal("put the correct bytes again", err)
	}
	object, err := reopened.OpenOriginal(context.Background(), digest, true)
	if err != nil || !bytes.Equal(storeRead(t, object), content) {
		t.Fatal("fresh copy of a quarantined original", err)
	}
	if got := storeQuarantined(t, fixture.root, digest); !slices.Equal(got, kept) {
		t.Error("the fresh copy replaced the quarantine copy", got)
	}
}

// A copy below an original's name is not taken on trust because its length
// is right: before a put discards its staged bytes, whose digest it computed
// while staging, it rehashes the copy it would keep. A copy that matches is
// kept, the same file; a damaged one is quarantined and the staged bytes take
// its name, after which a released copy of the same bytes is dropped.
func TestStoreOriginalPutRehashesTheCopyItWouldKeep(t *testing.T) {
	fixture := newStoreFixture(t)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	content := bytes.Repeat([]byte("irreplaceable upload bytes "), 200)
	digest, _, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fixture.root, storeOriginalName(storeOriginalsDir, digest))
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if again, _, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20); err != nil || again != digest {
		t.Fatal("put the same bytes again", err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) || store.Stats().Deduplicated != 1 {
		t.Errorf("a put replaced a matching copy %+v (%v)", store.Stats(), err)
	}
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	// One flipped bit below originals/, the right bytes in released/.
	released := filepath.Join(fixture.root, storeOriginalName(storeReleasedDir, digest))
	if err := os.MkdirAll(filepath.Dir(released), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(released, content, 0600); err != nil {
		t.Fatal(err)
	}
	storeCorrupt(t, path, func(data []byte) []byte { data[100] ^= 1; return data })
	damaged, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	store = openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	if again, _, err := store.PutOriginal(context.Background(), bytes.NewReader(content), 1<<20); err != nil || again != digest {
		t.Fatal("put the right bytes over a damaged copy of the same length", err)
	}
	object, err := store.OpenOriginal(context.Background(), digest, true)
	if err != nil {
		t.Fatal("a put of the right bytes reported success, but the original is not servable", err)
	}
	if !bytes.Equal(storeRead(t, object), content) {
		t.Error("the original after the put does not hold the right bytes")
	}
	kept := storeQuarantined(t, fixture.root, digest)
	if len(kept) != 1 {
		t.Fatal("the damaged copy was not set aside", storeFiles(t, fixture.root))
	}
	if data, err := os.ReadFile(filepath.Join(fixture.root, "tmp", kept[0])); err != nil || !bytes.Equal(data, damaged) {
		t.Error("the quarantine copy does not hold the damaged bytes", err)
	}
	if _, err := os.Lstat(released); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the released copy was kept next to the stored one", err)
	}
	if stats := store.Stats(); stats.Corrupt != 1 || stats.Deduplicated != 0 || stats.OriginalEntries != 1 || stats.OriginalBytes != int64(len(content)) {
		t.Errorf("accounting after the put over a damaged copy %+v", stats)
	}
	sweepAccounting(t, fixture.root, store)
}

// Damage found under an original's name is never deleted and never blocks
// the correct bytes: startup counts an empty file as damaged and keeps it,
// an open refuses to serve it, and a put of the right bytes sets a copy of
// the wrong length aside before storing them. A put never replaces a name
// the store did not write.
func TestStoreOriginalPutSetsDamagedCopiesAsideAndRefusesForeignNames(t *testing.T) {
	fixture := newStoreFixture(t)
	create := func(content []byte, written []byte) (digest [32]byte, path string) {
		t.Helper()
		digest = sha256.Sum256(content)
		name := hex.EncodeToString(digest[:])
		path = filepath.Join(fixture.root, "originals", name[:2], name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if written == nil {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, written, 0600); err != nil {
			t.Fatal(err)
		}
		return digest, path
	}
	// Left by an interrupted older version or a damaged disk, before startup.
	truncatedContent := bytes.Repeat([]byte("truncated original "), 300)
	truncated, truncatedPath := create(truncatedContent, truncatedContent[:100])
	emptyContent := []byte("empty original")
	empty, emptyPath := create(emptyContent, []byte{})
	foreignContent := []byte("a directory took this name")
	foreign, foreignPath := create(foreignContent, nil)
	store := openTestStore(t, fixture.options(1<<20, 1<<20, 16))
	if usage, entries, _, damaged := store.OriginalUsage(); usage != 100 || entries != 2 || damaged != 1 {
		t.Errorf("startup accounting: %d bytes in %d files, %d damaged", usage, entries, damaged)
	}
	if stats := store.Stats(); stats.Corrupt != 1 || stats.Foreign != 1 {
		t.Errorf("startup counted %+v", stats)
	}
	if _, err := store.OpenOriginal(context.Background(), empty, true); !errors.Is(err, domain.ErrImageUnavailable) {
		t.Error("an empty original was not refused", err)
	}
	for _, path := range []string{truncatedPath, emptyPath, foreignPath} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatal("startup or an open removed a damaged original", err)
		}
	}
	for name, test := range map[string]struct {
		digest           [32]byte
		content, damaged []byte
		path             string
	}{
		"truncated": {truncated, truncatedContent, truncatedContent[:100], truncatedPath},
		"empty":     {empty, emptyContent, []byte{}, emptyPath},
	} {
		if got, _, err := store.PutOriginal(context.Background(), bytes.NewReader(test.content), 1<<20); err != nil || got != test.digest {
			t.Fatal("put the correct bytes over a damaged copy", name, err)
		}
		if data, err := os.ReadFile(test.path); err != nil || !bytes.Equal(data, test.content) {
			t.Error("the correct bytes were not stored over the damaged copy", name, err)
		}
		kept := storeQuarantined(t, fixture.root, test.digest)
		if len(kept) != 1 {
			t.Fatal("the damaged copy was not set aside", name, kept)
		}
		if data, err := os.ReadFile(filepath.Join(fixture.root, "tmp", kept[0])); err != nil || !bytes.Equal(data, test.damaged) {
			t.Error("the quarantine copy does not hold the damaged bytes", name, err)
		}
	}
	if _, _, err := store.PutOriginal(context.Background(), bytes.NewReader(foreignContent), 1<<20); !errors.Is(err, domain.ErrImageUnavailable) {
		t.Error("a put replaced a foreign name", err)
	}
	if info, err := os.Lstat(foreignPath); err != nil || !info.IsDir() || store.HasOriginal(foreign) {
		t.Error("the foreign name changed", err)
	}
	usage, entries, _, _ := store.OriginalUsage()
	if stats := store.Stats(); stats.Corrupt != 3 || usage != int64(len(truncatedContent)+len(emptyContent)) || entries != 2 {
		t.Errorf("accounting after the puts: %d bytes in %d files, %+v", usage, entries, stats)
	}
}
