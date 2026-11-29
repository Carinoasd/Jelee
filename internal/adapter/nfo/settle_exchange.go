package nfo

import (
	"bytes"
	"errors"
	"io"
	"os"
)

// nfoExchangeOutcome is what an exchange of a staged name with the target left.
type nfoExchangeOutcome uint8

const (
	// Nothing moved; the caller may use the plain rename.
	nfoExchangeUnavailable nfoExchangeOutcome = iota
	// The target holds the staged object; the staged name holds the object
	// verified at the target before, with its expected bytes.
	nfoExchangeSwapped
	// The target holds an object this step must not displace (changed before
	// the exchange, or swapped back after it); nothing was unlinked.
	nfoExchangeRefused
	// The names could not be proven or restored; recovery or a person decides.
	nfoExchangeIndeterminate
)

// nfoHeldObject keeps one object open across a name operation, so its
// identity cannot be recycled and later observations compare to it exactly.
type nfoHeldObject struct {
	file *os.File
	info os.FileInfo
}

// holdNFOObject opens name read-only while it is a regular file with the
// expected native identity (a zero identity accepts any regular file).
func holdNFOObject(directory *os.Root, name string, expected nfoNativeIdentity) (*nfoHeldObject, error) {
	info, err := directory.Lstat(name)
	if err != nil || !regularNFOFile(info) {
		return nil, ErrChanged
	}
	file, err := directory.OpenFile(name, readOnlyFlags(), 0)
	if err != nil {
		return nil, ErrChanged
	}
	held, err := file.Stat()
	if err == nil && regularNFOFile(held) && os.SameFile(info, held) {
		matches := expected == (nfoNativeIdentity{})
		if !matches {
			identity, idErr := observeNFONativeIdentity(file)
			matches = idErr == nil && identity == expected
		}
		current, pathErr := directory.Lstat(name)
		if matches && pathErr == nil && regularNFOFile(current) && os.SameFile(held, current) {
			return &nfoHeldObject{file: file, info: held}, nil
		}
	}
	_ = file.Close()
	return nil, ErrChanged
}

func (h *nfoHeldObject) close() { _ = h.file.Close() }

// nfoNameHolds reports whether name is a regular file with the expected native
// identity and exactly data, both observed on one held object. The handle is
// closed again before it returns, so the caller may act on the name (Windows
// refuses to remove a file that is still open).
func nfoNameHolds(directory *os.Root, name string, expected nfoNativeIdentity, data []byte) bool {
	held, err := holdNFOObject(directory, name, expected)
	if err != nil {
		return false
	}
	defer held.close()
	return held.holds(data) && held.at(directory, name)
}

// at reports whether name is now this held object, without following links.
func (h *nfoHeldObject) at(directory *os.Root, name string) bool {
	info, err := directory.Lstat(name)
	return err == nil && regularNFOFile(info) && os.SameFile(h.info, info)
}

// holds compares the held object's bytes with data in bounded chunks; size
// and modification time must stay what they were when it was held.
func (h *nfoHeldObject) holds(data []byte) bool {
	before, err := h.file.Stat()
	if err != nil || !sameSourceInfo(h.info, before) || before.Size() != int64(len(data)) {
		return false
	}
	chunk := make([]byte, 32<<10)
	for offset := 0; offset < len(data); {
		n, err := h.file.ReadAt(chunk[:min(len(chunk), len(data)-offset)], int64(offset))
		if n == 0 || !bytes.Equal(chunk[:n], data[offset:offset+n]) || err != nil && !errors.Is(err, io.EOF) {
			return false
		}
		offset += n
	}
	after, err := h.file.Stat()
	return err == nil && sameSourceInfo(before, after)
}

