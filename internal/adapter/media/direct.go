// Package media delivers authorized original resources without transformations.
package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/tracing"
)

// Source is returned by a trusted repository after applying its ACL in SQL.
// RelativePath uses slash separators. Neither path belongs in an API response.
type Source struct {
	Root         string
	RelativePath string
	ContentType  string
	// ETag may contain a quoted strong content revision from the probe/index.
	// Leave empty when no reliable content revision has been calculated.
	ETag string
	// DeviceID is the device reported by the session's native login; empty
	// when none was reported. It only groups streams for device limits.
	DeviceID string
	// Limits are the user's delivery overrides; nil fields follow Options.Limits.
	Limits domain.DeliveryLimits
	// ShareStreams is the concurrent playback cap of a share guest (G48.6);
	// 0 for everyone else. Unlike Limits it is part of the share's grant, so
	// it applies whatever the stream limit switch and developer mode say.
	ShareStreams int
	// Charset is the detected charset of an external text subtitle. It is
	// only reported as a Content-Type parameter; the bytes are never
	// converted.
	Charset string
	// SubtitleKind is the content kind of an external ".sub" (VobSub data
	// or MicroDVD text); it only selects the Content-Type.
	SubtitleKind string
	// Language is the recorded language of an external track and
	// PairedTrackID the ".sub" data file paired with a VobSub ".idx". They
	// let subtitle OCR read an authorized external bitmap subtitle (G15.6)
	// and are never sent to a client.
	Language      string
	PairedTrackID string
	// SeekIndex is where the container keeps its start and seek index (an
	// MP4 movie box, Matroska Cues), as read for one file stamp (G10.6). It
	// only guides read-ahead advice and is ignored unless the opened file
	// still has that stamp; a zero Length means unknown.
	SeekIndex SeekIndex
}

// SeekIndex is a byte range of a media file and the file stamp (size and
// modification time) it was read against.
type SeekIndex struct {
	Offset, Length         int64
	Size, ModifiedUnixNano int64
}

// Resolver must apply authorization in its lookup, check enabled users and
// sessions, and return ErrNotFound for missing or invisible sources alike.
type Resolver interface {
	Resolve(context.Context, access.Principal, string) (Source, error)
	// ResolveTrack binds one external subtitle or audio file of a source
	// (G10.9). It applies the same checks as Resolve to the source and also
	// returns ErrNotFound when the track does not belong to that source or is
	// of another kind. The handler derives the content type from the file
	// extension and ignores the returned ContentType. ETag follows the rules
	// of Source: leave it empty without a verified content revision.
	ResolveTrack(ctx context.Context, principal access.Principal, sourceID string, kind TrackKind, trackID string) (Source, error)
}

// Options configures a Handler: admission (Budget, MaxConcurrent), lookup and
// write timeouts, the error writer, session and playback limits, the copy
// buffer, read-ahead advice and the media log. WriteError is required.
type Options struct {
	Budget        app.WorkBudget
	MaxConcurrent int
	LookupTimeout time.Duration
	WriteTimeout  time.Duration
	WriteError    func(http.ResponseWriter, *http.Request, error)
	// Sessions, when set, is polled every SessionCheckInterval (default 5s)
	// while a stream runs; a revoked session cuts the stream (G07.4).
	Sessions             SessionChecker
	SessionCheckInterval time.Duration
	// Limits are the concurrent playback and bandwidth limits (G07.4, G45.4).
	Limits Limits
	// Clock defaults to the system clock.
	Clock Clock
	// ExtractTimeout bounds a lookup that may extract an embedded item
	// (ServeExtracted); zero means DefaultExtractTimeout.
	ExtractTimeout time.Duration
	// BufferSize is the per-stream copy buffer of the buffered path (TLS,
	// bandwidth limits, platforms without sendfile, multipart ranges); zero
	// means DefaultBufferSize. It must be within MinBufferSize..MaxBufferSize.
	BufferSize int
	// PrefetchBytes is the read-ahead advice given when a GET opens a file
	// (G10.6): that many bytes from the first requested offset and, for a
	// request from the start, the recorded seek index. Zero disables the
	// advice. It never changes the bytes sent; on platforms without
	// posix_fadvise it does nothing.
	PrefetchBytes int64
	// Logger receives the media log (G46.3, medialog.go): one record per
	// authenticated delivery in the media scope. Nil writes none.
	Logger *slog.Logger
}

