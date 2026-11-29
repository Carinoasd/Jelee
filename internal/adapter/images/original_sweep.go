package images

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
)

// Reference-driven reclamation of originals (G40.5). An original is the only
// copy of its bytes, so the store never decides on its own to delete one:
// only the database can make an original reclaimable, when no store-backed
// item_images row (domain.ItemImageStoreBacked) references its digest, and
// even then deletion takes two phases with a grace period in between.
//
// Phase one moves an original that no such row references, and that nothing
// wrote or claimed for originalReleaseAge, from originals/ to released/; the
// move stamps the mtime, which starts the grace period. Phase two moves back
// every released original that is referenced again, for example after a
// database restore, and deletes those still unreferenced after
// originalReclaimAge in released/. A read of a released original
// (rescueOriginal) and a put of its bytes claim it again.
//
// Every put, move and deletion of one original holds the digest's key lock,
// and every put refreshes the mtime under it. Each move and deletion
// re-checks its condition under that lock, and a deletion asks the database
// once more, for that digest alone. So a put whose row is not committed yet
// never loses its original, and a database restored from a dump taken less
// than originalReclaimAge ago finds every original it references, provided
// the store directory itself was kept.
const (
	// originalReleaseAge is how long an unreferenced original must have been
	// neither written nor claimed before phase one releases it.
	originalReleaseAge = 24 * time.Hour
	// originalReclaimAge is how long a released original stays in released/
	// before phase two deletes it, if it is still unreferenced.
	originalReclaimAge = 7 * 24 * time.Hour
	// originalSweepInterval paces the image_original_sweep background job.
	originalSweepInterval = 6 * time.Hour
)

// OriginalSweep counts one reclamation pass: the originals it checked
// against the references (old ones below originals/, every one below
// released/) and those it released, restored and reclaimed.
type OriginalSweep struct {
	Examined, Released, Restored, Reclaimed int
}

// OriginalSweepTask is the image_original_sweep background job (G41.1): one
// SweepOriginals pass of this processor's store every six hours, holding one
// I/O permit of the shared budget for the pass. The first pass starts six
// hours after the lane, so startup has no extra I/O burst. Every instance
// sweeps its own store directory. report, when not nil, receives the outcome
// of every pass with the run's stop context; the adapter itself does not
// log.
func (p *Processor) OriginalSweepTask(refs app.ImageOriginalReferences, report func(context.Context, OriginalSweep, error)) (app.BackgroundTask, error) {
	if p == nil || p.options.Store == nil || refs == nil {
		return app.BackgroundTask{}, domain.ErrInvalid
	}
	store := p.options.Store
	return app.BackgroundTask{Kind: domain.JobImageOriginalSweep, Interval: originalSweepInterval, Class: app.WorkIO,
		Run: func(stop, _ context.Context) (bool, error) {
			result, err := SweepOriginals(stop, store, refs, originalReleaseAge, originalReclaimAge)
			if report != nil {
				report(stop, result, err)
			}
			return false, err
		}}, nil
}

