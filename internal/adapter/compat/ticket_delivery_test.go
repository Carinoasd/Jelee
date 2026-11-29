package compat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/go-chi/chi/v5"
)

// fakeTicketSessions resolves delivery tickets like the server's ticket
// session lookup: testSessionID is the live native session of nativeToken
// (testUserID); every other session is unknown, and a ticket whose MAC does
// not verify with the session's token digest is refused.
type fakeTicketSessions struct {
	calls int
	// err answers a ticket that verified, like a client control refusal.
	err error
	// principal replaces the session's principal when set.
	principal *access.Principal
}

func (f *fakeTicketSessions) session(_ context.Context, sessionID string, verify func([32]byte) bool) (access.Principal, error) {
	f.calls++
	if sessionID != testSessionID || !verify(sha256.Sum256([]byte(nativeToken))) {
		return access.Principal{}, domain.ErrUnauthenticated
	}
	if f.err != nil {
		return access.Principal{}, f.err
	}
	if f.principal != nil {
		return *f.principal, nil
	}
	return access.Principal{UserID: testUserID, SessionID: testSessionID, Kind: access.ClientNative}, nil
}

// withTickets enables delivery tickets with the clock *now.
func withTickets(sessions *fakeTicketSessions, now *time.Time) func(*Options) {
	return func(o *Options) {
		o.Tickets = &TicketOptions{Session: sessions.session, Now: func() time.Time { return *now }}
	}
}

// ticketedSource holds the members of a MediaSource the tickets change.
type ticketedSource struct {
	ID           string `json:"Id"`
	ETag         string `json:"ETag"`
	MediaStreams []struct {
		Type        string `json:"Type"`
		Index       int    `json:"Index"`
		DeliveryURL string `json:"DeliveryUrl"`
	} `json:"MediaStreams"`
	MediaAttachments []struct {
		Index       int    `json:"Index"`
		DeliveryURL string `json:"DeliveryUrl"`
	} `json:"MediaAttachments"`
}

// ticketedSources decodes the MediaSources of a PlaybackInfo or item answer.
func ticketedSources(t *testing.T, w *httptest.ResponseRecorder) []ticketedSource {
	t.Helper()
	var body struct{ MediaSources []ticketedSource }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return body.MediaSources
}

// deliveryURLs checks that every DeliveryUrl of source ends in its ticket
// and returns them.
func deliveryURLs(t *testing.T, source ticketedSource) []string {
	t.Helper()
	var urls []string
	check := func(url string) {
		base, tag, ok := strings.Cut(url, "?tag=")
		if !ok || tag != source.ETag || strings.Contains(base, "?") {
			t.Fatalf("DeliveryUrl %q without the ticket %q", url, source.ETag)
		}
		urls = append(urls, url)
	}
	for _, s := range source.MediaStreams {
		if s.DeliveryURL != "" {
			check(s.DeliveryURL)
		}
	}
	for _, a := range source.MediaAttachments {
		if a.DeliveryURL != "" {
			check(a.DeliveryURL)
		}
	}
	return urls
}

// playerHeader is what the Android TV player sends: no credential.
func playerHeader() http.Header {
	return http.Header{"User-Agent": {"Jellyfin-AndroidTV/0.19.4 (Linux;Android 12) ExoPlayerLib/1.11.1"}}
}

// forgeMAC flips the last MAC byte of a ticket, keeping it well-formed.
func forgeMAC(t *testing.T, text string) string {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(text, ticketPrefix))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0x01
	return ticketPrefix + base64.RawURLEncoding.EncodeToString(raw)
}

// padLast sets a padding bit of a ticket's last character, which a strict
// decoder refuses before anything else is read.
func padLast(text string) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	return text[:len(text)-1] + string(alphabet[strings.IndexByte(alphabet, text[len(text)-1])|1])
}

