package legacyignore

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"unicode/utf8"
)

// BatchVersion pins the private helper wire format, not the source syntax.
const BatchVersion = "JIG2"

// Batch frame limits: source text bytes, path count, bytes per path and the
// whole encoded frame. Encoders and decoders reject anything larger.
const (
	MaxBatchSourceBytes = 384 << 10
	MaxBatchPaths       = 128
	MaxBatchPathBytes   = 4096
	MaxBatchBytes       = 1 << 20
)

// ErrBatch reports a malformed or oversized batch frame or source.
var ErrBatch = errors.New("legacy_ignore_invalid_batch")

// Batch contains decoded source text and upstream-style full paths. It grants
// no filesystem access; lookup, decoding, root bounds and no-follow belong to
// the caller. A helper must evaluate the whole batch under a resource limit.
// Strings and slice storage are owned by the caller and must remain immutable
// during encoding. Never log the wire representation.
type Batch struct {
	Source string
	Paths  []string
}

// String redacts the batch so formatting never prints source or paths.
func (Batch) String() string { return "legacy ignore batch (data redacted)" }

// GoString redacts the batch for %#v as well.
func (Batch) GoString() string { return "legacy ignore batch (data redacted)" }

func batchStringValid(s string, limit int, empty bool) bool {
	return (empty || len(s) > 0) && len(s) <= limit && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// appendCount appends a little-endian uint32 count or line number. Callers
// have already validated value against this package's limits, all far below
// 2^32; the range check makes the conversion provably exact and reports
// false instead of truncating if that validation were ever skipped.
func appendCount(out []byte, value int) ([]byte, bool) {
	if value < 0 || value > math.MaxUint32 {
		return nil, false
	}
	return binary.LittleEndian.AppendUint32(out, uint32(value)), true
}

// Rule text may contain literal NUL, as accepted by the pinned text reader and
// regex library. Paths remain NUL-free; source is never used as a path or argv.
func batchSourceValid(s string) bool { return len(s) <= MaxBatchSourceBytes && utf8.ValidString(s) }

// EncodeBatch creates one bounded frame. No executable, argv, environment,
// resource-limit override or filename-to-open can be supplied by this frame.
func EncodeBatch(ctx context.Context, batch Batch) ([]byte, error) {
	if ctx == nil {
		return nil, ErrBatch
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !batchSourceValid(batch.Source) || len(batch.Paths) < 1 || len(batch.Paths) > MaxBatchPaths {
		return nil, ErrBatch
	}
	size := len(BatchVersion) + 4 + len(batch.Source) + 4
	for _, path := range batch.Paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !batchStringValid(path, MaxBatchPathBytes, false) {
			return nil, ErrBatch
		}
		size += 4 + len(path)
	}
	if size > MaxBatchBytes {
		return nil, ErrBatch
	}
	out := make([]byte, 0, size)
	out = append(out, BatchVersion...)
	out, ok := appendCount(out, len(batch.Source))
	if !ok {
		return nil, ErrBatch
	}
	out = append(out, batch.Source...)
	if out, ok = appendCount(out, len(batch.Paths)); !ok {
		return nil, ErrBatch
	}
	for _, path := range batch.Paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if out, ok = appendCount(out, len(path)); !ok {
			return nil, ErrBatch
		}
		out = append(out, path...)
	}
	return out, nil
}

// DecodeBatch validates every count before allocating and rejects trailing or
// concatenated frames. It copies strings, so mutation of data cannot alter the
// validated request. The caller must bound any I/O before passing data here.
func DecodeBatch(ctx context.Context, data []byte) (Batch, error) {
	if ctx == nil {
		return Batch{}, ErrBatch
	}
	if err := ctx.Err(); err != nil {
		return Batch{}, err
	}
	if len(data) > MaxBatchBytes || len(data) < 12 || !bytes.Equal(data[:4], []byte(BatchVersion)) {
		return Batch{}, ErrBatch
	}
	remaining := data[4:]
	readString := func(limit int, source bool) (string, bool) {
		if len(remaining) < 4 {
			return "", false
		}
		// A uint32 always fits int on 64-bit builds; the negative check keeps
		// a 32-bit build from wrapping into a bogus length.
		count := int(binary.LittleEndian.Uint32(remaining))
		remaining = remaining[4:]
		if count < 0 || count > limit || count > len(remaining) {
			return "", false
		}
		s := string(remaining[:count])
		remaining = remaining[count:]
		if source {
			return s, batchSourceValid(s)
		}
		return s, batchStringValid(s, limit, false)
	}
	source, ok := readString(MaxBatchSourceBytes, true)
	if !ok || len(remaining) < 4 {
		return Batch{}, ErrBatch
	}
	count := binary.LittleEndian.Uint32(remaining)
	remaining = remaining[4:]
	if count < 1 || count > MaxBatchPaths {
		return Batch{}, ErrBatch
	}
	paths := make([]string, 0, int(count))
	for i := uint32(0); i < count; i++ {
		if err := ctx.Err(); err != nil {
			return Batch{}, err
		}
		path, ok := readString(MaxBatchPathBytes, false)
		if !ok {
			return Batch{}, ErrBatch
		}
		paths = append(paths, path)
	}
	if len(remaining) != 0 {
		return Batch{}, ErrBatch
	}
	return Batch{Source: source, Paths: paths}, nil
}