// Copy buffer bounds. The 32 KiB default matches the development baseline
// (docs/evidence/direct-play-latency-linux.txt), where buffer size did not
// change first-byte latency; larger buffers only trade memory for fewer
// system calls on the buffered path.
const (
	DefaultBufferSize = 32 << 10
	MinBufferSize     = 16 << 10
	MaxBufferSize     = 1 << 20
	// MaxPrefetchBytes bounds PrefetchBytes; prefetchIndexMax bounds the
	// advice for a recorded seek index.
	MaxPrefetchBytes = 64 << 20
	prefetchIndexMax = 16 << 20
)

// Handler serves resolved media files directly (byte ranges, conditional
// requests, bandwidth and session limits). It is safe for concurrent use.
type Handler struct {
	resolver Resolver
	slots    chan struct{}
	options  Options
	buffers  sync.Pool
	clock    Clock
	limiter  *limiter
	// advise gives one read-ahead advice; tests record the calls.
	advise func(file *os.File, offset, length int64)
}

// NewHandler validates options and returns a Handler backed by resolver; an
// invalid combination returns an error wrapping ErrInvalidRequest.
func NewHandler(resolver Resolver, options Options) (*Handler, error) {
	if resolver == nil || options.WriteError == nil || options.MaxConcurrent < 1 || options.WriteTimeout <= 0 || options.LookupTimeout < 0 {
		return nil, fmt.Errorf("direct delivery options: %w", ErrInvalidRequest)
	}
	if options.SessionCheckInterval < 0 {
		return nil, fmt.Errorf("direct delivery session check interval: %w", ErrInvalidRequest)
	}
	if err := options.Limits.validate(); err != nil {
		return nil, err
	}
	if options.BufferSize == 0 {
		options.BufferSize = DefaultBufferSize
	}
	if options.BufferSize < MinBufferSize || options.BufferSize > MaxBufferSize || options.PrefetchBytes < 0 || options.PrefetchBytes > MaxPrefetchBytes {
		return nil, fmt.Errorf("direct delivery buffer options: %w", ErrInvalidRequest)
	}
	if options.LookupTimeout == 0 {
		options.LookupTimeout = 5 * time.Second
	}
	if options.SessionCheckInterval == 0 {
		options.SessionCheckInterval = DefaultSessionCheckInterval
	}
	clock := options.Clock
	if clock == nil {
		clock = systemClock{}
	}
	return &Handler{resolver: resolver, slots: make(chan struct{}, options.MaxConcurrent), options: options, clock: clock, limiter: newLimiter(options.Limits, clock), advise: adviseWillNeed,
		buffers: sync.Pool{New: func() any { buffer := make([]byte, options.BufferSize); return &buffer }},
	}, nil
}

// ServeSource accepts an opaque identifier already validated by the HTTP route.
// It deliberately accepts no request-supplied filesystem path or root.
func (h *Handler) ServeSource(w http.ResponseWriter, r *http.Request, sourceID string) {
	h.serve(w, r, sourceID, func(ctx context.Context, principal access.Principal) (Source, error) {
		return h.resolver.Resolve(ctx, principal, sourceID)
	})
}

// ServeTrack delivers one external subtitle or audio file of a source as it
// is (G10.9, G15.5, G16.4), through the same checks, limits, revocation and
// copy paths as ServeSource. A track counts as part of its source's playback:
// a session fetching the video and its sidecars holds one playback slot.
func (h *Handler) ServeTrack(w http.ResponseWriter, r *http.Request, sourceID string, kind TrackKind, trackID string) {
	if !kind.valid() || trackID == "" {
		// A malformed call is answered like a missing source, after the
		// authentication and session checks in serve.
		sourceID = ""
	}
	h.serve(w, r, sourceID, func(ctx context.Context, principal access.Principal) (Source, error) {
		source, err := h.resolver.ResolveTrack(ctx, principal, sourceID, kind, trackID)
		if err != nil {
			return Source{}, err
		}
		source.ContentType = TrackContentType(kind, path.Ext(source.RelativePath), source.Charset, source.SubtitleKind)
		return source, nil
	})
}