// The Android TV client authenticates PlaybackInfo with its token, then
// fetches the stream (echoing MediaSource.ETag as tag) and the external
// subtitle and audio files (DeliveryUrl as it is) with a player that sends
// no credential at all.
func TestDeliveryTicketsAndroidTVReplay(t *testing.T) {
	sessions, now := &fakeTicketSessions{}, testTicketNow
	h := newPlaybackHarnessOptions(t, http.StatusNotFound, withTickets(sessions, &now))
	item, source := wire(testMovieID), wire(testSourceID)
	sources := ticketedSources(t, h.post("/compat/Items/"+item+"/PlaybackInfo?userId="+testUserWire, nativeToken, `{"DeviceProfile":null}`))
	if len(sources) != 1 || len(sources[0].ETag) != 75 || !ticketText.MatchString(sources[0].ETag) {
		t.Fatalf("sources %+v", sources)
	}
	tag := sources[0].ETag
	urls := deliveryURLs(t, sources[0])
	if len(urls) != 3 {
		t.Fatalf("delivery URLs %v", urls)
	}
	auth := h.authCalls

	stream := "/compat/Videos/" + item + "/stream?container=mkv&static=true&tag=" + tag + "&mediaSourceId=" + source + "&streamOptions=%7B%7D&enableAudioVbrEncoding=true"
	ranged := playerHeader()
	ranged.Set("Range", "bytes=1024-2047")
	w := h.do(http.MethodGet, stream, ranged)
	if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), testMovieBytes[1024:2048]) || w.Header().Get("Content-Range") != "bytes 1024-2047/"+strconv.Itoa(len(testMovieBytes)) {
		t.Fatalf("range: %d %v", w.Code, w.Header())
	}
	if w := h.do(http.MethodGet, stream, playerHeader()); w.Code != http.StatusOK || sha256.Sum256(w.Body.Bytes()) != sha256.Sum256(testMovieBytes) {
		t.Fatalf("full: %d %d bytes", w.Code, w.Body.Len())
	}
	if w := h.do(http.MethodHead, stream, playerHeader()); w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Content-Length") != strconv.Itoa(len(testMovieBytes)) {
		t.Fatalf("head: %d %v", w.Code, w.Header())
	}
	files := map[string][]byte{".ass": testAssBytes, ".srt": testSrtBytes, ".ac3": testAc3Bytes}
	for _, url := range urls {
		base, _, _ := strings.Cut(url, "?")
		want := files[filepath.Ext(base)]
		if w := h.do(http.MethodGet, "/compat"+url, playerHeader()); w.Code != http.StatusOK || want == nil || !bytes.Equal(w.Body.Bytes(), want) {
			t.Fatalf("%s: %d %q", url, w.Code, w.Body)
		}
	}
	if h.authCalls != auth {
		t.Fatal("a ticket request went through Authenticate")
	}
	if sessions.calls != 3+len(urls) {
		t.Fatalf("%d session lookups for %d ticket requests", sessions.calls, 3+len(urls))
	}
	for _, id := range h.resolver.sources {
		if id != testSourceID {
			t.Fatalf("delivery asked for %q", id)
		}
	}
	// The item detail lists the same ticket for the same period; a stream
	// URL without MediaSourceId plays the default version it names.
	detail := ticketedSources(t, h.get("/compat/Items/"+item, nativeToken))
	if len(detail) != 1 || detail[0].ETag != tag || len(deliveryURLs(t, detail[0])) != 3 {
		t.Fatalf("detail %+v", detail)
	}
	if w := h.do(http.MethodGet, "/compat/Videos/"+item+"/stream.mkv?static=true&tag="+tag, playerHeader()); w.Code != http.StatusOK {
		t.Fatalf("default version: %d", w.Code)
	}
	// An Authorization header with client labels and no token is no
	// credential.
	labels := hdr("Authorization", primary(`Client="Android TV", Device="SHIELD", DeviceId="atv-1", Version="0.19.4"`))
	if w := h.do(http.MethodGet, stream, labels); w.Code != http.StatusOK {
		t.Fatalf("client labels without a token: %d", w.Code)
	}
}

// The extracted subtitle and the font attachment carry the ticket too.
func TestDeliveryTicketsExtractedTracks(t *testing.T) {
	sessions, now := &fakeTicketSessions{}, testTicketNow
	h, extracted := extractedHarnessOptions(t, true, withTickets(sessions, &now))
	sources := ticketedSources(t, h.get("/compat/Items/"+wire(testMovieID)+"/PlaybackInfo", nativeToken))
	urls := deliveryURLs(t, sources[0])
	if len(urls) != 2 || !strings.Contains(urls[1], "/Attachments/4?tag=") {
		t.Fatalf("delivery URLs %v", urls)
	}
	for url, want := range map[string]string{urls[0]: "1\n00:00:00,000 --> 00:00:01,000\nembedded\n", urls[1]: "font"} {
		if w := h.do(http.MethodGet, "/compat"+url, playerHeader()); w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("%s: %d %q", url, w.Code, w.Body)
		}
	}
	if len(extracted.calls) != 2 || sessions.calls != 2 {
		t.Fatalf("extracted %v, %d lookups", extracted.calls, sessions.calls)
	}
}