// SweepOriginals runs one reclamation pass over store. Phase one moves the
// originals that no store-backed row references and that nothing wrote or
// claimed for releaseAge to released/; phase two moves back every released
// original that is referenced again and deletes those still unreferenced
// after reclaimAge in released/. Each move or deletion re-checks its
// condition under the digest's key lock. A failed reference query or a
// cancelled ctx ends the pass; a move or deletion the platform refuses is
// counted in RemoveErrors and left to a later pass.
func SweepOriginals(ctx context.Context, store *Store, refs app.ImageOriginalReferences, releaseAge, reclaimAge time.Duration) (OriginalSweep, error) {
	var result OriginalSweep
	if ctx == nil || store == nil || refs == nil || releaseAge <= 0 || reclaimAge <= 0 {
		return result, domain.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := store.enter(); err != nil {
		return result, err
	}
	defer store.leave()
	now := store.now()
	releaseCutoff, reclaimCutoff := now.Add(-releaseAge), now.Add(-reclaimAge)
	err := store.eachOriginalBatch(ctx, storeOriginalsDir, releaseCutoff, func(batch []storeOriginalFile) error {
		result.Examined += len(batch)
		unreferenced, err := originalReferences(ctx, refs, batch)
		if err != nil {
			return err
		}
		for _, file := range batch {
			if !unreferenced[file.digest] {
				continue
			}
			released, err := store.releaseOriginal(ctx, file.digest, releaseCutoff)
			if err != nil {
				return err
			}
			if released {
				result.Released++
			}
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	err = store.eachOriginalBatch(ctx, storeReleasedDir, time.Time{}, func(batch []storeOriginalFile) error {
		result.Examined += len(batch)
		unreferenced, err := originalReferences(ctx, refs, batch)
		if err != nil {
			return err
		}
		for _, file := range batch {
			var restored, reclaimed bool
			switch {
			case !unreferenced[file.digest]:
				restored, err = store.restore(ctx, file.digest)
			case !file.modified.After(reclaimCutoff):
				reclaimed, restored, err = store.reclaimReleased(ctx, refs, file.digest, reclaimCutoff)
			}
			if err != nil {
				return err
			}
			if restored {
				result.Restored++
			}
			if reclaimed {
				result.Reclaimed++
			}
		}
		return nil
	})
	return result, err
}

// originalReferences asks refs which originals of one batch no store-backed
// row references. Only the digests that were asked count.
func originalReferences(ctx context.Context, refs app.ImageOriginalReferences, batch []storeOriginalFile) (map[[32]byte]bool, error) {
	digests := make([][32]byte, len(batch))
	asked := make(map[[32]byte]bool, len(batch))
	for i, file := range batch {
		digests[i] = file.digest
		asked[file.digest] = true
	}
	answer, err := refs.UnreferencedImageOriginals(ctx, digests)
	if err != nil {
		return nil, err
	}
	unreferenced := make(map[[32]byte]bool, len(answer))
	for _, digest := range answer {
		if asked[digest] {
			unreferenced[digest] = true
		}
	}
	return unreferenced, nil
}

// storeOriginalFile is one original eachOriginalBatch found.
type storeOriginalFile struct {
	digest   [32]byte
	modified time.Time
}

// eachOriginalBatch lists the originals of one area, originals/ or
// released/, whose mtime is not after cutoff (every one for a zero cutoff),
// and hands them to visit in batches of at most storeBatch; directories are
// read in fixed batches too. Only names the store generates are listed.
// visit must not keep the slice; an error from it ends the walk.
func (s *Store) eachOriginalBatch(ctx context.Context, area string, cutoff time.Time, visit func([]storeOriginalFile) error) error {
	batch := make([]storeOriginalFile, 0, storeBatch)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		err := visit(batch)
		batch = batch[:0]
		return err
	}
	err := s.storeEach(ctx, area, func(bucket fs.DirEntry) error {
		if bucket.Type() != os.ModeDir || !storeHexName(bucket.Name(), 2) {
			return nil
		}
		directory := filepath.Join(area, bucket.Name())
		return s.storeEach(ctx, directory, func(entry fs.DirEntry) error {
			name := entry.Name()
			if !entry.Type().IsRegular() || !storeHexName(name, 64) || name[:2] != bucket.Name() {
				return nil
			}
			info, err := entry.Info()
			if err != nil || !cutoff.IsZero() && info.ModTime().After(cutoff) {
				return nil // Moved meanwhile, or written or claimed recently.
			}
			batch = append(batch, storeOriginalFile{digest: storeDecode(name), modified: info.ModTime()})
			if len(batch) == storeBatch {
				return flush()
			}
			return nil
		})
	})
	if err != nil {
		return err
	}
	return flush()
}

// releaseOriginal moves one original from originals/ to released/, unless it
// was written or claimed after cutoff: every put refreshes the mtime under
// the same key lock, so a put since the reference query is seen here. The
// new mtime then marks the release and starts the grace period. A move the
// platform refuses (Windows: a file pinned by another process) keeps the
// original with its old mtime, so the next pass retries it. A copy already
// in released/ is replaced only by a copy that matches the digest.
func (s *Store) releaseOriginal(ctx context.Context, digest [32]byte, cutoff time.Time) (bool, error) {
	unlock, err := s.lockKey(ctx, storeKey{class: storeOriginals, source: digest})
	if err != nil {
		return false, err
	}
	defer unlock()
	name, target := storeOriginalName(storeOriginalsDir, digest), storeOriginalName(storeReleasedDir, digest)
	info, err := s.root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
		return false, nil
	}
	replaced, err := s.root.Lstat(target)
	switch {
	case err == nil && !replaced.Mode().IsRegular():
		return false, nil // Never replace something the store did not write.
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		s.removeErrors.Add(1)
		return false, nil
	case err != nil:
		replaced = nil
	default:
		// A released copy is already there (left by a crash, a put that
		// could not drop it, or an operator); it may be the good one. Only a
		// copy that rehashes to the digest may replace it.
		switch _, err := s.verifyOriginal(ctx, digest, name, info); {
		case err == nil:
			if replaced.Size() != info.Size() {
				// A released copy of another length is damaged: set it aside.
				s.corrupt.Add(1)
				if s.quarantine(digest, target, replaced) != nil {
					return false, nil
				}
				replaced = nil
			}
		case errors.Is(err, errStoreMismatch):
			return s.releaseOverDamaged(digest, name, target, info), nil
		case ctx.Err() != nil:
			return false, ctx.Err()
		default:
			return false, nil // A read error keeps both copies for the next pass.
		}
	}
	bucket := filepath.Dir(target)
	if s.ensureDir(storeReleasedDir) != nil || s.ensureDir(bucket) != nil {
		s.removeErrors.Add(1)
		return false, nil
	}
	now := s.now()
	if s.root.Chtimes(name, now, now) != nil {
		s.removeErrors.Add(1)
		return false, nil
	}
	if s.renameName(name, target) != nil {
		_ = s.root.Chtimes(name, info.ModTime(), info.ModTime())
		s.removeErrors.Add(1)
		return false, nil
	}
	if replaced != nil {
		// An older released copy of the same bytes was replaced.
		s.originalEntries.Add(-1)
		s.originalBytes.Add(-replaced.Size())
	}
	// Best effort: after a crash the original is under one of the two names,
	// and a read or the next pass finds it under either.
	_ = s.syncOriginalName(bucket)
	s.released.Add(1)
	return true, nil
}

// releaseOverDamaged releases an original whose copy at name, below
// originals/, failed verification while released/ holds another copy at
// target: that copy stays as the original's copy, and the damaged one is
// quarantined. It runs under the digest's key lock. The released copy's mtime
// is stamped first, so its grace period starts with this release and a phase
// two in the same pass cannot delete it; a refused step keeps both copies,
// and the next pass retries.
func (s *Store) releaseOverDamaged(digest [32]byte, name, target string, info fs.FileInfo) bool {
	now := s.now()
	if s.root.Chtimes(target, now, now) != nil {
		s.removeErrors.Add(1)
		return false
	}
	s.corrupt.Add(1)
	if s.quarantine(digest, name, info) != nil {
		return false
	}
	s.released.Add(1)
	return true
}

// reclaimReleased deletes one released original that has been in released/
// since cutoff or earlier: the only irreversible step of the reclamation.
// Under the key lock it first asks refs once more, for this digest alone,
// whether a store-backed row references it: a row written without a put
// since the batch query (a database restore or import) is seen here, and the
// original moves back instead. A deletion the platform refuses keeps the
// file for the next pass. It reports whether it deleted the original and
// whether it moved it back.
func (s *Store) reclaimReleased(ctx context.Context, refs app.ImageOriginalReferences, digest [32]byte, cutoff time.Time) (bool, bool, error) {
	unlock, err := s.lockKey(ctx, storeKey{class: storeOriginals, source: digest})
	if err != nil {
		return false, false, err
	}
	defer unlock()
	name := storeOriginalName(storeReleasedDir, digest)
	info, err := s.root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
		return false, false, nil
	}
	unreferenced, err := refs.UnreferencedImageOriginals(ctx, [][32]byte{digest})
	if err != nil {
		return false, false, err
	}
	if len(unreferenced) != 1 || unreferenced[0] != digest {
		return false, s.restoreLocked(ctx, digest), nil
	}
	err = s.removeName(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.removeErrors.Add(1)
		return false, false, nil
	}
	// A name someone else removed meanwhile only leaves the accounting.
	s.originalEntries.Add(-1)
	s.originalBytes.Add(-info.Size())
	if err != nil {
		return false, false, nil
	}
	s.reclaimed.Add(1)
	return true, false, nil
}

// restore moves one released original that a store-backed row references
// again back below originals/.
func (s *Store) restore(ctx context.Context, digest [32]byte) (bool, error) {
	unlock, err := s.lockKey(ctx, storeKey{class: storeOriginals, source: digest})
	if err != nil {
		return false, err
	}
	defer unlock()
	if info, err := s.root.Lstat(storeOriginalName(storeReleasedDir, digest)); err != nil || !info.Mode().IsRegular() {
		return false, nil
	}
	return s.restoreLocked(ctx, digest), nil
}

// restoreLocked moves the released copy of an original back below originals/
// and stamps the mtime, which claims the original like a put. A copy already
// below originals/ is rehashed first: one that matches wins and the released
// copy is dropped as a duplicate, a damaged one is quarantined and the
// released copy moves back in its place, and one that cannot be read keeps
// both. It runs under the digest's key lock and reports whether the original
// is below originals/ and no released copy is left. A move the platform
// refuses keeps the released file, which still serves reads.
func (s *Store) restoreLocked(ctx context.Context, digest [32]byte) bool {
	name, from := storeOriginalName(storeOriginalsDir, digest), storeOriginalName(storeReleasedDir, digest)
	current, err := s.root.Lstat(name)
	switch {
	case err == nil && current.Mode().IsRegular():
		switch _, err := s.verifyOriginal(ctx, digest, name, current); {
		case err == nil:
			if !s.dropReleasedLocked(digest, current.Size()) {
				return false
			}
			s.restored.Add(1)
			return true
		case !errors.Is(err, errStoreMismatch):
			return false
		}
		s.corrupt.Add(1)
		if s.quarantine(digest, name, current) != nil {
			return false
		}
	case err == nil || !errors.Is(err, fs.ErrNotExist):
		return false // A foreign name is never replaced; the original stays released.
	}
	bucket := filepath.Dir(name)
	if s.ensureDir(storeOriginalsDir) != nil || s.ensureDir(bucket) != nil {
		s.removeErrors.Add(1)
		return false
	}
	now := s.now()
	_ = s.root.Chtimes(from, now, now)
	if s.renameName(from, name) != nil {
		s.removeErrors.Add(1)
		return false
	}
	// Best effort: after a crash the original is under one of the two names,
	// and a read or the next pass finds it under either.
	_ = s.syncOriginalName(bucket)
	s.restored.Add(1)
	return true
}

// dropReleasedLocked removes the released copy of an original whose name
// below originals/ holds size bytes that match the digest: the caller has
// just published or rehashed them. It runs under the digest's key lock and
// reports whether no released copy is left. A released copy of the same
// length is a duplicate, or damaged bytes that the verified copy makes
// worthless, and is removed; one of another length is damaged and is
// quarantined, like every original that fails verification.
func (s *Store) dropReleasedLocked(digest [32]byte, size int64) bool {
	name := storeOriginalName(storeReleasedDir, digest)
	info, err := s.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if info.Size() != size {
		s.corrupt.Add(1)
		return s.quarantine(digest, name, info) == nil
	}
	if err := s.removeName(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.removeErrors.Add(1)
		return false
	}
	s.originalEntries.Add(-1)
	s.originalBytes.Add(-info.Size())
	return true
}

// rescueOriginal finds an original that a read missed below originals/.
// Under the digest's key lock it looks there again (a put or a restore may
// have won), then moves a released copy back (restoreLocked): a read claims
// an original like a put does. A released copy that cannot be moved is
// served in place. It returns the open file and the name it was opened
// under; a missing original is fs.ErrNotExist.
func (s *Store) rescueOriginal(ctx context.Context, digest [32]byte) (*os.File, string, error) {
	unlock, err := s.lockKey(ctx, storeKey{class: storeOriginals, source: digest})
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	name, released := storeOriginalName(storeOriginalsDir, digest), storeOriginalName(storeReleasedDir, digest)
	if file, err := s.openName(name); !errors.Is(err, fs.ErrNotExist) {
		return file, name, err
	}
	info, err := s.root.Lstat(released)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", fs.ErrNotExist // Never read something the store did not write.
	}
	if s.restoreLocked(ctx, digest) {
		file, err := s.openName(name)
		return file, name, err
	}
	file, err := s.openName(released)
	return file, released, err
}