// serve runs one delivery in its own span (G46.6): a child of the request
// span, so lookups, revocation and the copy share the request trace.
func (h *Handler) serve(w http.ResponseWriter, r *http.Request, sourceID string, resolve func(context.Context, access.Principal) (Source, error)) {
	h.serveWithin(w, r, sourceID, h.options.LookupTimeout, resolve)
}

// serveWithin is serve with an explicit lookup bound; only extraction, which
// may copy a track out of a whole source, uses a longer one.
func (h *Handler) serveWithin(w http.ResponseWriter, r *http.Request, sourceID string, lookup time.Duration, resolve func(context.Context, access.Principal) (Source, error)) {
	ctx, span := tracing.Default().Start(r.Context(), "media.direct", "media")
	defer span.End("")
	h.deliver(w, r.WithContext(ctx), sourceID, lookup, resolve) //nolint:contextcheck // ctx is r.Context() with the delivery span added
}

func (h *Handler) deliver(w http.ResponseWriter, r *http.Request, sourceID string, lookup time.Duration, resolve func(context.Context, access.Principal) (Source, error)) {
	w.Header().Del("Content-Disposition")
	principal, authenticated := access.PrincipalFromContext(r.Context())
	if !authenticated {
		h.options.WriteError(w, r, ErrUnauthenticated)
		return
	}
	if principal.Kind != access.ClientNative {
		h.options.WriteError(w, r, ErrPlaybackDenied)
		return
	}
	// G46.3: the media record of this delivery; every refusal below goes
	// through fail so the record carries its code.
	rec := &streamRecord{started: time.Now()}
	defer h.logStream(r, sourceID, rec)
	fail := func(w http.ResponseWriter, r *http.Request, err error) {
		rec.code = mediaCode(err)
		h.options.WriteError(w, r, err)
	}
	if err := GuardProduction(r); err != nil {
		fail(w, r, err)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		fail(w, r, ErrMethodNotAllowed)
		return
	}
	if sourceID == "" {
		fail(w, r, ErrNotFound)
		return
	}
	if value := r.Header.Get("Range"); len(value) > 4096 || strings.Count(value, ",") >= 16 {
		fail(w, r, ErrInvalidRange)
		return
	}
	if r.Context().Err() != nil {
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		w.Header().Set("Retry-After", "1")
		fail(w, r, ErrBusy)
		return
	}
	lookupCtx, cancelLookup := context.WithTimeout(r.Context(), lookup)
	source, err := resolve(lookupCtx, principal)
	lookupErr := lookupCtx.Err()
	cancelLookup()
	if errors.Is(lookupErr, context.DeadlineExceeded) && r.Context().Err() == nil {
		fail(w, r, ErrLookupTimeout)
		return
	}
	if err != nil {
		if r.Context().Err() == nil {
			fail(w, r, fmt.Errorf("resolve media: %w", err))
		}
		return
	}
	if r.Context().Err() != nil {
		return
	}
	// HEAD sends no media, so it is neither counted nor throttled.
	var admitted *admission
	if r.Method == http.MethodGet {
		if admitted, err = h.limiter.admit(principal, sourceID, source); err != nil {
			fail(w, r, err)
			return
		}
		defer admitted.release()
	}
	if h.options.Budget != nil {
		waitCtx, cancelWait := context.WithTimeout(r.Context(), h.options.LookupTimeout)
		release, budgetErr := h.options.Budget.Acquire(waitCtx, app.WorkIO)
		cancelWait()
		if budgetErr != nil {
			if r.Context().Err() != nil {
				return
			}
			if errors.Is(budgetErr, domain.ErrResourceBusy) || errors.Is(budgetErr, context.DeadlineExceeded) {
				w.Header().Set("Retry-After", "1")
				fail(w, r, ErrBusy)
			} else {
				fail(w, r, ErrIO)
			}
			return
		}
		defer release()
	}
	file, err := openSource(source)
	if err != nil {
		fail(w, r, err)
		return
	}
	// Read-only media handle: by the time it closes the response is decided,
	// so a close error has nothing left to change.
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		fail(w, r, ErrNotFound)
		return
	}
	if r.Method == http.MethodGet {
		h.prefetch(file, info, r.Header.Get("Range"), source.SeekIndex)
	}
	contentType := source.ContentType
	if contentType == "" {
		contentType = mime.TypeByExtension(filepath.Ext(source.RelativePath))
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if _, _, err := mime.ParseMediaType(contentType); err != nil || strings.ContainsAny(contentType, "\r\n") {
		fail(w, r, ErrIO)
		return
	}
	if source.ETag != "" && !validETag(source.ETag) {
		fail(w, r, ErrIO)
		return
	}
	w.Header().Del("Content-Disposition")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	// Defense in depth (CodeQL reflected XSS): a source labelled text/html or
	// SVG must not run script in this origin if a client renders it. Error
	// responses written later restore the policy that was set before.
	errorPolicy := w.Header().Values("Content-Security-Policy")
	w.Header().Set("Content-Security-Policy", mediaContentSecurityPolicy)
	if source.ETag != "" {
		w.Header().Set("ETag", source.ETag)
	}
	controller := http.NewResponseController(w)
	// The stream context ends with the request or when the session watcher
	// finds the session revoked. Ending it closes the file and expires the
	// write deadline, so blocked reads, writes and throttle waits all stop.
	streamCtx, cancelStream := context.WithCancelCause(r.Context())
	defer cancelStream(nil)
	if h.options.Sessions != nil && r.Method == http.MethodGet {
		watcherDone := make(chan struct{})
		go h.watchSession(streamCtx, cancelStream, principal, watcherDone)
		defer func() {
			cancelStream(nil)
			<-watcherDone
		}()
	}
	callbackDone := make(chan struct{})
	stop := context.AfterFunc(streamCtx, func() {
		defer close(callbackDone)
		_ = controller.SetWriteDeadline(time.Now())
		_ = file.Close()
	})
	defer func() {
		if !stop() {
			<-callbackDone
		}
		// A revoked stream keeps the expired deadline: the response is cut
		// short and the connection must not be reused or flushed further.
		if !errors.Is(context.Cause(streamCtx), ErrSessionRevoked) {
			_ = controller.SetWriteDeadline(time.Time{})
		}
	}()
	// throttle is nil without a bandwidth limit. That is the only case in
	// which the zero-copy path (sendfile.go) may bypass the copy loop:
	// revocation does not depend on the write path, since ending streamCtx
	// closes the file and expires the write deadline.
	writer := &streamWriter{buffers: &h.buffers, ResponseWriter: w, request: r, ctx: streamCtx, controller: controller, timeout: h.options.WriteTimeout, writeError: fail, throttle: admitted.throttle(), errorPolicy: errorPolicy}
	reader := &contextFile{ctx: streamCtx, file: file}
	rec.ranged, rec.ifRange = r.Header.Get("Range") != "", r.Header.Get("If-Range")
	http.ServeContent(writer, r, "", info.ModTime(), reader)
	rec.finish(streamCtx, r.Context(), writer, reader, info.Size())
}