// AdditionalParts lists parts 2..n of the default version, each with the
// source ticket of that part (ADR 0015 decision 1): the Android TV client
// plays a later part (G21.1) with the part's ETag as the tag of its stream
// URL. A part ticket reaches its own part only, and the PlaybackInfo ticket
// of part 1 does not reach part 2.
func TestDeliveryTicketsAdditionalParts(t *testing.T) {
	sessions, now := &fakeTicketSessions{}, testTicketNow
	h := newPlaybackHarnessOptions(t, http.StatusNotFound, withTickets(sessions, &now))
	h.catalog.sources = multiPartSources()
	partBytes := bytes.Repeat([]byte("Jelee part two 0123456789\n"), 1024)
	if err := os.WriteFile(filepath.Join(h.resolver.root, "movie.part2.mkv"), partBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	h.resolver.files = map[string]string{testPartID: "movie.part2.mkv"}
	item, first, second := wire(testMovieID), wire(testSourceID), wire(testPartID)

	w := h.get("/compat/Videos/"+item+"/AdditionalParts", nativeToken)
	var parts struct {
		Items []struct{ MediaSources []ticketedSource }
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &parts) != nil || len(parts.Items) != 1 || len(parts.Items[0].MediaSources) != 1 {
		t.Fatalf("parts: %d %s", w.Code, w.Body)
	}
	part := parts.Items[0].MediaSources[0]
	if part.ID != second || len(part.ETag) != 75 || !ticketText.MatchString(part.ETag) {
		t.Fatalf("part 2 without its ticket: %+v", part)
	}
	info := ticketedSources(t, h.get("/compat/Items/"+item+"/PlaybackInfo", nativeToken))
	if len(info) != 1 || info[0].ID != first || len(info[0].ETag) != 75 || info[0].ETag == part.ETag {
		t.Fatalf("part 1 %+v, part 2 ticket %q", info, part.ETag)
	}

	stream := func(source, tag string) string {
		target := "/compat/Videos/" + item + "/stream?static=true&tag=" + tag
		if source != "" {
			target += "&mediaSourceId=" + source
		}
		return target
	}
	auth, delivered, lookups := h.authCalls, len(h.resolver.sources), sessions.calls
	if w := h.do(http.MethodGet, stream(second, part.ETag), playerHeader()); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), partBytes) {
		t.Fatalf("part 2 with its ticket: %d, %d bytes", w.Code, w.Body.Len())
	}
	if w := h.do(http.MethodGet, stream(first, info[0].ETag), playerHeader()); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), testMovieBytes) {
		t.Fatalf("part 1 with its ticket: %d, %d bytes", w.Code, w.Body.Len())
	}
	for name, target := range map[string]string{
		"part 1 ticket for part 2":              stream(second, info[0].ETag),
		"part 2 ticket for part 1":              stream(first, part.ETag),
		"part 2 ticket for the default version": stream("", part.ETag),
	} {
		assertEmpty(t, name, h.do(http.MethodGet, target, playerHeader()), http.StatusUnauthorized)
	}
	// The two plays and the default version looked their session up; a
	// ticket that names another source was refused before any lookup.
	if got := h.resolver.sources[delivered:]; h.authCalls != auth || sessions.calls != lookups+3 || len(got) != 2 || got[0] != testPartID || got[1] != testSourceID {
		t.Fatalf("%d credential and %d session lookups, delivery asked for %v", h.authCalls-auth, sessions.calls-lookups, got)
	}
}

// clientRetryLater is a client control rate limit refusal.
type clientRetryLater struct{}

func (clientRetryLater) Error() string             { return domain.ErrClientRateLimited.Error() }
func (clientRetryLater) Unwrap() error             { return domain.ErrClientRateLimited }
func (clientRetryLater) RetryAfter() time.Duration { return 3 * time.Second }

