package compat

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"
	"time"
)

// testTicketNow is the fixed clock of the ticket tests (leakNow of the
// server tests): 10:30 UTC, inside the 12:00 source and the 00:00 image
// period boundaries of its day.
var testTicketNow = time.Date(2026, 10, 7, 10, 30, 0, 0, time.UTC)

func testTicketKey(token string) []byte { return ticketSessionKey(nil, sha256.Sum256([]byte(token))) }

var ticketText = regexp.MustCompile(`^jt1\.[A-Za-z0-9_-]+$`)

func TestTicketFormat(t *testing.T) {
	key := testTicketKey(nativeToken)
	source, ok := sealTicket(key, ticketScopeSource, ticketExpiry(testTicketNow, sourceTicketPeriod), testSessionID, testMovieID, testSourceID)
	if !ok || len(source) != 75 || !ticketText.MatchString(source) {
		t.Fatalf("source ticket %q", source)
	}
	image, ok := sealTicket(key, ticketScopeImage, ticketExpiry(testTicketNow, imageTicketPeriod), testSessionID, testMovieID, "")
	if !ok || len(image) != 54 || !ticketText.MatchString(image) {
		t.Fatalf("image ticket %q", image)
	}
	// The fields come back; the item is not in the ticket, only in its MAC.
	parsed, ok := parseTicket(source, ticketScopeSource, testTicketNow)
	if !ok || parsed.session != testSessionID || parsed.source != testSourceID || !parsed.expires.Equal(time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)) ||
		!parsed.verify(key, testMovieID) || parsed.verify(key, testSeriesID) {
		t.Fatalf("parsed source ticket %+v", parsed)
	}
	parsed, ok = parseTicket(image, ticketScopeImage, testTicketNow)
	if !ok || parsed.session != testSessionID || parsed.source != "" || !parsed.expires.Equal(time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)) || !parsed.verify(key, testMovieID) {
		t.Fatalf("parsed image ticket %+v", parsed)
	}
	if _, ok := parseTicket(source, ticketScopeImage, testTicketNow); ok {
		t.Fatal("a source ticket parsed as an image ticket")
	}
	if _, ok := parseTicket(image, ticketScopeSource, testTicketNow); ok {
		t.Fatal("an image ticket parsed as a source ticket")
	}
	// One period issues identical tickets; the next period another one.
	issue := func(now time.Time) string {
		text, _ := sealTicket(key, ticketScopeSource, ticketExpiry(now, sourceTicketPeriod), testSessionID, testMovieID, testSourceID)
		return text
	}
	if issue(testTicketNow.Add(-10*time.Hour-30*time.Minute)) != source || issue(testTicketNow.Add(time.Hour+29*time.Minute)) != source || issue(testTicketNow.Add(90*time.Minute)) == source {
		t.Fatal("tickets do not follow their period")
	}
	if text, _ := sealTicket(key, ticketScopeSource, ticketExpiry(testTicketNow, sourceTicketPeriod), testSessionID, testMovieID, testAssTrackID); text == source {
		t.Fatal("the source is not part of the ticket")
	}
	if other, _ := sealTicket(key, ticketScopeImage, ticketExpiry(testTicketNow, imageTicketPeriod), testSessionID, testSeriesID, ""); other == image {
		t.Fatal("the item is not part of the MAC")
	}
	// Nothing of the token, its digest or the session key is in a ticket.
	digest := sha256.Sum256([]byte(nativeToken))
	for _, text := range []string{source, image} {
		raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(text, ticketPrefix))
		for _, secret := range [][]byte{[]byte(nativeToken), digest[:], key} {
			for _, part := range [][]byte{secret[:8], secret[len(secret)-8:]} {
				if strings.Contains(string(raw), string(part)) || strings.Contains(text, hex.EncodeToString(part)) || strings.Contains(text, base64.RawURLEncoding.EncodeToString(part)[:8]) {
					t.Fatalf("ticket %q carries a secret fragment", text)
				}
			}
		}
	}
	// Identifiers that are not canonical, or all zero, issue nothing.
	for _, ids := range [][3]string{{"x", testMovieID, testSourceID}, {testSessionID, wire(testMovieID), testSourceID}, {testSessionID, testMovieID, ""},
		{"00000000-0000-0000-0000-000000000000", testMovieID, testSourceID}, {testSessionID, strings.ToUpper(testMovieID), testSourceID}} {
		if text, ok := sealTicket(key, ticketScopeSource, ticketExpiry(testTicketNow, sourceTicketPeriod), ids[0], ids[1], ids[2]); ok || text != "" {
			t.Fatalf("%v issued %q", ids, text)
		}
	}
	if text, ok := sealTicket(key, ticketScopeImage, time.Unix(1<<33, 0), testSessionID, testMovieID, ""); ok || text != "" {
		t.Fatalf("an expiry beyond 32 bits issued %q", text)
	}
}