// mediaContentSecurityPolicy sandboxes original media responses so content
// served with a document type cannot script the API origin.
const mediaContentSecurityPolicy = "sandbox; default-src 'none'"

func openSource(source Source) (*os.File, error) {
	if !filepath.IsAbs(source.Root) || !fs.ValidPath(source.RelativePath) || source.RelativePath == "." || strings.ContainsAny(source.RelativePath, "\\:\x00") {
		return nil, ErrNotFound
	}
	relative := filepath.Clean(filepath.FromSlash(source.RelativePath))
	if !filepath.IsLocal(relative) {
		return nil, ErrNotFound
	}
	root, err := os.OpenRoot(source.Root)
	if err != nil {
		return nil, ErrNotFound
	}
	// The root only resolves the path; the opened file stays valid after it
	// closes, and a close error cannot affect what was opened.
	defer func() { _ = root.Close() }()
	file, err := root.OpenFile(relative, readOnlyFlags(), 0)
	if err != nil {
		return nil, ErrNotFound
	}
	return file, nil
}

func validETag(value string) bool {
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return false
	}
	for _, char := range value[1 : len(value)-1] {
		if char < 0x21 || char == '"' || char > 0x7e {
			return false
		}
	}
	return true
}

type contextFile struct {
	ctx  context.Context
	file *os.File
	// err is the first read or seek failure (medialog.go).
	err atomic.Pointer[error]
}