func TestDeliveryTicketRefusals(t *testing.T) {
	sessions, now := &fakeTicketSessions{}, testTicketNow
	h := newPlaybackHarnessOptions(t, http.StatusNotFound, withTickets(sessions, &now))
	item, source := wire(testMovieID), wire(testSourceID)
	tag := ticketedSources(t, h.get("/compat/Items/"+item+"/PlaybackInfo", nativeToken))[0].ETag
	stream := func(tag string) string {
		return "/compat/Videos/" + item + "/stream?static=true&mediaSourceId=" + source + "&tag=" + tag
	}
	if w := h.do(http.MethodGet, stream(tag), nil); w.Code != http.StatusOK {
		t.Fatalf("control: %d", w.Code)
	}
	refuse := func(name string, w *httptest.ResponseRecorder) {
		t.Helper()
		assertEmpty(t, name, w, http.StatusUnauthorized)
	}
	key := testTicketKey(nativeToken)
	image, _ := sealTicket(key, ticketScopeImage, ticketExpiry(now, imageTicketPeriod), testSessionID, testMovieID, "")

	// Refused before any lookup: no ticket, a malformed or expired one, a
	// ticket of the wrong scope or for another source.
	calls := sessions.calls
	for name, target := range map[string]string{
		"no tag":            "/compat/Videos/" + item + "/stream?static=true&mediaSourceId=" + source,
		"empty tag":         stream(""),
		"two tags":          stream(tag) + "&Tag=" + tag,
		"last character":    stream(padLast(tag)),
		"truncated":         stream(tag[:len(tag)-1]),
		"image ticket":      stream(image),
		"other source":      "/compat/Videos/" + item + "/stream?static=true&mediaSourceId=" + strings.Repeat("ab", 16) + "&tag=" + tag,
		"malformed source":  "/compat/Videos/" + item + "/stream?static=true&mediaSourceId=x&tag=" + tag,
		"malformed item":    "/compat/Videos/x/stream?static=true&tag=" + tag,
		"subtitle of other": "/compat/Videos/" + item + "/" + strings.Repeat("ab", 16) + "/Subtitles/4/0/Stream.srt?tag=" + tag,
		"audio of other":    "/compat/Videos/" + item + "/" + strings.Repeat("ab", 16) + "/Audio/5/Stream.ac3?tag=" + tag,
	} {
		refuse(name, h.do(http.MethodGet, target, playerHeader()))
	}
	now = testTicketNow.Add(25 * time.Hour)
	refuse("expired", h.do(http.MethodGet, stream(tag), nil))
	now = testTicketNow
	if sessions.calls != calls {
		t.Fatalf("refusals before a lookup looked %d sessions up", sessions.calls-calls)
	}

	// Refused by the MAC: another item, a forged MAC, another token's key.
	other, _ := sealTicket(testTicketKey(webToken), ticketScopeSource, ticketExpiry(now, sourceTicketPeriod), testSessionID, testMovieID, testSourceID)
	for name, target := range map[string]string{
		"other item":  "/compat/Videos/" + wire(testSeriesID) + "/stream?static=true&mediaSourceId=" + source + "&tag=" + tag,
		"forged MAC":  stream(forgeMAC(t, tag)),
		"other token": stream(other),
	} {
		refuse(name, h.do(http.MethodGet, target, nil))
	}
	if sessions.calls != calls+3 {
		t.Fatalf("%d lookups for three MAC refusals", sessions.calls-calls)
	}

	// A stream URL without MediaSourceId plays the default version, which
	// must be the ticket's source.
	h.catalog.sources = []domain.PlaybackSource{{ID: "e1000000-0000-4000-8000-00000000001e", Container: "mkv"}, {ID: testSourceID, Container: "mkv"}}
	refuse("default version", h.do(http.MethodGet, "/compat/Videos/"+item+"/stream?static=true&tag="+tag, nil))
	h.catalog.sources = nil

	// A ticket authorizes nothing but the delivery routes.
	for _, target := range []string{
		"/compat/Items/" + item, "/compat/Items/" + item + "/PlaybackInfo", "/compat/Users/" + testUserWire + "/Items/" + item, "/compat/UserViews",
		"/compat/Items?Recursive=true", "/compat/Videos/" + item + "/AdditionalParts", "/compat/Audio/" + item + "/stream?static=true", "/compat/System/Info",
	} {
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		refuse(target, h.do(http.MethodGet, target+separator+"tag="+tag, nil))
		refuse("api_key "+target, h.do(http.MethodGet, target+separator+"api_key="+tag, nil))
	}
	refuse("POST PlaybackInfo", h.post("/compat/Items/"+item+"/PlaybackInfo?tag="+tag, "", `{}`))

	// The session lookup decides like the token lookup.
	for name, c := range map[string]struct {
		err       error
		principal *access.Principal
		status    int
	}{
		"revoked":       {err: domain.ErrUnauthenticated, status: http.StatusUnauthorized},
		"web session":   {principal: &access.Principal{UserID: testUserID, SessionID: testSessionID, Kind: access.ClientWeb}, status: http.StatusUnauthorized},
		"share guest":   {principal: &access.Principal{UserID: testUserID, SessionID: testSessionID, Kind: access.ClientNative, ShareID: testLibMovies}, status: http.StatusUnauthorized},
		"other session": {principal: &access.Principal{UserID: testUserID, SessionID: testAdminID, Kind: access.ClientNative}, status: http.StatusUnauthorized},
		"no user":       {principal: &access.Principal{SessionID: testSessionID, Kind: access.ClientNative}, status: http.StatusUnauthorized},
		"unavailable":   {err: domain.ErrDatabase, status: http.StatusServiceUnavailable},
		"blocked":       {err: domain.ErrClientBlocked, status: http.StatusForbidden},
		"pending":       {err: domain.ErrClientPending, status: http.StatusForbidden},
	} {
		sessions.err, sessions.principal = c.err, c.principal
		assertEmpty(t, name, h.do(http.MethodGet, stream(tag), nil), c.status)
	}
	sessions.err, sessions.principal = errors.New("lookup failed"), nil
	assertGeneric(t, "failure", h.do(http.MethodGet, stream(tag), nil), http.StatusInternalServerError)
	sessions.err = clientRetryLater{}
	if w := h.do(http.MethodGet, stream(tag), nil); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "3" || w.Body.Len() != 0 {
		t.Fatalf("rate limited: %d %v", w.Code, w.Header())
	}
	sessions.err = nil

	// Credentials always decide, a valid one whatever the ticket, an
	// invalid one never helped by a valid ticket.
	calls = sessions.calls
	if w := h.do(http.MethodGet, stream(padLast(tag)), authHeader(nativeToken)); w.Code != http.StatusOK {
		t.Fatalf("credentials with a broken ticket: %d", w.Code)
	}
	if w := h.do(http.MethodGet, stream("x")+"&api_key="+nativeToken, nil); w.Code != http.StatusOK {
		t.Fatalf("api_key with a broken ticket: %d", w.Code)
	}
	refuse("web credentials", h.do(http.MethodGet, stream(tag), authHeader(webToken)))
	refuse("web api_key", h.do(http.MethodGet, stream(tag)+"&api_key="+webToken, nil))
	refuse("unknown token", h.do(http.MethodGet, stream(tag)+"&ApiKey="+strings.Repeat("Z", 43), nil))
	refuse("malformed credentials", h.do(http.MethodGet, stream(tag), hdr("Authorization", primary(`Token="short"`))))
	if sessions.calls != calls {
		t.Fatal("a request with credentials used its ticket")
	}
	if w := h.do(http.MethodGet, stream(tag), nil); w.Code != http.StatusOK {
		t.Fatalf("control after the refusals: %d", w.Code)
	}
}