// Every changed byte, key, item or encoding is refused.
func TestTicketRejectsTampering(t *testing.T) {
	key := testTicketKey(nativeToken)
	for _, scope := range []ticketScope{ticketScopeSource, ticketScopeImage} {
		source := ""
		if scope == ticketScopeSource {
			source = testSourceID
		}
		text, ok := sealTicket(key, scope, ticketExpiry(testTicketNow, scope.period()), testSessionID, testMovieID, source)
		if !ok {
			t.Fatal("seal")
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(text, ticketPrefix))
		if err != nil {
			t.Fatal(err)
		}
		for i := range raw {
			for _, flip := range []byte{0x01, 0x80, 0xff} {
				changed := append([]byte(nil), raw...)
				changed[i] ^= flip
				forged := ticketPrefix + base64.RawURLEncoding.EncodeToString(changed)
				if parsed, ok := parseTicket(forged, scope, testTicketNow); ok && parsed.verify(key, testMovieID) {
					t.Fatalf("scope %d: byte %d ^ %#x still verifies", scope, i, flip)
				}
			}
		}
		parsed, ok := parseTicket(text, scope, testTicketNow)
		if !ok || !parsed.verify(key, testMovieID) {
			t.Fatal("control ticket refused")
		}
		for name, other := range map[string][]byte{
			"pepper":       ticketSessionKey([]byte("another pepper"), sha256.Sum256([]byte(nativeToken))),
			"token digest": testTicketKey(webToken),
			"empty key":    nil,
		} {
			if parsed.verify(other, testMovieID) {
				t.Fatalf("scope %d: verified with another %s", scope, name)
			}
		}
		for _, item := range []string{testSeriesID, testSourceID, "", "x", wire(testMovieID), strings.ToUpper(testMovieID)} {
			if parsed.verify(key, item) {
				t.Fatalf("scope %d: verified for item %q", scope, item)
			}
		}
		body := strings.TrimPrefix(text, ticketPrefix)
		for _, forged := range []string{
			"", ticketPrefix, body, text[:len(text)-1], text + "A", text + "=", text + "==", "jt2." + body, "JT1." + body, "jt1" + body, " " + text, text + " ",
			ticketPrefix + strings.ReplaceAll(strings.ReplaceAll(body, "-", "+"), "_", "/"), ticketPrefix + base64.RawStdEncoding.EncodeToString(raw) + "!",
			ticketPrefix + base64.URLEncoding.EncodeToString(raw),
		} {
			if parsed, ok := parseTicket(forged, scope, testTicketNow); ok && parsed.verify(key, testMovieID) && forged != text {
				t.Fatalf("scope %d: %q accepted", scope, forged)
			}
		}
		// A non-canonical last character (padding bits set) is refused.
		last := body[len(body)-1]
		for _, c := range "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_" {
			if byte(c) == last {
				continue
			}
			if parsed, ok := parseTicket(text[:len(text)-1]+string(c), scope, testTicketNow); ok && parsed.verify(key, testMovieID) {
				t.Fatalf("scope %d: last character %q accepted", scope, c)
			}
		}
		// The other scope with the same bytes, and an all-zero session.
		swapped := append([]byte(nil), raw...)
		swapped[0] = byte(ticketScopeSource + ticketScopeImage - scope)
		if _, ok := parseTicket(ticketPrefix+base64.RawURLEncoding.EncodeToString(swapped), scope, testTicketNow); ok {
			t.Fatalf("scope %d: swapped scope accepted", scope)
		}
		zero := append([]byte(nil), raw...)
		copy(zero[5:21], make([]byte, 16))
		if _, ok := parseTicket(ticketPrefix+base64.RawURLEncoding.EncodeToString(zero), scope, testTicketNow); ok {
			t.Fatalf("scope %d: all-zero session accepted", scope)
		}
		if scope == ticketScopeSource {
			copy(zero[5:21], raw[5:21])
			copy(zero[21:37], make([]byte, 16))
			if _, ok := parseTicket(ticketPrefix+base64.RawURLEncoding.EncodeToString(zero), scope, testTicketNow); ok {
				t.Fatal("all-zero source accepted")
			}
		}
	}
}

// Tickets are aligned to their period, valid until their expiry and never
// further ahead than a ticket issued now could be.
func TestTicketExpiryWindow(t *testing.T) {
	key := testTicketKey(nativeToken)
	for _, scope := range []ticketScope{ticketScopeSource, ticketScopeImage} {
		period := scope.period()
		source := ""
		if scope == ticketScopeSource {
			source = testSourceID
		}
		for _, now := range []time.Time{testTicketNow, time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 7, 23, 59, 59, 0, time.UTC)} {
			expires := ticketExpiry(now, period)
			if expires.Unix()%int64(period/time.Second) != 0 || expires.Sub(now) <= period || expires.Sub(now) > 2*period {
				t.Fatalf("scope %d at %v: expiry %v", scope, now, expires)
			}
		}
		expires := ticketExpiry(testTicketNow, period)
		text, _ := sealTicket(key, scope, expires, testSessionID, testMovieID, source)
		for name, now := range map[string]time.Time{"issued": testTicketNow, "last second": expires.Add(-time.Second), "skewed issuer": expires.Add(-2*period - ticketClockSkew)} {
			if parsed, ok := parseTicket(text, scope, now); !ok || !parsed.verify(key, testMovieID) {
				t.Fatalf("scope %d %s: refused", scope, name)
			}
		}
		for name, now := range map[string]time.Time{"expiry": expires, "after": expires.Add(time.Second), "a day later": expires.Add(24 * time.Hour),
			"from the future": expires.Add(-2*period - ticketClockSkew - time.Second)} {
			if _, ok := parseTicket(text, scope, now); ok {
				t.Fatalf("scope %d %s: accepted", scope, name)
			}
		}
	}
	// Source tickets expire before image tickets of the same moment.
	if !ticketExpiry(testTicketNow, sourceTicketPeriod).Before(ticketExpiry(testTicketNow, imageTicketPeriod)) {
		t.Fatal("periods")
	}
}