func (f *contextFile) Read(data []byte) (int, error) {
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := f.file.Read(data)
	f.note(err)
	return n, err
}

func (f *contextFile) Seek(offset int64, whence int) (int64, error) {
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := f.file.Seek(offset, whence)
	f.note(err)
	return n, err
}

type streamWriter struct {
	http.ResponseWriter
	request *http.Request
	// ctx is the stream context; nil means the request context.
	ctx        context.Context
	throttle   *throttle
	controller *http.ResponseController
	timeout    time.Duration
	writeError func(http.ResponseWriter, *http.Request, error)
	// errorPolicy is the Content-Security-Policy in force before the media
	// policy was set; error responses keep it.
	errorPolicy []string
	rejected    bool
	buffers     *sync.Pool
	// status, written, err and deadline feed the media record
	// (medialog.go): the response status, the body bytes sent, the first
	// write error and the last write deadline the stream set.
	status   int
	written  atomic.Int64
	err      atomic.Pointer[error]
	deadline atomic.Int64
}

func (w *streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *streamWriter) context() context.Context {
	if w.ctx != nil {
		return w.ctx
	}
	return w.request.Context()
}

func (w *streamWriter) WriteHeader(status int) {
	w.Header().Del("Content-Disposition")
	w.status = status
	if status < 400 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.rejected = true
	w.Header().Del("Content-Length")
	w.Header().Del("Content-Type")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Del("Content-Security-Policy")
	for _, value := range w.errorPolicy {
		w.Header().Add("Content-Security-Policy", value)
	}
	err := ErrIO
	switch status {
	case http.StatusRequestedRangeNotSatisfiable:
		err = ErrInvalidRange
	case http.StatusPreconditionFailed:
		err = ErrPreconditionFailed
	}
	w.writeError(w.ResponseWriter, w.request, err)
}

func (w *streamWriter) Write(data []byte) (int, error) {
	if w.rejected {
		return len(data), nil
	}
	if w.throttle == nil {
		return w.write(data)
	}
	written := 0
	for len(data) > 0 {
		piece := data[:min(len(data), throttleChunk)]
		if err := w.throttle.wait(w.context(), len(piece)); err != nil {
			return written, err
		}
		n, err := w.write(piece)
		written += n
		if err != nil {
			return written, err
		}
		data = data[n:]
	}
	return written, nil
}

func (w *streamWriter) write(data []byte) (int, error) {
	ctx := w.context()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	w.Header().Del("Content-Disposition")
	deadline := time.Now().Add(w.timeout)
	if err := w.controller.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	w.noteDeadline(deadline)
	// Cancellation may have expired the deadline just before the refresh above.
	// Recheck before writing so the refresh cannot undo an earlier cancellation.
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	n, err := w.ResponseWriter.Write(data)
	w.written.Add(int64(n))
	w.noteError(err)
	return n, err
}

func (w *streamWriter) ReadFrom(reader io.Reader) (int64, error) {
	if written, handled, err := w.zeroCopy(reader); handled {
		return written, err
	}
	// Hide optional copy interfaces to retain cancellation/deadline checks and a
	// predictable per-stream copy buffer, including multipart Range responses.
	buffer := w.buffers.Get().(*[]byte)
	defer func() {
		// Release media bytes before another request can borrow the buffer.
		clear(*buffer)
		w.buffers.Put(buffer)
	}()
	return io.CopyBuffer(struct{ io.Writer }{w}, struct{ io.Reader }{reader}, *buffer)
}

var _ io.ReadSeeker = (*contextFile)(nil)