func TestDeliveryTicketsDisabledByDefault(t *testing.T) {
	h := newPlaybackHarness(t, http.StatusNotFound)
	item := wire(testMovieID)
	for _, target := range []string{"/compat/Items/" + item + "/PlaybackInfo", "/compat/Items/" + item} {
		if body := h.get(target, nativeToken).Body.String(); strings.Contains(body, `"ETag"`) || strings.Contains(body, "?tag=") || strings.Contains(body, ticketPrefix) {
			t.Fatalf("%s issued a ticket without tickets: %s", target, body)
		}
	}
	h.catalog.sources = multiPartSources()
	if body := h.get("/compat/Videos/"+item+"/AdditionalParts", nativeToken).Body.String(); !strings.Contains(body, wire(testPartID)) || strings.Contains(body, `"ETag"`) || strings.Contains(body, ticketPrefix) {
		t.Fatalf("AdditionalParts without tickets: %s", body)
	}
	h.catalog.sources = nil
	key := testTicketKey(nativeToken)
	tag, _ := sealTicket(key, ticketScopeSource, ticketExpiry(time.Now(), sourceTicketPeriod), testSessionID, testMovieID, testSourceID)
	assertEmpty(t, "ticket", h.do(http.MethodGet, "/compat/Videos/"+item+"/stream?static=true&mediaSourceId="+wire(testSourceID)+"&tag="+tag, nil), http.StatusUnauthorized)

	images := newImageHarness(t, http.StatusNotFound)
	images.images.summaries = map[string][]domain.ItemImageSummary{testMovieID: movieImageSummaries()}
	if body := images.get("/compat/Items?Recursive=true", nativeToken).Body.String(); strings.Contains(body, ticketPrefix) || !strings.Contains(body, `"Primary":"`+hex.EncodeToString(testImageDigest(0x11))+`"`) {
		t.Fatalf("image tags without tickets: %s", body)
	}
	image, _ := sealTicket(key, ticketScopeImage, ticketExpiry(time.Now(), imageTicketPeriod), testSessionID, testMovieID, "")
	assertEmpty(t, "image ticket", images.do(http.MethodGet, "/compat/Items/"+item+"/Images/Primary?tag="+strings.Repeat("ab", 32)+"."+image, nil), http.StatusUnauthorized)
	// With credentials, the tag member is read as before tickets existed:
	// only a tag that is itself a content tag reaches the pipeline (and may
	// select the long cache policy); a composite one, such as a tag listed
	// while tickets were on, selects none.
	content := hex.EncodeToString(testImageDigest(0x11))
	for tag, want := range map[string]string{content: content, content + "." + image: "", content + ".anything": ""} {
		n := len(images.images.deliveries)
		if w := images.get("/compat/Items/"+item+"/Images/Primary?tag="+tag, nativeToken); w.Code != http.StatusOK || len(images.images.deliveries) != n+1 || images.images.deliveries[n].Tag != want {
			t.Fatalf("tag %q without tickets: %d, pipeline got %+v, want tag %q", tag, w.Code, images.images.deliveries[n:], want)
		}
	}

	// Tickets need a session lookup.
	base := Options{Authenticate: func(context.Context, string) (access.Principal, error) { return access.Principal{}, nil },
		WriteRejection: func(http.ResponseWriter, *http.Request, error) {}, ServerID: testServerID, Timeout: time.Second, Tickets: &TicketOptions{}}
	if r, err := NewRouter(base); err == nil || r != nil {
		t.Fatal("tickets without a session lookup accepted")
	}
}

