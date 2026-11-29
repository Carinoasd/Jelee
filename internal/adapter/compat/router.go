package compat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/adapter/media"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/go-chi/chi/v5"
)

// Prefix is where the compatibility layer is mounted. Clients are configured
// with "https://host/compat" as their server address.
const Prefix = "/compat"

// genericError is the only error text the layer ever writes, matching the
// upstream production exception response; it carries no internal detail.
const genericError = "Error processing request."

// Authenticator resolves a syntactically valid session token. It must be the
// server's own session lookup (expiry, revocation, disabled and deleted users),
// never a second implementation.
type Authenticator func(context.Context, string) (access.Principal, error)

// Options configures NewRouter. Every field is required except Users,
// Library and Tickets.
type Options struct {
	Authenticate Authenticator
	// WriteRejection writes the server's own error envelope for a request to
	// transform media (G10.3: one global transcode_disabled code and status).
	WriteRejection func(http.ResponseWriter, *http.Request, error)
	// ServerID is the stable server identifier: 32 lowercase hex digits.
	ServerID string
	// Timeout bounds each session lookup and each user module request.
	Timeout time.Duration
	// Users enables the user module. Nil leaves its routes unregistered, for a
	// server without the account service.
	Users *UserOptions
	// Library enables the library module. Nil leaves its routes
	// unregistered, for a server without the catalog.
	Library *LibraryOptions
	// Tickets enables short-lived delivery tickets (ADR 0015, ticket.go).
	// Nil issues and accepts none: every request needs credentials.
	Tickets *TicketOptions
}

type router struct {
	opts Options
	mux  *chi.Mux
	// patterns holds every registered route split into path segments; it is
	// fixed once NewRouter returns.
	patterns [][]string
	// views are the identifiers of the virtual collection and playlist
	// folders.
	views virtualViews
}

// NewRouter builds the compatibility router. Mount it at Prefix behind the
// server boundary (Host check, path transformation guard, removed features).
// The returned mux routes on the path below Prefix; it derives that path from
// the request URL itself, so it also serves requests whose prefix differs
// only in letter case and were not matched by an exact mount.
func NewRouter(opts Options) (*chi.Mux, error) {
	if opts.Authenticate == nil || opts.WriteRejection == nil || opts.Timeout <= 0 {
		return nil, errors.New("compat: authenticator, rejection writer and timeout are required")
	}
	if !validServerID(opts.ServerID) {
		return nil, errors.New("compat: server identifier must be 32 lowercase hex digits")
	}
	if opts.Users != nil && !opts.Users.valid() {
		return nil, errors.New("compat: user module needs accounts, admission, login limiter and client address")
	}
	if opts.Library != nil && !opts.Library.valid() {
		return nil, errors.New("compat: library module needs a catalog, client address and a 403 or 404 hidden status")
	}
	if opts.Tickets != nil && opts.Tickets.Session == nil {
		return nil, errors.New("compat: delivery tickets need a session lookup")
	}
	rt := &router{opts: opts, mux: chi.NewRouter(), views: newVirtualViews(opts.ServerID)}
	rt.mux.Use(rt.boundary)
	rt.mux.NotFound(func(w http.ResponseWriter, _ *http.Request) { writeError(w, http.StatusNotFound) })
	rt.mux.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) { writeError(w, http.StatusMethodNotAllowed) })
	rt.systemRoutes()
	if opts.Users != nil {
		rt.userRoutes()
	}
	if opts.Library != nil {
		rt.libraryRoutes()
		rt.showsRoutes()
		rt.playbackRoutes()
		if opts.Library.Playstate != nil {
			rt.playstateRoutes()
		}
		if opts.Library.Images != nil {
			rt.imageRoutes()
		}
		if opts.Library.Collections != nil {
			rt.playlistRoutes()
		}
	}
	return rt.mux, nil
}

// HasPrefix reports whether path is Prefix or lies below it, comparing the
// prefix case-insensitively like the rest of the layer.
func HasPrefix(path string) bool {
	_, ok := trimPrefix(path)
	return ok
}