// exchangeNFOSettleTarget swaps staged with target through ops.exchange while
// both objects are held. Afterwards the staged name must hold the object that
// was verified at the target, unchanged; any other displaced object (a
// concurrent foreign replacement, of any type, or an in-place edit) is swapped
// back, so this step never unlinks or hides what another writer put at the
// target. The caller holds the native lock and verified both objects just
// before. Outcomes are decided by the observed names, never by the error.
func exchangeNFOSettleTarget(directory *os.Root, staged, target string, stagedID, targetID nfoNativeIdentity, targetData []byte, ops nfoWriteOperations) (nfoExchangeOutcome, error) {
	if ops.exchange == nil {
		return nfoExchangeUnavailable, nil
	}
	ours, err := holdNFOObject(directory, staged, stagedID)
	if err != nil {
		return nfoExchangeRefused, ErrChanged
	}
	defer ours.close()
	displaced, err := holdNFOObject(directory, target, targetID)
	if err != nil {
		return nfoExchangeRefused, ErrChanged
	}
	defer displaced.close()
	exchangeErr := ops.exchange(directory, staged, target)
	switch {
	case displaced.at(directory, target) && ours.at(directory, staged):
		// Unsupported filesystem, sandbox or transient failure: nothing moved.
		return nfoExchangeUnavailable, exchangeErr
	case ours.at(directory, target) && displaced.at(directory, staged):
		if displaced.holds(targetData) {
			return nfoExchangeSwapped, nil
		}
		// Edited in place after its verification: put it back.
		return swapBackNFOSettleTarget(directory, staged, target, ours, displaced.at, ops)
	case ours.at(directory, target):
		// Another object was at the target when the names were swapped. A
		// regular file is held so that the swap back is proven exactly; any
		// other entry (a symlink, say) is compared by its directory entry.
		if foreign, err := holdNFOObject(directory, staged, nfoNativeIdentity{}); err == nil {
			defer foreign.close()
			return swapBackNFOSettleTarget(directory, staged, target, ours, foreign.at, ops)
		}
		entry, err := directory.Lstat(staged)
		if err != nil {
			return nfoExchangeIndeterminate, ErrRollback
		}
		return swapBackNFOSettleTarget(directory, staged, target, ours, func(directory *os.Root, name string) bool {
			current, err := directory.Lstat(name)
			return err == nil && os.SameFile(entry, current)
		}, ops)
	case ours.at(directory, staged):
		// The target changed before the exchange took effect, if it did.
		return nfoExchangeRefused, ErrChanged
	}
	return nfoExchangeIndeterminate, ErrRollback
}

// swapBackNFOSettleTarget exchanges the names again. The step is refused
// (nothing of ours at the target, nothing unlinked) only when the displaced
// object is observed back at the target and ours back at the staged name;
// anything else is left to recovery or a person.
func swapBackNFOSettleTarget(directory *os.Root, staged, target string, ours *nfoHeldObject, theirsAt func(*os.Root, string) bool, ops nfoWriteOperations) (nfoExchangeOutcome, error) {
	_ = ops.exchange(directory, staged, target)
	if theirsAt(directory, target) && ours.at(directory, staged) {
		return nfoExchangeRefused, ErrChanged
	}
	return nfoExchangeIndeterminate, ErrRollback
}

// clearNFOSettleLeftovers removes the extra private link a completed exchange
// leaves: the original at the output name after the forward swap, or the
// output at the rollback name after a rollback swap. A name is removed only
// while it holds exactly that object with exactly its expected bytes (the
// original's or the replacement's) and the object's own retained pin still
// links it, so no object loses its last name and an object edited in place
// keeps the private name where a person looks for it. Any other object stays,
// and the verification that follows refuses the state.
func clearNFOSettleLeftovers(directory *os.Root, files nfoCommitFiles, original, replacement []byte, lock *nfoFileLock) error {
	names := files.plan.names()
	for _, leftover := range [2]struct {
		name, pin string
		id        nfoNativeIdentity
		data      []byte
	}{{names[1], names[0], files.plan.target, original}, {names[3], names[2], files.output, replacement}} {
		if _, err := directory.Lstat(leftover.name); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return ErrChanged
		}
		if !nfoNameHolds(directory, leftover.name, leftover.id, leftover.data) {
			continue
		}
		if pin, err := nativeIdentityWithin(directory, leftover.pin); err != nil || pin != leftover.id {
			return ErrChanged
		}
		if !lock.check() {
			return ErrFileLock
		}
		if err := directory.Remove(leftover.name); err != nil {
			return ErrReplace
		}
	}
	return nil
}