// countingPlaystate is a play state service that counts its writes.
type countingPlaystate struct{ writes int }

func (p *countingPlaystate) ReportPlayback(context.Context, domain.Actor, domain.PlaybackReport) error {
	p.writes++
	return nil
}

func (p *countingPlaystate) UserItemData(context.Context, string, []string) (map[string]domain.UserItemData, error) {
	return map[string]domain.UserItemData{}, nil
}

func (p *countingPlaystate) SetPlayed(context.Context, string, string, bool, *time.Time) (domain.UserItemData, error) {
	p.writes++
	return domain.UserItemData{}, nil
}

func (p *countingPlaystate) Resume(context.Context, string, domain.ResumeQuery) (domain.ResumePage, error) {
	return domain.ResumePage{}, nil
}

func (p *countingPlaystate) SetFavorite(context.Context, string, string, bool) (domain.UserItemData, error) {
	p.writes++
	return domain.UserItemData{}, nil
}

// Every registered route, with every module on, answers a request that
// carries nothing but a ticket (a source or an image ticket, in any
// spelling of tag, alone or in an image tag, beside other members) exactly
// like one that carries nothing, and looks no session up, except GET and
// HEAD of the delivery routes of ADR 0015 decision 5: each of those accepts
// the tickets of its scope and answers every other one like no ticket. So
// a route registered with handleDelivery by mistake, a delivery route that
// lost it or takes the other scope, and a route that starts reading tag as
// a credential all fail here. Every route but the public ones refuses a
// request without credentials, and none of these requests writes anything.
func TestDeliveryTicketsOnlyOnDeliveryRoutes(t *testing.T) {
	sessions, now := &fakeTicketSessions{}, testTicketNow
	playstate, collections, accounts := &countingPlaystate{}, newFakeCollections(), &fakeAccounts{}
	h := newPlaybackHarnessOptions(t, http.StatusNotFound, func(o *Options) {
		withTickets(sessions, &now)(o)
		o.Library.Images = &fakeImages{available: map[string]bool{"Primary/0": true}}
		o.Library.Extracted = &compatExtracted{root: t.TempDir(), available: true}
		o.Library.Collections = collections
		o.Library.Playstate = playstate
		o.Users = &UserOptions{Accounts: accounts, Admit: func() (func(), bool) { return func() {}, true },
			AllowLogin: func(string, string) (bool, time.Duration) { return true, 0 }, ClientIP: func(*http.Request) string { return testClientIP }}
	})
	key := testTicketKey(nativeToken)
	source, _ := sealTicket(key, ticketScopeSource, ticketExpiry(now, sourceTicketPeriod), testSessionID, testMovieID, testSourceID)
	image, _ := sealTicket(key, ticketScopeImage, ticketExpiry(now, imageTicketPeriod), testSessionID, testMovieID, "")
	// scope is the delivery routes that accept the request; none accepts
	// an image ticket outside an image tag, or any ticket as a credential.
	tickets := []struct {
		name, query string
		scope       ticketScope
	}{
		{"source ticket in tag", "?tag=" + source, ticketScopeSource},
		{"source ticket in Tag", "?Tag=" + source, ticketScopeSource},
		{"image ticket in TAG", "?TAG=" + image, 0},
		{"image tag with its ticket", "?tag=" + strings.Repeat("ab", 32) + "." + image, ticketScopeImage},
		{"source ticket of a static stream", "?static=true&tag=" + source, ticketScopeSource},
		{"source ticket beside an empty ApiKey", "?ApiKey=&tag=" + source, ticketScopeSource},
		{"source ticket as api_key", "?api_key=" + source, 0},
	}
	// The delivery route patterns, each registered for GET and HEAD.
	delivery := map[string]ticketScope{
		"/Videos/{itemId}/stream":                                                                 ticketScopeSource,
		"/Videos/{itemId}/stream.{container}":                                                     ticketScopeSource,
		"/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/Stream.{format}":                      ticketScopeSource,
		"/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/{startPositionTicks}/Stream.{format}": ticketScopeSource,
		"/Videos/{itemId}/{mediaSourceId}/Audio/{index}/Stream.{format}":                          ticketScopeSource,
		"/Videos/{itemId}/{mediaSourceId}/Attachments/{index}":                                    ticketScopeSource,
		"/Items/{itemId}/Images/{imageType}":                                                      ticketScopeImage,
		"/Items/{itemId}/Images/{imageType}/{imageIndex}":                                         ticketScopeImage,
	}
	public := map[string]bool{"GET /System/Info/Public": true, "GET /System/Ping": true, "POST /System/Ping": true, "POST /Users/AuthenticateByName": true, "GET /Users/Public": true}
	fill := strings.NewReplacer("{itemId}", wire(testMovieID), "{mediaSourceId}", wire(testSourceID), "{index}", "0", "{startPositionTicks}", "0",
		"{format}", "srt", "{container}", "mkv", "{imageType}", "Primary", "{imageIndex}", "0")
	send := func(method, path, query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost/compat"+path+query, nil)
		if method != http.MethodGet && method != http.MethodHead {
			r = httptest.NewRequest(method, "http://localhost/compat"+path+query, strings.NewReader("{}"))
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, r)
		return w
	}
	routes, deliveries, publics := 0, 0, 0
	err := chi.Walk(h.handler.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		route = strings.TrimSuffix(route, "/")
		name := method + " " + route
		path := fill.Replace(route)
		// Every other parameter (a user, series, playlist or position) gets
		// an identifier.
		for strings.Contains(path, "{") {
			i, j := strings.IndexByte(path, '{'), strings.IndexByte(path, '}')
			path = path[:i] + wire(testMovieID) + path[j+1:]
		}
		routes++
		bare := send(method, path, "")
		if public[name] {
			publics++
		} else if bare.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: %d", name, bare.Code)
		}
		scope := delivery[route]
		if method != http.MethodGet && method != http.MethodHead {
			scope = 0
		}
		if scope != 0 {
			deliveries++
		}
		lookups := sessions.calls
		for _, ticket := range tickets {
			w := send(method, path, ticket.query)
			switch {
			case scope != 0 && ticket.scope == scope:
				if w.Code == http.StatusUnauthorized {
					t.Errorf("%s refuses the %s", name, ticket.name)
				}
			case w.Code != bare.Code || w.Body.String() != bare.Body.String():
				t.Errorf("%s, %s: %d, %d without it", name, ticket.name, w.Code, bare.Code)
			}
		}
		if scope == 0 && sessions.calls != lookups {
			t.Errorf("%s looked the session of a ticket up", name)
		}
		return nil
	})
	if err != nil || routes < 64 || deliveries != 2*len(delivery) || publics != len(public) {
		t.Fatalf("walk: %v, %d routes, %d of %d delivery and %d of %d public routes", err, routes, deliveries, 2*len(delivery), publics, len(public))
	}
	if playstate.writes != 0 || len(collections.created) != 0 || len(collections.deleted) != 0 || len(collections.moves) != 0 || len(collections.removed) != 0 || len(accounts.revokes) != 0 {
		t.Fatalf("requests without credentials wrote: play state %d, playlists %d %d %d %d, revocations %d", playstate.writes,
			len(collections.created), len(collections.deleted), len(collections.moves), len(collections.removed), len(accounts.revokes))
	}
}

