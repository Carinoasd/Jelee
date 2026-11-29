package compat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/go-chi/chi/v5"
)

// Delivery tickets (ADR 0015, G24.2, G48.3). Players such as the Android TV
// client fetch the main stream, subtitle and audio files and posters with an
// HTTP client that sends no credential at all: upstream serves those routes
// anonymously and puts a long-lived ApiKey into every DeliveryUrl. This
// layer neither serves anonymously nor puts a session token into a URL it
// produces. Instead, an answer to a request authenticated with real
// credentials carries short-lived tickets of the caller's own native
// session: every MediaSource an ETag (a source ticket, which the Android TV
// client echoes as the tag member of its stream URL), every DeliveryUrl of
// that source the same ticket in its tag member, and every image tag of a
// listing the form "<64 hex digits>.<image ticket>".
//
// A ticket names its session and, for a source ticket, the source; its MAC
// also covers the route's item, so it cannot be moved to another item and
// does not reveal one. The MAC key derives from the stored digest of the
// session token (and the configured master key), so any instance on the same
// database verifies it, and ending the session ends its tickets. Only the
// delivery routes accept a ticket, and only from a request without any
// credential; every use looks the session up again with the checks of the
// token lookup, applies client control and the unified filter. A ticket
// never yields a new ticket: the delivery routes answer no JSON.