func trimPrefix(path string) (string, bool) {
	if len(path) < len(Prefix) || !strings.EqualFold(path[:len(Prefix)], Prefix) {
		return "", false
	}
	rest := path[len(Prefix):]
	if rest != "" && rest[0] != '/' {
		return "", false
	}
	return rest, true
}

// DeriveServerID returns a stable identifier from non-secret configuration
// values. The order of values does not matter. Only a one-way digest is
// published, never the values themselves.
func DeriveServerID(values ...string) string {
	sorted := append([]string(nil), values...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte("jelee-compat-server-id-v1\x00" + strings.Join(sorted, "\x00")))
	return hex.EncodeToString(sum[:16])
}

func validServerID(id string) bool {
	if len(id) != 32 || isNilID(id) {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// handle registers a route. Patterns use the upstream spelling; matching is
// case-insensitive (see canonical). Authenticated routes require a native
// session.
func (rt *router) handle(method, pattern string, authenticated bool, h http.HandlerFunc) {
	rt.patterns = append(rt.patterns, strings.Split(pattern, "/"))
	if authenticated {
		rt.mux.With(rt.authenticate).Method(method, pattern, h)
		return
	}
	rt.mux.Method(method, pattern, h)
}

// boundary applies the layer-wide rules before routing, in this order:
//  1. any request carrying an Origin header is refused with 403, so no
//     browser page (cross-origin or same-origin) can use native credentials
//     through this layer; no CORS response header is ever sent, which also
//     answers preflight requests with a refusal;
//  2. the production transformation guard inspects path, query and body
//     (on PlaybackInfo, the variant that reads the client's capability
//     declaration as data and still rejects every other parameter; on the
//     playback reports, the variant that reads the JSON body as the
//     client's state; on GET and HEAD of the item image routes, the variant
//     that reads the documented image size members as such);
//  3. the path below Prefix is matched case-insensitively and rewritten to
//     the registered spelling for the router.
func (rt *router) boundary(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Origin")) > 0 {
			writeError(w, http.StatusForbidden)
			return
		}
		// PlaybackInfo carries the client's capability declaration, which
		// is not a transformation request; see media.GuardPlaybackInfo.
		guard := media.GuardProduction
		if rest, ok := trimPrefix(r.URL.Path); ok && isPlaybackInfoPath(rest) {
			guard = media.GuardPlaybackInfo
		} else if ok && r.Method == http.MethodPost && isPlaybackReportPath(rest) {
			// Report bodies describe the client's state; see
			// media.GuardPlaybackReport.
			guard = media.GuardPlaybackReport
		} else if ok && (r.Method == http.MethodGet || r.Method == http.MethodHead) && isImagePath(rest) {
			// Image sizes are not media transformations; see
			// media.GuardImage. Only the image routes read them so.
			guard = media.GuardImage
		}
		if err := guard(r); err != nil {
			switch {
			case errors.Is(err, media.ErrTranscodeDisabled):
				rt.opts.WriteRejection(w, r, err)
			case errors.Is(err, media.ErrBodyTooLarge):
				writeError(w, http.StatusRequestEntityTooLarge)
			case errors.Is(err, media.ErrUnsupportedMediaType):
				writeError(w, http.StatusUnsupportedMediaType)
			default:
				writeError(w, http.StatusBadRequest)
			}
			return
		}
		rest, ok := trimPrefix(r.URL.Path)
		// An encoded slash would let one segment pose as two (or hide one);
		// upstream routing never matches it either.
		if !ok || strings.Contains(strings.ToLower(r.URL.RawPath), "%2f") {
			writeError(w, http.StatusNotFound)
			return
		}
		rctx := chi.RouteContext(r.Context())
		if rctx == nil {
			writeError(w, http.StatusNotFound)
			return
		}
		rctx.RoutePath = rt.canonical(rest)
		next.ServeHTTP(w, r)
	})
}