var goldenTicket = regexp.MustCompile(`"ETag":"jt1\.[A-Za-z0-9_-]{71}",|\?tag=jt1\.[A-Za-z0-9_-]{71}`)

// The golden PlaybackInfo with tickets is the one without them plus the
// ETag members and the tag member of every DeliveryUrl.
func TestPlaybackInfoTicketsGolden(t *testing.T) {
	fixedPlaySession(t)
	sessions, now := &fakeTicketSessions{}, testTicketNow
	h := newPlaybackHarnessOptions(t, http.StatusNotFound, withTickets(sessions, &now))
	w := h.get("/compat/Items/"+wire(testMovieID)+"/PlaybackInfo", nativeToken)
	checkGolden(t, "playback_info_tickets.json", w)
	plain, err := os.ReadFile(filepath.Join("testdata", "golden", "playback_info.json"))
	if err != nil {
		t.Fatal(err)
	}
	if tickets := goldenTicket.FindAllString(w.Body.String(), -1); len(tickets) != 4 || goldenTicket.ReplaceAllString(w.Body.String(), "") != string(plain) {
		t.Fatalf("tickets %q change more than the tickets", tickets)
	}
}

func TestImageTicketsReplay(t *testing.T) {
	sessions, now := &fakeTicketSessions{}, testTicketNow
	h := newImageHarnessOptions(t, http.StatusNotFound, withTickets(sessions, &now))
	h.images.summaries = map[string][]domain.ItemImageSummary{testMovieID: movieImageSummaries()}
	h.catalog.page = domain.BrowsePage{Items: []domain.BrowseItem{testMovie, testSeries}, Total: 2}
	w := h.get("/compat/Items?Recursive=true", nativeToken)
	var page struct{ Items []imageTaggedItem }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 2 {
		t.Fatalf("listing %d %s", w.Code, w.Body)
	}
	movie := page.Items[0]
	primary := movie.ImageTags["Primary"]
	content, ticket, _ := strings.Cut(primary, ".")
	if content != hex.EncodeToString(testImageDigest(0x11)) || len(ticket) != 54 || !ticketText.MatchString(ticket) || len(primary) != 119 {
		t.Fatalf("primary tag %q", primary)
	}
	summaries := map[string]string{}
	for _, s := range movieImageSummaries() {
		summaries[s.Tag()] = s.Type
	}
	for _, tag := range append(append([]string{}, movie.BackdropImageTags...), movie.ImageTags["Logo"], movie.ImageTags["Thumb"], movie.ImageTags["Art"]) {
		hexTag, other, _ := strings.Cut(tag, ".")
		if other != ticket || summaries[hexTag] == "" {
			t.Fatalf("tag %q", tag)
		}
	}
	if len(page.Items[1].ImageTags) != 0 || len(page.Items[1].BackdropImageTags) != 0 {
		t.Fatalf("series without images %+v", page.Items[1])
	}
	item := wire(testMovieID)
	// The poster loader sends the tag and no credential; the pipeline gets
	// the content tag, so the long cache policy still applies.
	n := len(h.images.deliveries)
	w = h.do(http.MethodGet, "/compat/Items/"+item+"/Images/Primary?fillWidth=220&fillHeight=330&tag="+primary, http.Header{"User-Agent": {"okhttp/4.12.0"}})
	if w.Code != http.StatusOK || w.Body.String() != "jpeg Primary/0" || h.images.deliveries[n].Tag != content ||
		h.images.actors[n] != (domain.Actor{UserID: testUserID, SessionID: testSessionID, IP: testClientIP}) {
		t.Fatalf("poster: %d %q %+v", w.Code, w.Body, h.images.deliveries[n:])
	}
	backdrop := movie.BackdropImageTags[1]
	if w := h.do(http.MethodGet, "/compat/Items/"+item+"/Images/Backdrop/1?maxWidth=1280&tag="+backdrop, nil); w.Code != http.StatusOK || w.Body.String() != "jpeg Backdrop/1" ||
		h.images.deliveries[len(h.images.deliveries)-1].Tag != hex.EncodeToString(testImageDigest(0x31)) {
		t.Fatalf("backdrop: %d %q", w.Code, w.Body)
	}
	if w := h.do(http.MethodHead, "/compat/Items/"+item+"/Images/Backdrop?imageIndex=1&tag="+backdrop, nil); w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Fatalf("head: %d", w.Code)
	}
	// With credentials, the composite tag selects the same cache tag.
	if w := h.get("/compat/Items/"+item+"/Images/Primary?tag="+primary, nativeToken); w.Code != http.StatusOK || h.images.deliveries[len(h.images.deliveries)-1].Tag != content {
		t.Fatalf("credentials: %d", w.Code)
	}

	// Refusals before a lookup: no ticket, a malformed or expired one, the
	// wrong scope.
	key := testTicketKey(nativeToken)
	source, _ := sealTicket(key, ticketScopeSource, ticketExpiry(now, sourceTicketPeriod), testSessionID, testMovieID, testSourceID)
	calls, served := sessions.calls, len(h.images.deliveries)
	poster := func(tag string) string { return "/compat/Items/" + item + "/Images/Primary?tag=" + tag }
	for name, target := range map[string]string{
		"no tag":       "/compat/Items/" + item + "/Images/Primary",
		"content only": poster(content),
		"ticket only":  poster(ticket),
		"tampered":     poster(padLast(primary)),
		"source scope": poster(content + "." + source),
		"two tags":     poster(primary) + "&tag=" + primary,
	} {
		assertEmpty(t, name, h.do(http.MethodGet, target, nil), http.StatusUnauthorized)
	}
	now = testTicketNow.Add(49 * time.Hour)
	assertEmpty(t, "expired", h.do(http.MethodGet, poster(primary), nil), http.StatusUnauthorized)
	now = testTicketNow
	if sessions.calls != calls {
		t.Fatalf("refusals before a lookup looked %d sessions up", sessions.calls-calls)
	}
	// Refused by the MAC: another item, a forged MAC.
	for name, target := range map[string]string{
		"other item": "/compat/Items/" + wire(testSeriesID) + "/Images/Primary?tag=" + primary,
		"forged MAC": poster(content + "." + forgeMAC(t, ticket)),
	} {
		assertEmpty(t, name, h.do(http.MethodGet, target, nil), http.StatusUnauthorized)
	}
	if len(h.images.deliveries) != served {
		t.Fatal("a refused ticket reached the pipeline")
	}
	// The image is still read with the session's own grant: a session that
	// cannot see the item gets the hidden status.
	sessions.principal = &access.Principal{UserID: testOtherID, SessionID: testSessionID, Kind: access.ClientNative}
	assertEmpty(t, "invisible", h.do(http.MethodGet, poster(primary), nil), http.StatusNotFound)
	sessions.principal = nil
}