// TicketOptions enables delivery tickets (ADR 0015).
type TicketOptions struct {
	// Pepper keys every session's ticket key; empty uses a fixed label.
	Pepper []byte
	// Session resolves a ticket's session. It must look the live native
	// session up by ID with the checks of Authenticate (expiry, revocation,
	// disabled and deleted users, no share guests), call verify with the
	// session's stored token digest and, only when verify reports true,
	// apply client control, record the use and return the principal. A
	// false verify or any session the layer must not serve is
	// domain.ErrUnauthenticated; other errors are answered like those of
	// Authenticate.
	Session func(ctx context.Context, sessionID string, verify func(tokenDigest [32]byte) bool) (access.Principal, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

const (
	ticketPrefix   = "jt1."
	ticketMACBytes = 16
	// A source ticket is valid for 12 to 24 hours: a player keeps sending
	// Range requests to the same stream URL for a whole film, every seek
	// and every reconnect after a long pause included. An image ticket is
	// valid for 24 to 48 hours, so poster URLs stay stable for a day.
	sourceTicketPeriod = 12 * time.Hour
	imageTicketPeriod  = 24 * time.Hour
	// ticketClockSkew tolerates instance clocks that disagree.
	ticketClockSkew = 5 * time.Minute
	ticketKeyLabel  = "jelee-compat-ticket-key-v1\x00"
	ticketMACLabel  = "jelee-compat-ticket-v1\x00"
	ticketNoPepper  = "jelee-compat-ticket-pepper-none-v1"
)

// ticketScope is what a ticket is for: one media source of an item, or the
// images of an item.
type ticketScope byte

const (
	ticketScopeSource ticketScope = 1
	ticketScopeImage  ticketScope = 2
)

func (s ticketScope) period() time.Duration {
	if s == ticketScopeImage {
		return imageTicketPeriod
	}
	return sourceTicketPeriod
}

// size is the decoded length of a ticket: scope, expiry (Unix seconds,
// big endian), session, the source of a source ticket, and the MAC.
func (s ticketScope) size() int {
	n := 1 + 4 + 16 + ticketMACBytes
	if s == ticketScopeSource {
		n += 16
	}
	return n
}

// ticket is a parsed delivery ticket; verify checks its MAC.
type ticket struct {
	scope   ticketScope
	expires time.Time
	// session and source are canonical identifiers; source is empty for
	// an image ticket.
	session string
	source  string
	// signed is every byte before the MAC.
	signed []byte
	mac    []byte
}

// ticketSessionKey derives the ticket key of the session whose token has
// the SHA-256 digest tokenDigest.
func ticketSessionKey(pepper []byte, tokenDigest [32]byte) []byte {
	if len(pepper) == 0 {
		pepper = []byte(ticketNoPepper)
	}
	mac := hmac.New(sha256.New, pepper)
	mac.Write([]byte(ticketKeyLabel))
	mac.Write(tokenDigest[:])
	return mac.Sum(nil)
}

// ticketExpiry is the end of the period after the one now falls in, so all
// tickets of one period are identical and each is valid for one to two
// periods.
func ticketExpiry(now time.Time, period time.Duration) time.Time {
	p := int64(period / time.Second)
	return time.Unix((now.Unix()/p+2)*p, 0)
}

func ticketMAC(key, signed []byte, item [16]byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(ticketMACLabel))
	mac.Write(signed)
	mac.Write(item[:])
	return mac.Sum(nil)[:ticketMACBytes]
}

// sealTicket issues a ticket of scope for session, valid until expires,
// whose MAC covers item; source names the source of a source ticket.
func sealTicket(key []byte, scope ticketScope, expires time.Time, session, item, source string) (string, bool) {
	sessionID, ok := idBytes(session)
	if !ok {
		return "", false
	}
	itemID, ok := idBytes(item)
	if !ok {
		return "", false
	}
	unix := expires.Unix()
	if unix <= 0 || unix > math.MaxUint32 {
		return "", false
	}
	raw := make([]byte, 0, scope.size())
	raw = append(raw, byte(scope))
	raw = binary.BigEndian.AppendUint32(raw, uint32(unix))
	raw = append(raw, sessionID[:]...)
	if scope == ticketScopeSource {
		sourceID, ok := idBytes(source)
		if !ok {
			return "", false
		}
		raw = append(raw, sourceID[:]...)
	}
	raw = append(raw, ticketMAC(key, raw, itemID)...)
	return ticketPrefix + base64.RawURLEncoding.EncodeToString(raw), true
}

// parseTicket reads a ticket of scope that is valid at now. Any other text,
// an expired ticket and one that expires further ahead than a ticket issued
// now could (a ticket from the future) is no ticket. The MAC is not checked
// here: that needs the session's key (verify).
func parseTicket(text string, scope ticketScope, now time.Time) (ticket, bool) {
	body, ok := strings.CutPrefix(text, ticketPrefix)
	if !ok || len(body) != base64.RawURLEncoding.EncodedLen(scope.size()) {
		return ticket{}, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(body)
	if err != nil || len(raw) != scope.size() || ticketScope(raw[0]) != scope {
		return ticket{}, false
	}
	t := ticket{scope: scope, expires: time.Unix(int64(binary.BigEndian.Uint32(raw[1:5])), 0)}
	if !now.Before(t.expires) || t.expires.Sub(now) > 2*scope.period()+ticketClockSkew {
		return ticket{}, false
	}
	if t.session, ok = idString(raw[5:21]); !ok {
		return ticket{}, false
	}
	if scope == ticketScopeSource {
		if t.source, ok = idString(raw[21:37]); !ok {
			return ticket{}, false
		}
	}
	t.signed, t.mac = raw[:len(raw)-ticketMACBytes], raw[len(raw)-ticketMACBytes:]
	return t, true
}

// verify reports whether the ticket was issued with key for item.
func (t ticket) verify(key []byte, item string) bool {
	itemID, ok := idBytes(item)
	return ok && hmac.Equal(t.mac, ticketMAC(key, t.signed, itemID))
}

// idBytes converts a canonical identifier other than the all-zero one to
// its 16 bytes.
func idBytes(id string) ([16]byte, bool) {
	var b [16]byte
	if !domain.ValidID(id) || isNilID(id) {
		return b, false
	}
	_, err := hex.Decode(b[:], []byte(strings.ReplaceAll(id, "-", "")))
	return b, err == nil
}

// idString converts 16 bytes to a canonical identifier; the all-zero one
// names nothing.
func idString(b []byte) (string, bool) {
	text := hex.EncodeToString(b)
	id := text[:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:]
	return id, !isNilID(id)
}

// ticketIssuer issues the tickets of one request authenticated with real
// credentials. It holds the derived session key, never the token.
type ticketIssuer struct {
	key     []byte
	session string
	now     time.Time
}

type ticketIssuerKey struct{}

type ticketKey struct{}

// withTicketIssuer lets the answer to the request of principal, which
// authenticated with token, carry tickets of its session.
func (rt *router) withTicketIssuer(ctx context.Context, principal access.Principal, token string) context.Context {
	if rt.opts.Tickets == nil || !domain.ValidID(principal.SessionID) || isNilID(principal.SessionID) {
		return ctx
	}
	issuer := ticketIssuer{key: ticketSessionKey(rt.opts.Tickets.Pepper, sha256.Sum256([]byte(token))), session: principal.SessionID, now: rt.ticketNow()}
	return context.WithValue(ctx, ticketIssuerKey{}, issuer)
}

func ticketIssuerFrom(ctx context.Context) (ticketIssuer, bool) {
	issuer, ok := ctx.Value(ticketIssuerKey{}).(ticketIssuer)
	return issuer, ok
}

// source is the ticket for source of item; empty when it cannot be issued.
func (i ticketIssuer) source(item, source string) string {
	text, _ := sealTicket(i.key, ticketScopeSource, ticketExpiry(i.now, sourceTicketPeriod), i.session, item, source)
	return text
}

// image is the ticket for the images of item; empty when it cannot be
// issued.
func (i ticketIssuer) image(item string) string {
	text, _ := sealTicket(i.key, ticketScopeImage, ticketExpiry(i.now, imageTicketPeriod), i.session, item, "")
	return text
}

// ticketFrom returns the verified ticket a delivery request authenticated
// with.
func ticketFrom(ctx context.Context) (ticket, bool) {
	t, ok := ctx.Value(ticketKey{}).(ticket)
	return t, ok
}

func (rt *router) ticketNow() time.Time {
	if rt.opts.Tickets != nil && rt.opts.Tickets.Now != nil {
		return rt.opts.Tickets.Now()
	}
	return time.Now()
}

// withTicketQuery appends a ticket to a relative URL as its tag member.
// Ticket text needs no escaping.
func withTicketQuery(url, ticket string) string {
	separator := "?"
	if strings.Contains(url, "?") {
		separator = "&"
	}
	return url + separator + "tag=" + ticket
}

// ticketMediaSource puts the caller's source ticket into info, a source of
// the item with wire identifier itemWireID: its ETag and the tag member of
// every DeliveryUrl. Call it once every DeliveryUrl of info exists. Without
// tickets, direct delivery or an authenticated caller it changes nothing.
func (rt *router) ticketMediaSource(ctx context.Context, itemWireID string, info *mediaSourceInfo) {
	if rt.opts.Tickets == nil || rt.opts.Library == nil || rt.opts.Library.Delivery == nil {
		return
	}
	issuer, ok := ticketIssuerFrom(ctx)
	if !ok {
		return
	}
	item, err := ParseID(itemWireID)
	if err != nil {
		return
	}
	source, err := ParseID(info.ID)
	if err != nil {
		return
	}
	text := issuer.source(item, source)
	if text == "" {
		return
	}
	info.ETag = text
	for i := range info.MediaStreams {
		if url := info.MediaStreams[i].DeliveryURL; url != "" {
			info.MediaStreams[i].DeliveryURL = withTicketQuery(url, text)
		}
	}
	for i := range info.MediaAttachments {
		if url := info.MediaAttachments[i].DeliveryURL; url != "" {
			info.MediaAttachments[i].DeliveryURL = withTicketQuery(url, text)
		}
	}
}

// handleDelivery registers a delivery route (stream, subtitle, audio or
// attachment track, item image): credentials decide exactly as on every
// authenticated route; only a request without any credential may present a
// ticket of scope in its tag member.
func (rt *router) handleDelivery(method, pattern string, scope ticketScope, h http.HandlerFunc) {
	rt.patterns = append(rt.patterns, strings.Split(pattern, "/"))
	rt.mux.With(rt.authenticateDelivery(scope)).Method(method, pattern, h)
}

// authenticateDelivery is authenticate for a delivery route. Without
// tickets it is authenticate. A request with credentials, malformed ones
// included, is decided by them alone: there is no fallback to a ticket.
// Otherwise the request's single tag member must be a ticket of scope that
// is valid now and bound to the route (its item, and for a source ticket
// the source the route names); only then is its session looked up, and the
// ticket's MAC checked with that session's key. Every refusal is the same
// empty 401; lookup failures are answered like those of authenticate.
func (rt *router) authenticateDelivery(scope ticketScope) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		credentials := rt.authenticate(next)
		if rt.opts.Tickets == nil {
			return credentials
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			if client, err := ParseClientAuth(r.Header, query); err != nil || client.Token != "" {
				credentials.ServeHTTP(w, r)
				return
			}
			t, item, ok := rt.boundTicket(r, query, scope)
			if !ok {
				writeError(w, http.StatusUnauthorized)
				return
			}
			tickets := rt.opts.Tickets
			ctx, cancel := context.WithTimeout(r.Context(), rt.opts.Timeout)
			principal, err := tickets.Session(ctx, t.session, func(tokenDigest [32]byte) bool {
				return t.verify(ticketSessionKey(tickets.Pepper, tokenDigest), item)
			})
			cancel()
			if !acceptPrincipal(w, principal, err) {
				return
			}
			if principal.SessionID != t.session {
				writeError(w, http.StatusUnauthorized)
				return
			}
			ctx = context.WithValue(access.WithPrincipal(r.Context(), principal), ticketKey{}, t)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// boundTicket reads the request's ticket of scope and checks, without any
// lookup, that it is valid now and bound to the route: its item, and the
// source a source route names in its path or its MediaSourceId member. It
// returns the ticket and the route's item.
func (rt *router) boundTicket(r *http.Request, query map[string][]string, scope ticketScope) (ticket, string, bool) {
	var tags []string
	for key, values := range query {
		if strings.EqualFold(key, "tag") {
			tags = append(tags, values...)
		}
	}
	if len(tags) != 1 || tags[0] == "" {
		return ticket{}, "", false
	}
	text := tags[0]
	if scope == ticketScopeImage {
		// An image tag is "<content tag>.<ticket>".
		var found bool
		if _, text, found = strings.Cut(text, "."); !found {
			return ticket{}, "", false
		}
	}
	t, ok := parseTicket(text, scope, rt.ticketNow())
	if !ok {
		return ticket{}, "", false
	}
	item, err := ParseID(chi.URLParam(r, "itemId"))
	if err != nil {
		return ticket{}, "", false
	}
	if scope == ticketScopeSource {
		named := chi.URLParam(r, "mediaSourceId")
		if named == "" {
			named = readQuery(r).get("mediasourceid")
		}
		if named != "" {
			if source, err := ParseID(named); err != nil || source != t.source {
				return ticket{}, "", false
			}
		}
	}
	return t, item, true
}

// ticketAllows reports whether a delivery request may be served source: a
// request that authenticated with a source ticket only the ticket's source,
// every other request any source its session can see.
func ticketAllows(ctx context.Context, source string) bool {
	t, ok := ticketFrom(ctx)
	return !ok || t.scope == ticketScopeSource && t.source == source
}