// canonical rewrites the literal segments of the best matching registered
// pattern to their registered spelling. Like upstream routing, literal
// segments compare case-insensitively, one trailing slash is ignored, and a
// literal match beats a parameter (the pattern with most literal segments
// wins). Parameter segments are passed through unchanged. Without a match the
// path is returned as is and the router answers 404.
func (rt *router) canonical(rest string) string {
	if rest == "" {
		return "/"
	}
	if len(rest) > 1 && strings.HasSuffix(rest, "/") {
		rest = rest[:len(rest)-1]
	}
	segments := strings.Split(rest, "/")
	var best []string
	bestLiterals := -1
	for _, pattern := range rt.patterns {
		if len(pattern) != len(segments) {
			continue
		}
		literals, match := 0, true
		for i := 1; i < len(pattern) && match; i++ {
			literal, param := splitSegment(pattern[i])
			switch {
			case literal == "":
				match = segments[i] != ""
				continue
			case param:
				// A literal prefix followed by a parameter
				// ("stream.{container}") needs a non-empty value.
				match = len(segments[i]) > len(literal) && strings.EqualFold(literal, segments[i][:len(literal)])
			default:
				match = strings.EqualFold(literal, segments[i])
			}
			literals++
		}
		if match && literals > bestLiterals {
			best, bestLiterals = pattern, literals
		}
	}
	if best == nil {
		return rest
	}
	out := append([]string(nil), segments...)
	for i := 1; i < len(best); i++ {
		if literal, param := splitSegment(best[i]); param {
			out[i] = literal + out[i][len(literal):]
		} else if literal != "" {
			out[i] = literal
		}
	}
	return strings.Join(out, "/")
}

// splitSegment returns the literal part of a pattern segment and whether a
// parameter follows it. A pure parameter segment has no literal part.
func splitSegment(segment string) (literal string, param bool) {
	i := strings.IndexByte(segment, '{')
	if i < 0 {
		return segment, false
	}
	return segment[:i], true
}

// isPlaybackInfoPath reports whether the path below Prefix names the
// PlaybackInfo route, compared like routing (letter case, one trailing
// slash).
func isPlaybackInfoPath(rest string) bool {
	rest = strings.TrimSuffix(rest, "/")
	segments := strings.Split(rest, "/")
	return len(segments) == 4 && segments[0] == "" && strings.EqualFold(segments[1], "Items") && segments[2] != "" && strings.EqualFold(segments[3], "PlaybackInfo")
}

// authenticate accepts only native sessions. A web session token is refused
// with 401 exactly like an unknown token: upstream answers every credential it
// cannot use with an authentication challenge, and an identical answer keeps
// the layer from confirming that a token is a live web session. Cookies are
// never consulted, so a browser session cannot ride along either. With
// delivery tickets, the answer may carry tickets of the request's session
// (withTicketIssuer); they are issued only here, for real credentials.
func (rt *router) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, err := ParseClientAuth(r.Header, r.URL.Query())
		if err != nil || client.Token == "" {
			writeError(w, http.StatusUnauthorized)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), rt.opts.Timeout)
		principal, err := rt.opts.Authenticate(ctx, client.Token)
		cancel()
		if !acceptPrincipal(w, principal, err) {
			return
		}
		ctx = rt.withTicketIssuer(access.WithPrincipal(r.Context(), principal), principal, client.Token)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// acceptPrincipal answers a failed session lookup and reports whether
// principal may use the layer: a native session of a user that is no share
// guest. Credentials and delivery tickets share it, so both are refused
// identically.
func acceptPrincipal(w http.ResponseWriter, principal access.Principal, err error) bool {
	switch {
	case errors.Is(err, domain.ErrUnauthenticated):
		writeError(w, http.StatusUnauthorized)
	case errors.Is(err, domain.ErrDatabase):
		writeError(w, http.StatusServiceUnavailable)
	case clientControlError(err), errors.Is(err, domain.ErrRateLimited):
		writeClientControlError(w, err)
	case err != nil:
		writeError(w, http.StatusInternalServerError)
	case principal.Kind != access.ClientNative || principal.UserID == "" || principal.SessionID == "" || principal.ShareID != "":
		writeError(w, http.StatusUnauthorized)
	default:
		return true
	}
	return false
}

