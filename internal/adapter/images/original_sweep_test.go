package images

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
)

// sweepRefs is a fake reference index: a digest is referenced while it is in
// the set. hook, when set, runs at the start of every query with its call
// number, outside the fake's lock. fail fails the reference query whose call
// number is failCall, or every one while failCall is 0; imagesFail fails
// HasItemImages. noImages makes it a database without any item_images row.
type sweepRefs struct {
	mu         sync.Mutex
	referenced map[[32]byte]bool
	calls      int
	fail       error
	failCall   int
	imagesFail error
	hook       func(call int, candidates [][32]byte)
	noImages   bool
}

func newSweepRefs(referenced ...[32]byte) *sweepRefs {
	refs := &sweepRefs{referenced: make(map[[32]byte]bool)}
	for _, digest := range referenced {
		refs.referenced[digest] = true
	}
	return refs
}

func (r *sweepRefs) UnreferencedImageOriginals(ctx context.Context, candidates [][32]byte) ([][32]byte, error) {
	if ctx == nil || len(candidates) > domain.ImageOriginalReferenceLimit {
		return nil, domain.ErrInvalid
	}
	r.mu.Lock()
	r.calls++
	call, hook := r.calls, r.hook
	r.mu.Unlock()
	if hook != nil {
		hook(call, candidates)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil && (r.failCall == 0 || r.failCall == call) {
		return nil, r.fail
	}
	var result [][32]byte
	for _, digest := range candidates {
		if !r.referenced[digest] && !slices.Contains(result, digest) {
			result = append(result, digest)
		}
	}
	slices.SortFunc(result, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	return result, nil
}

func (r *sweepRefs) HasItemImages(ctx context.Context) (bool, error) {
	if ctx == nil {
		return false, domain.ErrInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.imagesFail != nil {
		return false, r.imagesFail
	}
	return !r.noImages, nil
}

// failQuery makes reference query number call, counted from now, fail with
// err, or every one for call 0; a nil err ends the failures.
func (r *sweepRefs) failQuery(call int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls, r.failCall, r.fail = 0, call, err
}

// failImages makes HasItemImages fail with err; a nil err ends it.
func (r *sweepRefs) failImages(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.imagesFail = err
}

func (r *sweepRefs) setImages(present bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.noImages = !present
}

func (r *sweepRefs) set(digest [32]byte, referenced bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.referenced[digest] = referenced
}

func (r *sweepRefs) setHook(hook func(call int, candidates [][32]byte)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls, r.hook = 0, hook
}

var _ app.ImageOriginalReferences = (*sweepRefs)(nil)

// sweepClock is a settable store clock; the store stamps mtimes with it too.
type sweepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *sweepClock) get() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *sweepClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newSweepClock() *sweepClock {
	return &sweepClock{now: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
}

// sweepStore opens a store whose clock is clock, with extra seams applied
// after it.
func sweepStore(t *testing.T, fixture storeFixture, clock *sweepClock, configure ...func(*Store)) *Store {
	t.Helper()
	store, err := openStoreWith(context.Background(), fixture.options(1<<20, 1<<20, 16), func(s *Store) {
		s.now = clock.get
		for _, apply := range configure {
			apply(s)
		}
	})
	if err != nil {
		t.Fatal("open store", err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	return store
}

func sweepPut(t *testing.T, store *Store, content string) [32]byte {
	t.Helper()
	digest, _, err := store.PutOriginal(context.Background(), strings.NewReader(content), 1<<20)
	if err != nil {
		t.Fatal("put original", err)
	}
	return digest
}

func sweepPass(t *testing.T, store *Store, refs app.ImageOriginalReferences) OriginalSweep {
	t.Helper()
	result, err := SweepOriginals(context.Background(), store, refs, originalReleaseAge, originalReclaimAge)
	if err != nil {
		t.Fatal("sweep originals", err)
	}
	return result
}

// sweepArea reports where an original is: "originals", "released", "both"
// or "" when it is gone.
func sweepArea(t *testing.T, root string, digest [32]byte) string {
	t.Helper()
	var found []string
	for _, area := range []string{storeOriginalsDir, storeReleasedDir} {
		info, err := os.Lstat(filepath.Join(root, storeOriginalName(area, digest)))
		if err == nil && info.Mode().IsRegular() {
			found = append(found, area)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("stat original", err)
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

func sweepModified(t *testing.T, root, area string, digest [32]byte) time.Time {
	t.Helper()
	info, err := os.Lstat(filepath.Join(root, storeOriginalName(area, digest)))
	if err != nil {
		t.Fatal("stat original", err)
	}
	return info.ModTime()
}

// sweepAccounting checks that the store's original accounting matches the
// files below originals/ and released/.
func sweepAccounting(t *testing.T, root string, store *Store) {
	t.Helper()
	entries, size := 0, int64(0)
	for _, area := range []string{storeOriginalsDir, storeReleasedDir} {
		for _, name := range storeFiles(t, filepath.Join(root, area)) {
			info, err := os.Lstat(filepath.Join(root, area, name))
			if err != nil {
				t.Fatal(err)
			}
			entries, size = entries+1, size+info.Size()
		}
	}
	if stats := store.Stats(); stats.OriginalEntries != entries || stats.OriginalBytes != size {
		t.Errorf("original accounting %d files, %d bytes; on disk %d files, %d bytes", stats.OriginalEntries, stats.OriginalBytes, entries, size)
	}
}

// Reclamation follows the references (G40.5): an unreferenced original that
// nothing wrote for a day moves to released/, a read or a reference brings it
// back, and only one still unreferenced after a week in released/ is
// deleted. A referenced original is never touched.
func TestStoreSweepReleasesRestoresAndReclaims(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	store := sweepStore(t, fixture, clock)
	a, b := sweepPut(t, store, "referenced original A"), sweepPut(t, store, "unreferenced original B")
	written := clock.get()
	clock.add(47 * time.Hour)
	c := sweepPut(t, store, "unreferenced but fresh original C")
	clock.add(time.Hour)
	refs := newSweepRefs(a)

	// A day without a write releases only B: A is referenced, C is fresh.
	if got := sweepPass(t, store, refs); got != (OriginalSweep{Examined: 3, Released: 1}) {
		t.Errorf("first pass %+v", got)
	}
	for digest, want := range map[[32]byte]string{a: "originals", b: "released", c: "originals"} {
		if got := sweepArea(t, fixture.root, digest); got != want {
			t.Errorf("after the first pass an original is in %q, want %q", got, want)
		}
	}
	if got := sweepModified(t, fixture.root, storeReleasedDir, b); !got.Equal(clock.get()) {
		t.Errorf("the release did not mark the grace period: %v", got)
	}
	sweepAccounting(t, fixture.root, store)

	// A read finds the released original and claims it like a put.
	object, err := store.OpenOriginal(context.Background(), b, true)
	if err != nil || string(storeRead(t, object)) != "unreferenced original B" {
		t.Fatal("read a released original", err)
	}
	if got := sweepArea(t, fixture.root, b); got != "originals" || !sweepModified(t, fixture.root, storeOriginalsDir, b).Equal(clock.get()) {
		t.Errorf("the read did not move the original back and claim it: %q", got)
	}
	if stats := store.Stats(); stats.Restored != 1 || stats.Released != 1 {
		t.Errorf("after the read %+v", stats)
	}

	// The claim restarts the day: 23 hours later only C, now old, is released.
	clock.add(23 * time.Hour)
	if got := sweepPass(t, store, refs); got.Released != 1 || sweepArea(t, fixture.root, c) != "released" || sweepArea(t, fixture.root, b) != "originals" {
		t.Errorf("pass 23 hours after the read %+v", got)
	}
	// Two hours later B is released again; C waits in released/.
	clock.add(2 * time.Hour)
	if got := sweepPass(t, store, refs); got.Released != 1 || got.Reclaimed != 0 || sweepArea(t, fixture.root, b) != "released" || sweepArea(t, fixture.root, c) != "released" {
		t.Errorf("pass 25 hours after the read %+v", got)
	}

	// A week later B is referenced again, for example by a restored database:
	// it moves back, while C, still unreferenced, is deleted.
	clock.add(8 * 24 * time.Hour)
	refs.set(b, true)
	if got := sweepPass(t, store, refs); got.Restored != 1 || got.Reclaimed != 1 || got.Released != 0 {
		t.Errorf("pass with B referenced again %+v", got)
	}
	if sweepArea(t, fixture.root, b) != "originals" || sweepArea(t, fixture.root, c) != "" {
		t.Errorf("after the reference came back B is in %q, C in %q", sweepArea(t, fixture.root, b), sweepArea(t, fixture.root, c))
	}
	sweepAccounting(t, fixture.root, store)

	// Without the reference B goes through both phases again.
	refs.set(b, false)
	clock.add(25 * time.Hour)
	if got := sweepPass(t, store, refs); got.Released != 1 || sweepArea(t, fixture.root, b) != "released" {
		t.Errorf("release after the reference went %+v", got)
	}
	clock.add(6 * 24 * time.Hour)
	if got := sweepPass(t, store, refs); got.Reclaimed != 0 || sweepArea(t, fixture.root, b) != "released" {
		t.Errorf("an original was deleted before a week in released/ %+v", got)
	}
	clock.add(24 * time.Hour)
	if got := sweepPass(t, store, refs); got.Reclaimed != 1 || sweepArea(t, fixture.root, b) != "" {
		t.Errorf("reclaim after a week in released/ %+v", got)
	}
	if _, err := store.OpenOriginal(context.Background(), b, true); !errors.Is(err, domain.ErrNotFound) {
		t.Error("a reclaimed original opened", err)
	}

	// The referenced original was never moved or stamped.
	if sweepArea(t, fixture.root, a) != "originals" || !sweepModified(t, fixture.root, storeOriginalsDir, a).Equal(written) {
		t.Error("the sweep touched a referenced original")
	}
	if stats := store.Stats(); stats.Released != 4 || stats.Restored != 2 || stats.Reclaimed != 2 || stats.OriginalEntries != 1 ||
		stats.OriginalBytes != int64(len("referenced original A")) || stats.RemoveErrors != 0 || stats.Corrupt != 0 {
		t.Errorf("final store stats %+v", stats)
	}
	sweepAccounting(t, fixture.root, store)
	if files := storeFiles(t, filepath.Join(fixture.root, storeReleasedDir)); len(files) != 0 {
		t.Error("files left in released/", files)
	}
}

// The deletion is the only irreversible step, so it asks the database once
// more under the digest's key lock: a row committed after the batch query
// (a database restore writes rows without a put) moves the original back.
// A failed query ends the pass and deletes nothing, whichever query fails:
// the check for image rows, the batch query, or the check of the batch's
// candidates right before the deletion.
func TestStoreSweepRechecksReferencesBeforeReclaiming(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	store := sweepStore(t, fixture, clock)
	d := sweepPut(t, store, "original referenced again at the last moment")
	refs := newSweepRefs()
	clock.add(25 * time.Hour)
	if got := sweepPass(t, store, refs); got.Released != 1 {
		t.Fatalf("release %+v", got)
	}
	clock.add(8 * 24 * time.Hour)
	released := sweepModified(t, fixture.root, storeReleasedDir, d)

	// Nothing below originals/ is old, so the first query is the batch of
	// released/ and the second the check before the deletion.
	unavailable := errors.New("database unavailable")
	for _, test := range []struct {
		failing string
		fail    func()
		queries int
	}{
		{"the check for image rows", func() { refs.failImages(unavailable) }, 0},
		{"the batch query", func() { refs.failQuery(1, unavailable) }, 1},
		{"the check before the deletion", func() { refs.failQuery(2, unavailable) }, 2},
	} {
		refs.failQuery(0, nil)
		test.fail()
		got, err := SweepOriginals(context.Background(), store, refs, originalReleaseAge, originalReclaimAge)
		refs.failImages(nil)
		if !errors.Is(err, unavailable) || got.Reclaimed != 0 || got.Restored != 0 || refs.queries() != test.queries {
			t.Errorf("a failure of %s: %+v, %v after %d reference queries", test.failing, got, err, refs.queries())
		}
		if got := sweepArea(t, fixture.root, d); got != "released" || !sweepModified(t, fixture.root, storeReleasedDir, d).Equal(released) {
			t.Fatalf("a failure of %s did not keep the released original as it was: %q", test.failing, got)
		}
	}
	refs.failQuery(0, nil)
	if stats := store.Stats(); stats.Reclaimed != 0 || stats.Restored != 0 || stats.OriginalEntries != 1 {
		t.Errorf("store after the failed passes %+v", stats)
	}

	recheck := 0
	refs.setHook(func(call int, candidates [][32]byte) {
		if call == 2 && slices.Equal(candidates, [][32]byte{d}) {
			recheck++
			refs.set(d, true)
		}
	})
	if got := sweepPass(t, store, refs); got.Reclaimed != 0 || got.Restored != 1 || recheck != 1 {
		t.Errorf("pass with a reference committed before the deletion %+v (recheck %d)", got, recheck)
	}
	if got := sweepArea(t, fixture.root, d); got != "originals" {
		t.Errorf("the original referenced at the last moment is in %q", got)
	}
	sweepAccounting(t, fixture.root, store)
}

// The check before the deletions runs before their key locks are taken, so
// each deletion looks the file up again under its lock: a read or a put that
// claims a candidate after the check, while the database still answers that
// nothing references it, keeps the original. Such a claim moves it back below
// originals/. When the platform refuses that move (a full disk, an I/O error,
// a Windows handle without share-delete that closes before the deletion),
// the read still stamps the released copy and serves it in place: the name
// stays below released/, and only its fresh mtime keeps the deletion from
// running.
func TestStoreSweepClaimAfterTheRecheckKeepsTheOriginal(t *testing.T) {
	read := func(store *Store, digest [32]byte, _ string) error {
		object, err := store.OpenOriginal(context.Background(), digest, true)
		if err == nil {
			err = object.Close()
		}
		return err
	}
	for name, test := range map[string]struct {
		claim func(*Store, [32]byte, string) error
		// refuseMoveBack refuses every rename out of released/ during the claim.
		refuseMoveBack bool
		area           string
		removeErrors   uint64
	}{
		"read": {claim: read, area: storeOriginalsDir},
		"put": {claim: func(store *Store, _ [32]byte, content string) error {
			_, _, err := store.PutOriginal(context.Background(), strings.NewReader(content), 1<<20)
			return err
		}, area: storeOriginalsDir},
		"read whose move back is refused": {claim: read, refuseMoveBack: true, area: storeReleasedDir, removeErrors: 1},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newStoreFixture(t)
			clock := newSweepClock()
			var refuse atomic.Bool
			store := sweepStore(t, fixture, clock, func(s *Store) {
				next := s.renameName
				s.renameName = func(oldName, newName string) error {
					if refuse.Load() && strings.HasPrefix(filepath.ToSlash(oldName), storeReleasedDir+"/") {
						return &fs.PathError{Op: "rename", Path: oldName, Err: fs.ErrPermission}
					}
					return next(oldName, newName)
				}
			})
			content := "an original claimed between the check and the deletion"
			digest := sweepPut(t, store, content)
			refs := newSweepRefs()
			clock.add(25 * time.Hour)
			if got := sweepPass(t, store, refs); got.Released != 1 {
				t.Fatalf("release %+v", got)
			}
			clock.add(8 * 24 * time.Hour)
			claimed := 0
			refs.setHook(func(call int, candidates [][32]byte) {
				// Nothing below originals/ is old: call 1 is the batch of
				// released/, call 2 the check of its candidates.
				if call == 2 && slices.Equal(candidates, [][32]byte{digest}) {
					claimed++
					refuse.Store(test.refuseMoveBack)
					defer refuse.Store(false)
					if err := test.claim(store, digest, content); err != nil {
						t.Error("claim after the check", err)
					}
				}
			})
			if got := sweepPass(t, store, refs); got.Reclaimed != 0 || got.Restored != 0 || claimed != 1 {
				t.Errorf("pass with a claim after the check %+v (claimed %d)", got, claimed)
			}
			if got := sweepArea(t, fixture.root, digest); got != test.area {
				t.Fatalf("the original claimed after the check is in %q, want %q", got, test.area)
			}
			if !sweepModified(t, fixture.root, test.area, digest).Equal(clock.get()) {
				t.Error("the claim after the check did not stamp the original")
			}
			if stats := store.Stats(); stats.Reclaimed != 0 || stats.OriginalEntries != 1 || stats.RemoveErrors != test.removeErrors {
				t.Errorf("store after the claim %+v", stats)
			}
			sweepAccounting(t, fixture.root, store)
		})
	}
}

// A database without a single item_images row cannot tell which originals
// are still wanted: it is a fresh or wrong database, or a metadata import has
// not run yet, and a correct one whose last image row was deleted looks the
// same. A pass against it releases and deletes nothing and reports that it
// skipped, while the store holds originals; the originals keep their mtimes,
// so the grace period starts only once the database knows images. A store
// without originals is not a reason to skip.
func TestStoreSweepSkipsADatabaseWithoutImages(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	store := sweepStore(t, fixture, clock)
	refs := newSweepRefs()
	refs.setImages(false)
	if got := sweepPass(t, store, refs); got != (OriginalSweep{}) {
		t.Errorf("a pass over an empty store %+v", got)
	}
	upload, orphan := sweepPut(t, store, "an upload a metadata import will reference"), sweepPut(t, store, "an original nothing references")
	written := clock.get()
	clock.add(48 * time.Hour)
	if got := sweepPass(t, store, refs); got != (OriginalSweep{Skipped: true}) || refs.queries() != 0 {
		t.Errorf("a pass against a database without images %+v (%d queries)", got, refs.queries())
	}
	clock.add(8 * 24 * time.Hour)
	sweepPass(t, store, refs)
	for _, digest := range [][32]byte{upload, orphan} {
		if sweepArea(t, fixture.root, digest) != "originals" || !sweepModified(t, fixture.root, storeOriginalsDir, digest).Equal(written) {
			t.Error("a pass against a database without images moved or stamped an original")
		}
	}
	// The import writes the upload's row: only the orphan is released, and
	// only the released one waits a week again.
	refs.setImages(true)
	refs.set(upload, true)
	if got := sweepPass(t, store, refs); got.Skipped || got.Released != 1 || sweepArea(t, fixture.root, orphan) != "released" || sweepArea(t, fixture.root, upload) != "originals" {
		t.Errorf("the first pass once the database knows images %+v", got)
	}
	// A database that loses every row later (a wrong database URL, or the
	// deletion of the last image row, which looks the same) keeps the
	// released original too.
	refs.setImages(false)
	clock.add(8 * 24 * time.Hour)
	if got := sweepPass(t, store, refs); !got.Skipped || sweepArea(t, fixture.root, orphan) != "released" {
		t.Errorf("a released original was deleted against a database without images %+v", got)
	}
	if stats := store.Stats(); stats.Reclaimed != 0 || stats.Released != 1 {
		t.Errorf("store after the skipped passes %+v", stats)
	}
	sweepAccounting(t, fixture.root, store)
	// Once any image row exists again, reclamation resumes where it stopped:
	// the skipped passes did not extend the grace period of the released
	// original, which runs from its release, so the first pass deletes it,
	// and the referenced upload stays.
	refs.setImages(true)
	if got := sweepPass(t, store, refs); got.Skipped || got.Reclaimed != 1 || got.Released != 0 ||
		sweepArea(t, fixture.root, orphan) != "" || sweepArea(t, fixture.root, upload) != "originals" {
		t.Errorf("the first pass once the database knows images again %+v", got)
	}
	sweepAccounting(t, fixture.root, store)
}

// The guard asks the database on every pass and looks at the disk, not at
// the accounting: an operator who copies the old host's originals/ and
// released/ into a running store (rsync -a keeps their old mtimes) before
// the metadata import adds files that only the next startup counts. A pass
// against a database without any image row still moves, stamps and deletes
// none of them, however long it waits, and reports the skip. Once the import
// writes their rows, the released one moves back and nothing is deleted.
func TestStoreSweepSkipsOriginalsCopiedIntoARunningStore(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	store := sweepStore(t, fixture, clock)
	refs := newSweepRefs()
	refs.setImages(false)
	copied := clock.get().Add(-30 * 24 * time.Hour)
	upload, released := []byte("an upload copied from the old host while Jelee runs"), []byte("a released upload copied from the old host")
	u, r := sha256.Sum256(upload), sha256.Sum256(released)
	sweepWrite(t, fixture.root, storeOriginalsDir, u, upload, copied)
	sweepWrite(t, fixture.root, storeReleasedDir, r, released, copied)
	for _, wait := range []time.Duration{6 * time.Hour, 8 * 24 * time.Hour} {
		clock.add(wait)
		if got := sweepPass(t, store, refs); got != (OriginalSweep{Skipped: true}) {
			t.Errorf("a pass over copied originals against a database without images %+v (%d reference queries so far)", got, refs.queries())
		}
	}
	for digest, area := range map[[32]byte]string{u: storeOriginalsDir, r: storeReleasedDir} {
		if got := sweepArea(t, fixture.root, digest); got != area {
			t.Errorf("a copied original moved to %q, want %q", got, area)
		} else if !sweepModified(t, fixture.root, area, digest).Equal(copied) {
			t.Errorf("a copied original below %s was stamped", area)
		}
	}
	if stats := store.Stats(); stats.Released != 0 || stats.Reclaimed != 0 || stats.OriginalEntries < 0 || stats.OriginalBytes < 0 {
		t.Errorf("store after the skipped passes %+v", stats)
	}
	// The import writes both rows: the released original moves back.
	refs.setImages(true)
	refs.set(u, true)
	refs.set(r, true)
	if got := sweepPass(t, store, refs); got.Skipped || got.Restored != 1 || got.Released != 0 || got.Reclaimed != 0 {
		t.Errorf("the first pass once the database references the copied originals %+v", got)
	}
	if sweepArea(t, fixture.root, u) != "originals" || sweepArea(t, fixture.root, r) != "originals" {
		t.Errorf("after the import the upload is in %q, the released upload in %q", sweepArea(t, fixture.root, u), sweepArea(t, fixture.root, r))
	}
}

// A put claims an original under the same key lock the release takes: a put
// between the reference query and the move refreshes the mtime, so the
// original stays below originals/ although the query found no row (its row is
// not committed yet). Racing a put against the release in either order ends
// with the original below originals/ and no released copy.
func TestStoreSweepNeverReleasesAConcurrentlyClaimedOriginal(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	store := sweepStore(t, fixture, clock)
	claimed, control := "original claimed by a new upload", "original nobody claims"
	x, y := sweepPut(t, store, claimed), sweepPut(t, store, control)
	clock.add(48 * time.Hour)
	refs := newSweepRefs()
	refs.setHook(func(_ int, candidates [][32]byte) {
		if !slices.Contains(candidates, x) {
			return
		}
		done := make(chan error, 1)
		go func() {
			_, _, err := store.PutOriginal(context.Background(), strings.NewReader(claimed), 1<<20)
			done <- err
		}()
		if err := <-done; err != nil {
			t.Error("claiming put", err)
		}
	})
	if got := sweepPass(t, store, refs); got.Released != 1 {
		t.Errorf("pass with a claiming put %+v", got)
	}
	if sweepArea(t, fixture.root, x) != "originals" || sweepArea(t, fixture.root, y) != "released" {
		t.Errorf("claimed original in %q, unclaimed one in %q", sweepArea(t, fixture.root, x), sweepArea(t, fixture.root, y))
	}

	// Truly concurrent: the put races the move for the key lock.
	for round := range 20 {
		content := "racing original " + strings.Repeat("x", round)
		digest := sweepPut(t, store, content)
		clock.add(48 * time.Hour)
		var wg sync.WaitGroup
		refs.setHook(func(_ int, candidates [][32]byte) {
			if !slices.Contains(candidates, digest) {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, _, err := store.PutOriginal(context.Background(), strings.NewReader(content), 1<<20); err != nil {
					t.Error("racing put", err)
				}
			}()
		})
		sweepPass(t, store, refs)
		wg.Wait()
		if got := sweepArea(t, fixture.root, digest); got != "originals" {
			t.Fatalf("round %d: a claimed original ended in %q", round, got)
		}
	}
	refs.setHook(nil)
	sweepAccounting(t, fixture.root, store)
}

// queries reports how many reference queries refs answered since the last
// setHook.
func (r *sweepRefs) queries() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// A mass release, restore or reclaim costs per batch, not per original: the
// flushes after moves are best effort, so a pass flushes each directory a
// batch moved originals into or out of once after the batch, deletions are
// not flushed, and the check before the irreversible deletion is one query
// for the batch's candidates. Creating a bucket still flushes its parent at
// once. Every original here shares one bucket, so 300 of them are three
// batches.
func TestStoreSweepCostsPerBatchNotPerOriginal(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	var digests [][32]byte
	for index := 0; len(digests) < 2*storeBatch+44; index++ {
		content := []byte("an original of a mass release " + strconv.Itoa(index))
		if digest := sha256.Sum256(content); digest[0] == 0 {
			sweepWrite(t, fixture.root, storeOriginalsDir, digest, content, clock.get())
			digests = append(digests, digest)
		}
	}
	batches := (len(digests) + storeBatch - 1) / storeBatch
	recorder := &storeSyncRecorder{}
	store := sweepStore(t, fixture, clock, recorder.install)
	refs := newSweepRefs()
	pass := func(when string) OriginalSweep {
		t.Helper()
		recorder.reset("")
		refs.setHook(nil)
		got := sweepPass(t, store, refs)
		// A batch flushes the buckets it changed and the area of a bucket it
		// moved originals into (a restore changes both areas); creating a
		// bucket flushes its area once more.
		if synced := recorder.recorded(); len(synced) > 3*batches+1 {
			t.Errorf("%s: %d directory flushes for %d originals in %d batches: %v", when, len(synced), len(digests), batches, synced[:min(len(synced), 8)])
		}
		return got
	}
	clock.add(48 * time.Hour)
	if got := pass("release"); got.Released != len(digests) {
		t.Errorf("mass release %+v", got)
	}
	for _, digest := range digests {
		refs.set(digest, true)
	}
	if got := pass("restore"); got.Restored != len(digests) {
		t.Errorf("mass restore %+v", got)
	}
	for _, digest := range digests {
		refs.set(digest, false)
	}
	clock.add(25 * time.Hour)
	if got := pass("second release"); got.Released != len(digests) {
		t.Errorf("second mass release %+v", got)
	}
	clock.add(8 * 24 * time.Hour)
	if got := pass("reclaim"); got.Reclaimed != len(digests) {
		t.Errorf("mass reclaim %+v", got)
	}
	// Phase one finds nothing below originals/; phase two asks once per
	// batch of released/ and once more for its candidates.
	if queries := refs.queries(); queries != 2*batches {
		t.Errorf("the reclaim pass made %d reference queries for %d originals in %d batches", queries, len(digests), batches)
	}
	if stats := store.Stats(); stats.OriginalEntries != 0 || stats.RemoveErrors != 0 {
		t.Errorf("store after the mass reclaim %+v", stats)
	}
	sweepAccounting(t, fixture.root, store)
}

// A response may hold an original open while the reclamation moves or
// deletes it. No refusal is simulated here, so the platform itself answers,
// on Windows CI too: a pass releases an original a reader holds, a second
// reader moves it back from released/ while the first still holds it, later
// passes release and delete it while both hold it, and a corrupt original a
// reader holds is quarantined. Every move and deletion succeeds (os.Root
// opens every file with FILE_SHARE_DELETE on Windows and renames and deletes
// with POSIX semantics), nothing counts as a remove error, and every reader
// still reads its complete bytes.
func TestStoreSweepMovesOriginalsThatReadersHoldOpen(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	store := sweepStore(t, fixture, clock)
	content := strings.Repeat("an original a slow response holds open ", 256)
	digest := sweepPut(t, store, content)
	refs := newSweepRefs()
	hold := func(target [32]byte, verify bool, when string) *StoreObject {
		t.Helper()
		object, err := store.OpenOriginal(context.Background(), target, verify)
		if err != nil {
			t.Fatal("open an original", when, err)
		}
		t.Cleanup(func() { _ = object.Close() })
		return object
	}
	first := hold(digest, true, "below originals/")
	clock.add(48 * time.Hour)
	if got := sweepPass(t, store, refs); got.Released != 1 || sweepArea(t, fixture.root, digest) != "released" {
		t.Fatalf("the release of an original a reader holds %+v", got)
	}
	second := hold(digest, true, "below released/")
	if got := sweepArea(t, fixture.root, digest); got != "originals" || store.Stats().Restored != 1 {
		t.Fatalf("a read did not move back an original another reader holds: %q", got)
	}
	clock.add(25 * time.Hour)
	if got := sweepPass(t, store, refs); got.Released != 1 || sweepArea(t, fixture.root, digest) != "released" {
		t.Fatalf("the release of an original two readers hold %+v", got)
	}
	clock.add(8 * 24 * time.Hour)
	if got := sweepPass(t, store, refs); got.Reclaimed != 1 || sweepArea(t, fixture.root, digest) != "" {
		t.Fatalf("the deletion of an original two readers hold %+v", got)
	}
	for _, object := range []*StoreObject{first, second} {
		if got := string(storeRead(t, object)); got != content {
			t.Error("a reader lost bytes of an original that was moved or deleted while it read", len(got))
		}
	}

	damagedContent := strings.Repeat("a damaged original a response holds open ", 256)
	damaged := sweepPut(t, store, damagedContent)
	storeCorrupt(t, filepath.Join(fixture.root, storeOriginalName(storeOriginalsDir, damaged)), func(data []byte) []byte { data[7] ^= 1; return data })
	held := hold(damaged, false, "unverified")
	if _, err := store.OpenOriginal(context.Background(), damaged, true); !errors.Is(err, domain.ErrNotFound) {
		t.Error("a corrupt original was served", err)
	}
	if quarantined := storeQuarantined(t, fixture.root, damaged); len(quarantined) != 1 || sweepArea(t, fixture.root, damaged) != "" {
		t.Errorf("a corrupt original a reader holds was not quarantined: %v, %q", quarantined, sweepArea(t, fixture.root, damaged))
	}
	if data := storeRead(t, held); len(data) != len(damagedContent) {
		t.Error("the reader of a quarantined original lost bytes", len(data))
	}
	if stats := store.Stats(); stats.RemoveErrors != 0 || stats.Released != 2 || stats.Restored != 1 || stats.Reclaimed != 1 || stats.Corrupt != 1 {
		t.Errorf("moves and deletions of held originals %+v", stats)
	}
	sweepAccounting(t, fixture.root, store)
}

// The reclamation job is a valid per-instance background task on the I/O
// budget, and one run is one pass whose outcome reaches the report.
func TestOriginalSweepTaskIsAValidPerInstanceBackgroundTask(t *testing.T) {
	source, scratch := imageSourceFixture(t)
	refs := newSweepRefs()
	if _, err := (*Processor)(nil).OriginalSweepTask(refs, nil); !errors.Is(err, domain.ErrInvalid) {
		t.Error("task without a processor", err)
	}
	if _, err := processorTestNew(t, processorTestOptions(scratch)).OriginalSweepTask(refs, nil); !errors.Is(err, domain.ErrInvalid) {
		t.Error("task without a store", err)
	}
	store, root := assetTestStore(t, source, 16<<20)
	options := processorTestOptions(scratch)
	options.Store = store
	processor := processorTestNew(t, options)
	if _, err := processor.OriginalSweepTask(nil, nil); !errors.Is(err, domain.ErrInvalid) {
		t.Error("task without references", err)
	}
	var reports []OriginalSweep
	var reported []error
	task, err := processor.OriginalSweepTask(refs, func(ctx context.Context, sweep OriginalSweep, err error) {
		if ctx == nil {
			t.Error("report without the run context")
		}
		reports, reported = append(reports, sweep), append(reported, err)
	})
	if err != nil || task.Validate() != nil {
		t.Fatal("sweep task", err)
	}
	if task.Kind != domain.JobImageOriginalSweep || task.Cluster || domain.BackgroundJobClusterWide(task.Kind) || task.Class != app.WorkIO ||
		task.Interval != 6*time.Hour || task.IdleWait || task.Wake != nil || task.StopGrace != 0 {
		t.Errorf("sweep task shape %+v", task)
	}
	digest := sweepPut(t, store, "an orphan original from a failed upload")
	name := hex.EncodeToString(digest[:])
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Join(root, "originals", name[:2], name), old, old); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if again, err := task.Run(ctx, ctx); again || err != nil {
		t.Fatal("sweep run", again, err)
	}
	if len(reports) != 1 || reports[0].Released != 1 || reported[0] != nil || sweepArea(t, root, digest) != "released" {
		t.Errorf("one run is one pass: %+v %v, original in %q", reports, reported, sweepArea(t, root, digest))
	}
	// The pass gets past the check for image rows, and its first reference
	// query, the batch of released/, fails: the error fails the run and
	// reaches the report, and the released orphan stays.
	refs.failQuery(0, domain.ErrDatabase)
	if _, err := task.Run(ctx, ctx); !errors.Is(err, domain.ErrDatabase) || len(reported) != 2 || !errors.Is(reported[1], domain.ErrDatabase) ||
		refs.queries() != 1 || sweepArea(t, root, digest) != "released" {
		t.Errorf("a failed pass: %v, reported %v after %d reference queries", err, reported, refs.queries())
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := task.Run(cancelled, cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled run: %v", err)
	}
	if _, err := SweepOriginals(ctx, store, refs, 0, time.Hour); !errors.Is(err, domain.ErrInvalid) {
		t.Error("a pass without a release age", err)
	}
}

// sweepMoveToReleased moves an original into released/ the way phase one
// does, without the sweep.
func sweepMoveToReleased(t *testing.T, root string, digest [32]byte) {
	t.Helper()
	from, to := filepath.Join(root, storeOriginalName(storeOriginalsDir, digest)), filepath.Join(root, storeOriginalName(storeReleasedDir, digest))
	if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// A released original is still stored: HasOriginal sees it, a read serves it
// and moves it back, and a put of the same bytes stores them below
// originals/ and drops the released copy, so no duplicate is left.
func TestStoreReadsAndPutsClaimReleasedOriginals(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	store := sweepStore(t, fixture, clock)
	read, put := "released original a request reads", "released original uploaded again"
	r, p := sweepPut(t, store, read), sweepPut(t, store, put)
	sweepMoveToReleased(t, fixture.root, r)
	sweepMoveToReleased(t, fixture.root, p)
	clock.add(time.Hour)
	if !store.HasOriginal(r) || !store.HasOriginal(p) {
		t.Error("a released original is not reported as stored")
	}
	object, err := store.OpenOriginal(context.Background(), r, true)
	if err != nil || string(storeRead(t, object)) != read {
		t.Fatal("read a released original", err)
	}
	if got := sweepArea(t, fixture.root, r); got != "originals" || !sweepModified(t, fixture.root, storeOriginalsDir, r).Equal(clock.get()) {
		t.Errorf("the read left the original in %q or did not claim it", got)
	}
	if again, _, err := store.PutOriginal(context.Background(), strings.NewReader(put), 1<<20); err != nil || again != p {
		t.Fatal("put a released original again", err)
	}
	if got := sweepArea(t, fixture.root, p); got != "originals" || !sweepModified(t, fixture.root, storeOriginalsDir, p).Equal(clock.get()) {
		t.Errorf("the put left the original in %q or did not claim it", got)
	}
	if stats := store.Stats(); stats.Restored != 1 || stats.OriginalEntries != 2 || stats.OriginalMisses != 0 || stats.OriginalHits != 1 {
		t.Errorf("store after the claims %+v", stats)
	}
	sweepAccounting(t, fixture.root, store)
	// A put of bytes whose released copy is a duplicate of the name below
	// originals/ drops that copy too.
	duplicate := filepath.Join(fixture.root, storeOriginalName(storeReleasedDir, r))
	if err := os.WriteFile(duplicate, []byte(read), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	reopened := sweepStore(t, fixture, clock)
	sweepPut(t, reopened, read)
	if got := sweepArea(t, fixture.root, r); got != "originals" {
		t.Errorf("a deduplicated put kept the released duplicate: %q", got)
	}
	sweepAccounting(t, fixture.root, reopened)
	if _, err := reopened.OpenOriginal(context.Background(), sha256.Sum256([]byte("never stored")), true); !errors.Is(err, domain.ErrNotFound) {
		t.Error("an original in neither area opened", err)
	}
}

// sweepWrite writes content as the copy of digest below area, modified at
// modified, behind the store's back: before it opens, or while it runs, as
// an operator's copy does.
func sweepWrite(t *testing.T, root, area string, digest [32]byte, content []byte, modified time.Time) {
	t.Helper()
	path := filepath.Join(root, storeOriginalName(area, digest))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

// A restore does not take the copy below originals/ on trust either: when
// both names hold a copy of a referenced original, the one below originals/
// is rehashed before the released one is dropped. A damaged copy there is
// quarantined and the released copy moves back, so the original stays
// servable instead of losing its only good bytes.
func TestStoreSweepRestoreRehashesTheCopyItWouldKeep(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	store := sweepStore(t, fixture, clock)
	content := []byte(strings.Repeat("an original a restored database references again ", 64))
	digest := sweepPut(t, store, string(content))
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	damaged := bytes.Clone(content)
	damaged[200] ^= 1
	sweepWrite(t, fixture.root, storeOriginalsDir, digest, damaged, clock.get())
	sweepWrite(t, fixture.root, storeReleasedDir, digest, content, clock.get())
	store = sweepStore(t, fixture, clock)
	clock.add(time.Hour)
	if got := sweepPass(t, store, newSweepRefs(digest)); got.Restored != 1 || sweepArea(t, fixture.root, digest) != "originals" {
		t.Errorf("restore over a damaged copy %+v, %q", got, sweepArea(t, fixture.root, digest))
	}
	object, err := store.OpenOriginal(context.Background(), digest, true)
	if err != nil {
		t.Fatal("the restore kept the damaged copy and dropped the good one", err)
	}
	if !bytes.Equal(storeRead(t, object), content) {
		t.Error("the restored original does not hold the right bytes")
	}
	if kept := storeQuarantined(t, fixture.root, digest); len(kept) != 1 {
		t.Error("the damaged copy was not set aside", kept)
	}
	if stats := store.Stats(); stats.Corrupt != 1 || stats.OriginalEntries != 1 || stats.RemoveErrors != 0 {
		t.Errorf("accounting after the restore %+v", stats)
	}
	sweepAccounting(t, fixture.root, store)
}

// A release never destroys the copy that may be the good one: when released/
// already holds a copy, the copy below originals/ is rehashed before it
// replaces it. A damaged copy below originals/, truncated or of the same
// length, is quarantined and the released copy stays as the original's copy,
// its grace period starting now; a matching copy moves over a damaged
// released one, which is quarantined. Either way a database that references
// the original again gets its right bytes back.
func TestStoreSweepReleaseNeverOverwritesTheGoodCopy(t *testing.T) {
	good := []byte(strings.Repeat("good original bytes ", 64))
	flipped := bytes.Clone(good)
	flipped[300] ^= 1
	for name, test := range map[string]struct {
		original, released, quarantined []byte
	}{
		"truncated copy below originals/":         {good[:100], good, good[:100]},
		"same-length damage below originals/":     {flipped, good, flipped},
		"released copy of another length damaged": {good, []byte("damaged"), []byte("damaged")},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newStoreFixture(t)
			clock := newSweepClock()
			digest := sha256.Sum256(good)
			sweepWrite(t, fixture.root, storeOriginalsDir, digest, test.original, clock.get())
			sweepWrite(t, fixture.root, storeReleasedDir, digest, test.released, clock.get())
			store := sweepStore(t, fixture, clock)
			clock.add(48 * time.Hour)
			refs := newSweepRefs()
			if got := sweepPass(t, store, refs); got.Released != 1 || got.Reclaimed != 0 || sweepArea(t, fixture.root, digest) != "released" {
				t.Errorf("release over an existing released copy %+v, %q", got, sweepArea(t, fixture.root, digest))
			}
			data, err := os.ReadFile(filepath.Join(fixture.root, storeOriginalName(storeReleasedDir, digest)))
			if err != nil || !bytes.Equal(data, good) {
				t.Fatalf("the released copy holds %d bytes, not the %d good ones (%v)", len(data), len(good), err)
			}
			if got := sweepModified(t, fixture.root, storeReleasedDir, digest); !got.Equal(clock.get()) {
				t.Errorf("the release did not start the grace period of the kept copy: %v", got)
			}
			kept := storeQuarantined(t, fixture.root, digest)
			if len(kept) != 1 {
				t.Fatal("the damaged copy was not set aside", storeFiles(t, fixture.root))
			}
			if data, err := os.ReadFile(filepath.Join(fixture.root, "tmp", kept[0])); err != nil || !bytes.Equal(data, test.quarantined) {
				t.Error("the quarantine copy does not hold the damaged bytes", err)
			}
			if stats := store.Stats(); stats.Corrupt != 1 || stats.RemoveErrors != 0 {
				t.Errorf("release accounting %+v", stats)
			}
			sweepAccounting(t, fixture.root, store)

			refs.set(digest, true)
			if got := sweepPass(t, store, refs); got.Restored != 1 || sweepArea(t, fixture.root, digest) != "originals" {
				t.Errorf("restore of the referenced original %+v", got)
			}
			object, err := store.OpenOriginal(context.Background(), digest, true)
			if err != nil {
				t.Fatal("the referenced original cannot be served after the restore", err)
			}
			if !bytes.Equal(storeRead(t, object), good) {
				t.Error("the restored original does not hold the good bytes")
			}
			sweepAccounting(t, fixture.root, store)
		})
	}
}

// A copy below originals/ that cannot be read cannot prove it is the good
// one: the release keeps both copies as they are, the original's mtime
// included, and the next pass, once the copy reads again, releases it over
// the released duplicate.
func TestStoreSweepReleaseKeepsBothCopiesOnAReadError(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	content := []byte(strings.Repeat("an original on a flaky disk ", 64))
	digest := sha256.Sum256(content)
	sweepWrite(t, fixture.root, storeOriginalsDir, digest, content, clock.get())
	sweepWrite(t, fixture.root, storeReleasedDir, digest, content, clock.get())
	written := clock.get()
	name := storeOriginalName(storeOriginalsDir, digest)
	var failReads atomic.Bool
	store := sweepStore(t, fixture, clock, func(s *Store) {
		next := s.openName
		s.openName = func(opened string) (*os.File, error) {
			if failReads.Load() && filepath.Clean(opened) == name {
				// A handle whose reads fail, as with EIO from a flaky disk.
				return os.OpenFile(filepath.Join(fixture.root, opened), os.O_WRONLY, 0)
			}
			return next(opened)
		}
	})
	clock.add(48 * time.Hour)
	refs := newSweepRefs()
	failReads.Store(true)
	if got := sweepPass(t, store, refs); got.Released != 0 || sweepArea(t, fixture.root, digest) != "both" {
		t.Errorf("a release over a copy it could not read %+v, %q", got, sweepArea(t, fixture.root, digest))
	}
	if !sweepModified(t, fixture.root, storeOriginalsDir, digest).Equal(written) || len(storeQuarantined(t, fixture.root, digest)) != 0 {
		t.Error("a read error changed the mtime or quarantined a copy")
	}
	if stats := store.Stats(); stats.Corrupt != 0 {
		t.Errorf("a read error was counted as corruption %+v", stats)
	}
	failReads.Store(false)
	if got := sweepPass(t, store, refs); got.Released != 1 || sweepArea(t, fixture.root, digest) != "released" {
		t.Errorf("the next pass did not release the original %+v, %q", got, sweepArea(t, fixture.root, digest))
	}
	sweepAccounting(t, fixture.root, store)
}

// Names the store did not write are never replaced, and duplicates keep the
// accounting exact: a release replaces an older released copy of the same
// bytes, a directory in the way of a move keeps the original where it is,
// and once the copy below originals/ verifies, a released copy of another
// length is provably damaged and is quarantined, not kept next to it.
func TestStoreSweepKeepsForeignNamesAndDuplicatesExact(t *testing.T) {
	fixture := newStoreFixture(t)
	clock := newSweepClock()
	store := sweepStore(t, fixture, clock)
	duplicated, blocked := "original with a stale released copy", "original whose released name is taken"
	d, b := sweepPut(t, store, duplicated), sweepPut(t, store, blocked)
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Left by a crash between a put and the removal of its released copy,
	// and by an operator.
	for digest, content := range map[[32]byte]string{d: duplicated} {
		path := filepath.Join(fixture.root, storeOriginalName(storeReleasedDir, digest))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	taken := filepath.Join(fixture.root, storeOriginalName(storeReleasedDir, b))
	if err := os.MkdirAll(taken, 0700); err != nil {
		t.Fatal(err)
	}
	store = sweepStore(t, fixture, clock)
	sweepAccounting(t, fixture.root, store)
	clock.add(48 * time.Hour)
	refs := newSweepRefs()
	if got := sweepPass(t, store, refs); got.Released != 1 {
		t.Errorf("pass over a duplicate and a taken name %+v", got)
	}
	if sweepArea(t, fixture.root, d) != "released" || sweepArea(t, fixture.root, b) != "originals" {
		t.Errorf("the duplicate is in %q, the blocked original in %q", sweepArea(t, fixture.root, d), sweepArea(t, fixture.root, b))
	}
	if info, err := os.Lstat(taken); err != nil || !info.IsDir() {
		t.Error("the foreign name in released/ changed", err)
	}
	sweepAccounting(t, fixture.root, store)

	// A released copy of another length is set aside when the original comes
	// back and the copy below originals/ verifies.
	stale := filepath.Join(fixture.root, storeOriginalName(storeReleasedDir, d))
	if err := os.Rename(stale, filepath.Join(fixture.root, storeOriginalName(storeOriginalsDir, d))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	store = sweepStore(t, fixture, clock)
	refs.set(d, true)
	if got := sweepPass(t, store, refs); got.Restored != 1 || sweepArea(t, fixture.root, d) != "originals" {
		t.Errorf("a released copy of another length was kept or moved %+v, %q", got, sweepArea(t, fixture.root, d))
	}
	kept := storeQuarantined(t, fixture.root, d)
	if len(kept) != 1 {
		t.Fatal("the damaged released copy was not set aside", kept)
	}
	if data, err := os.ReadFile(filepath.Join(fixture.root, "tmp", kept[0])); err != nil || string(data) != "damaged" {
		t.Error("the quarantine copy does not hold the damaged released bytes", err)
	}
	object, err := store.OpenOriginal(context.Background(), d, true)
	if err != nil || string(storeRead(t, object)) != duplicated {
		t.Fatal("the original below originals/ after the pass", err)
	}
	if stats := store.Stats(); stats.Corrupt != 1 || stats.RemoveErrors != 0 {
		t.Errorf("accounting after the quarantine %+v", stats)
	}
	sweepAccounting(t, fixture.root, store)
}