// clientControlError reports a refusal by the server's client control (G47).
func clientControlError(err error) bool {
	return errors.Is(err, domain.ErrClientBlocked) || errors.Is(err, domain.ErrClientPending) ||
		errors.Is(err, domain.ErrClientReadOnly) || errors.Is(err, domain.ErrClientRateLimited)
}

// writeClientControlError answers a client control refusal the way upstream
// answers an authorization or throttling failure: 403 or 429 without a body,
// with Retry-After when the refusal carries one. Any other error is a
// service failure.
func writeClientControlError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrClientRateLimited), errors.Is(err, domain.ErrRateLimited):
		var retry interface{ RetryAfter() time.Duration }
		seconds := int64(1)
		if errors.As(err, &retry) {
			if s := int64((retry.RetryAfter() + time.Second - 1) / time.Second); s > 1 {
				seconds = s
			}
		}
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		writeError(w, http.StatusTooManyRequests)
	case clientControlError(err):
		writeError(w, http.StatusForbidden)
	case errors.Is(err, domain.ErrUnauthenticated):
		writeError(w, http.StatusUnauthorized)
	default:
		writeError(w, http.StatusServiceUnavailable)
	}
}

// WriteStatus answers a request below Prefix that the server refused before
// the layer saw it (rate limit, processing timeout, body ceiling) the way the
// layer answers its own refusals: no body, or the generic text for 400 and
// 500.
func WriteStatus(w http.ResponseWriter, status int) { writeError(w, status) }

// IsDeliveryPath reports whether path lies below Prefix and names a route
// that delivers media or prepares its playback: video and audio streams,
// subtitle, audio and attachment tracks, item images and PlaybackInfo. Like
// the routing, literal segments compare case-insensitively and one trailing
// slash is ignored. The server exempts these routes from its general rate
// limit, processing timeout and body ceiling, so a player's Range requests
// are never refused or cut by them.
func IsDeliveryPath(path string) bool {
	rest, ok := trimPrefix(path)
	if !ok {
		return false
	}
	if isPlaybackInfoPath(rest) || isImagePath(rest) {
		return true
	}
	segments := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	if len(segments) < 4 || segments[0] != "" || segments[2] == "" {
		return false
	}
	last := strings.ToLower(segments[len(segments)-1])
	switch {
	case strings.EqualFold(segments[1], "Audio"):
		// /Audio/{itemId}/stream[.{container}]
		return len(segments) == 4 && (last == "stream" || strings.HasPrefix(last, "stream."))
	case !strings.EqualFold(segments[1], "Videos"):
		return false
	case len(segments) == 4:
		// /Videos/{itemId}/stream[.{container}]
		return last == "stream" || strings.HasPrefix(last, "stream.")
	case len(segments) == 6 && strings.EqualFold(segments[4], "Attachments"):
		// /Videos/{itemId}/{mediaSourceId}/Attachments/{index}
		return true
	case len(segments) >= 7 && (strings.EqualFold(segments[4], "Subtitles") || strings.EqualFold(segments[4], "Audio")):
		// .../Subtitles/{index}[/{startPositionTicks}]/Stream.{format},
		// .../Audio/{index}/Stream.{format}
		return len(segments) <= 8 && strings.HasPrefix(last, "stream.")
	}
	return false
}

// writeError is the single error writer of the layer. Like the upstream
// framework, authentication, authorization, routing and availability failures
// carry no body; request and server failures carry only the generic text.
func writeError(w http.ResponseWriter, status int) {
	h := w.Header()
	h.Del("Content-Type")
	if status == http.StatusBadRequest || status == http.StatusInternalServerError {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		h.Set("Content-Length", strconv.Itoa(len(genericError)))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, genericError)
		return
	}
	h.Set("Content-Length", "0")
	w.WriteHeader(status)
}

// writeJSON writes value in the upstream default representation: PascalCase
// keys from the struct tags, null members omitted, no trailing newline.
func writeJSON(w http.ResponseWriter, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		writeError(w, http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
