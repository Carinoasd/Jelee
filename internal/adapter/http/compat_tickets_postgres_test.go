package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/adapter/compat"
	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/platform/config"
)

// ticketPlaybackInfo holds the PlaybackInfo members the Android TV client
// builds its player requests from.
type ticketPlaybackInfo struct {
	MediaSources []struct {
		ID           string `json:"Id"`
		Container    string `json:"Container"`
		ETag         string `json:"ETag"`
		MediaStreams []struct {
			Type        string `json:"Type"`
			DeliveryURL string `json:"DeliveryUrl"`
		} `json:"MediaStreams"`
	} `json:"MediaSources"`
}

// TestCompatDeliveryTicketsPostgres replays the Android TV client end to end
// through the real session, catalog, client control and delivery code
// (ADR 0015): a compatibility login with the client's labels, PlaybackInfo
// with its device profile, then the stream and the subtitle exactly as its
// player fetches them, without any credential. The ticket works on every
// instance of the database and only there, until it expires or the session
// ends, and every use is decided by the session's grants and client control.
func TestCompatDeliveryTicketsPostgres(t *testing.T) {
	ctx, store, dsn := leakStore(t)
	adminToken, err := store.Provision(ctx, "ticket-admin", access.ClientNative, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Provision(ctx, "ticket-viewer", access.ClientNative, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetLocalPassword(ctx, "ticket-viewer", "$argon2id$v=19$m=65536,t=3,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNo"); err != nil {
		t.Fatal(err)
	}
	viewer := compatInsert(t, ctx, store, `SELECT id::text FROM users WHERE name='ticket-viewer'`)
	root := t.TempDir()
	original := make([]byte, 4<<20)
	if _, err := rand.Read(original); err != nil {
		t.Fatal(err)
	}
	subtitle := []byte("1\n00:00:01,000 --> 00:00:02,000\nticket\n")
	for name, data := range map[string][]byte{"film.mkv": original, "film.zh.srt": subtitle, "other.mkv": original[:1024]} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	library := compatInsert(t, ctx, store, `INSERT INTO libraries(name) VALUES('Ticket Films') RETURNING id::text`)
	rootID := compatInsert(t, ctx, store, `INSERT INTO library_roots(library_id,path) VALUES($1::uuid,$2) RETURNING id::text`, library, root)
	item := compatInsert(t, ctx, store, `INSERT INTO items(library_id,title,kind) VALUES($1::uuid,'Ticket Film','Movie') RETURNING id::text`, library)
	source := compatInsert(t, ctx, store, `INSERT INTO media_sources(item_id,library_id,root_id,relative_path,content_type) VALUES($1::uuid,$2::uuid,$3::uuid,'film.mkv','video/x-matroska') RETURNING id::text`, item, library, rootID)
	compatInsert(t, ctx, store, `INSERT INTO media_sidecar_tracks(source_id,library_id,root_id,relative_path,kind,format,size,modified_unix_nano) VALUES($1::uuid,$2::uuid,$3::uuid,'film.zh.srt','subtitle','srt',$4,0) RETURNING id::text`, source, library, rootID, len(subtitle))
	other := compatInsert(t, ctx, store, `INSERT INTO items(library_id,title,kind) VALUES($1::uuid,'Other Film','Movie') RETURNING id::text`, library)
	compatInsert(t, ctx, store, `INSERT INTO media_sources(item_id,library_id,root_id,relative_path,content_type) VALUES($1::uuid,$2::uuid,$3::uuid,'other.mkv','video/x-matroska') RETURNING id::text`, other, library, rootID)
	compatInsert(t, ctx, store, `INSERT INTO library_acl(user_id,library_id) VALUES($1::uuid,$2::uuid) RETURNING user_id::text`, viewer, library)
	itemWire, sourceWire := leakWire(item), leakWire(source)

	passwords := &httpAccountPasswords{verify: func(_ context.Context, password, _ string) (bool, error) {
		return password == "correct horse battery", nil
	}}
	cfg := leakConfig(t, dsn, 0)
	cfg.Accounts.LoginUserLimit = 100
	handler := leakHandlerWith(t, store, cfg, passwords)
	serve := func(h http.Handler, method, target, body string, header http.Header) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, compatUserRequest(method, target, body, header))
		return w
	}
	native := accountRequest(http.MethodPut, "/api/v1/users/"+viewer+"/native", `{"allowNative":true}`, "")
	native.Header.Set("Authorization", "Bearer "+adminToken)
	if w := httptest.NewRecorder(); func() int { handler.ServeHTTP(w, native); return w.Code }() != http.StatusOK {
		t.Fatal("enable native access")
	}
	atv := compat.ClientAuth{Client: "Android TV", Device: "SHIELD Android TV", DeviceID: "atv-1", Version: "0.19.4"}
	login := func() string {
		t.Helper()
		w := serve(handler, http.MethodPost, "/compat/Users/AuthenticateByName", `{"Username":"ticket-viewer","Pw":"correct horse battery"}`, http.Header{"Authorization": {compat.FormatClientAuth(atv)}})
		var result struct{ AccessToken string }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.AccessToken == "" {
			t.Fatalf("login: %d %s", w.Code, w.Body.String())
		}
		return result.AccessToken
	}
	authOf := func(token string) http.Header {
		client := atv
		client.Token = token
		return http.Header{"Authorization": {compat.FormatClientAuth(client)}}
	}
	profile, err := os.ReadFile(filepath.Join("..", "compat", "testdata", "profiles", "android-exoplayer.json"))
	if err != nil {
		t.Fatal(err)
	}
	playbackInfo := func(h http.Handler, token string) (container, tag, delivery string) {
		t.Helper()
		body := `{"UserId":"` + leakWire(viewer) + `","AutoOpenLiveStream":true,"AllowVideoStreamCopy":true,"AllowAudioStreamCopy":true,"DeviceProfile":` + string(profile) + `}`
		w := serve(h, http.MethodPost, "/compat/Items/"+itemWire+"/PlaybackInfo", body, authOf(token))
		var info ticketPlaybackInfo
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &info) != nil || len(info.MediaSources) != 1 {
			t.Fatalf("PlaybackInfo: %d %s", w.Code, w.Body.String())
		}
		ms := info.MediaSources[0]
		for _, s := range ms.MediaStreams {
			if s.DeliveryURL != "" {
				delivery = s.DeliveryURL
			}
		}
		if ms.ID != sourceWire || len(ms.ETag) != 75 || !strings.HasPrefix(ms.ETag, "jt1.") || delivery != "/Videos/"+itemWire+"/"+sourceWire+"/Subtitles/0/0/Stream.srt?tag="+ms.ETag {
			t.Fatalf("PlaybackInfo source %+v (DeliveryUrl %q)", ms, delivery)
		}
		return ms.Container, ms.ETag, delivery
	}
	token := login()
	container, tag, delivery := playbackInfo(handler, token)
	exo := func(extra ...string) http.Header {
		h := http.Header{"User-Agent": {"ExoPlayerLib/1.11.1"}}
		for i := 0; i+1 < len(extra); i += 2 {
			h.Set(extra[i], extra[i+1])
		}
		return h
	}
	streamOf := func(item, tag string) string {
		return "/compat/Videos/" + item + "/stream?container=" + container + "&static=true&tag=" + tag + "&mediaSourceId=" + sourceWire + "&streamOptions=%7B%7D&enableAudioVbrEncoding=true"
	}
	stream := streamOf(itemWire, tag)
	ranged := func(h http.Handler, target string) *httptest.ResponseRecorder {
		t.Helper()
		return serve(h, http.MethodGet, target, "", exo("Range", "bytes=1048576-1049599"))
	}
	played := func(name string, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), original[1048576:1049600]) || w.Header().Get("Content-Range") != "bytes 1048576-1049599/"+strconv.Itoa(len(original)) {
			t.Fatalf("%s: %d %v", name, w.Code, w.Header())
		}
	}
	refused := func(name string, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusUnauthorized || w.Body.Len() != 0 {
			t.Fatalf("%s: %d %q", name, w.Code, w.Body.String())
		}
	}

	// The player's requests, verbatim and without any credential.
	played("ticket stream", ranged(handler, stream))
	if w := serve(handler, http.MethodGet, stream, "", exo()); w.Code != http.StatusOK || sha256.Sum256(w.Body.Bytes()) != sha256.Sum256(original) {
		t.Fatalf("full ticket stream: %d %d bytes", w.Code, w.Body.Len())
	}
	if w := serve(handler, http.MethodGet, "/compat"+delivery, "", exo()); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), subtitle) {
		t.Fatalf("ticket subtitle: %d %q", w.Code, w.Body.String())
	}

	// Another instance on the same database accepts the ticket; one with
	// another master key, or whose clock is a day later, does not.
	progress, err := app.NewProgress(store, store, app.ProgressOptions{})
	if err != nil {
		t.Fatal(err)
	}
	accounts := app.AccountOptions{SessionTTL: time.Hour, MaxSessions: 8, LockAfter: 5, LockFor: time.Minute}
	played("second instance", ranged(leakHandlerWith(t, store, cfg, passwords), stream))
	rekeyed := leakConfig(t, dsn, 0)
	rekeyed.Webhooks.MasterKey = config.MasterKey(strings.Repeat("5a", 32))
	refused("other master key", ranged(leakHandlerWith(t, store, rekeyed, passwords), stream))
	later := leakHandlerWithAccounts(t, store, cfg, passwords, progress, leakRenderer{}, accounts, WithAccessClock(func() time.Time { return leakNow.Add(25 * time.Hour) }))
	refused("expired", ranged(later, stream))
	// Switched off (compatDeliveryTickets=false), an instance answers as
	// before tickets existed: no ticket in any answer, none accepted, and
	// credentials play as they always did.
	off, disabled := cfg, false
	off.CompatDeliveryTickets = &disabled
	plain := leakHandlerWith(t, store, off, passwords)
	body := `{"UserId":"` + leakWire(viewer) + `","AutoOpenLiveStream":true,"DeviceProfile":` + string(profile) + `}`
	if w := serve(plain, http.MethodPost, "/compat/Items/"+itemWire+"/PlaybackInfo", body, authOf(token)); w.Code != http.StatusOK ||
		strings.Contains(w.Body.String(), `"ETag"`) || strings.Contains(w.Body.String(), "?tag=") || strings.Contains(w.Body.String(), "jt1.") ||
		!strings.Contains(w.Body.String(), `"DeliveryUrl":"/Videos/`+itemWire+`/`+sourceWire+`/Subtitles/0/0/Stream.srt"`) {
		t.Fatalf("PlaybackInfo switched off: %d %s", w.Code, w.Body.String())
	}
	refused("switched off", ranged(plain, stream))
	refused("switched off subtitle", serve(plain, http.MethodGet, "/compat"+delivery, "", exo()))
	if w := serve(plain, http.MethodGet, "/compat/Videos/"+itemWire+"/stream?static=true", "", authOf(token)); w.Code != http.StatusOK || sha256.Sum256(w.Body.Bytes()) != sha256.Sum256(original) {
		t.Fatalf("credentials switched off: %d", w.Code)
	}

	// A changed ticket and another item's route are refused.
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(tag, "jt1."))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0x01
	forged := "jt1." + base64.RawURLEncoding.EncodeToString(raw)
	refused("other item", ranged(handler, streamOf(leakWire(other), tag)))
	refused("truncated", ranged(handler, streamOf(itemWire, tag[:len(tag)-1])))
	// A forged MAC naming the real session is refused and records nothing
	// about that session; a real ticket records its use.
	session := compatInsert(t, ctx, store, `SELECT id::text FROM sessions WHERE token_hash=$1`, func() []byte { s := sha256.Sum256([]byte(token)); return s[:] }())
	lastUse := func() string {
		t.Helper()
		return compatInsert(t, ctx, store, `SELECT COALESCE(last_seen_at::text,'')||'|'||COALESCE(last_ip,'') FROM sessions WHERE id=$1::uuid`, session)
	}
	compatInsert(t, ctx, store, `UPDATE sessions SET last_seen_at=clock_timestamp()-interval '1 hour',last_ip='192.0.2.250' WHERE id=$1::uuid RETURNING id::text`, session)
	stale := lastUse()
	refused("forged MAC", ranged(handler, streamOf(itemWire, forged)))
	if lastUse() != stale {
		t.Fatalf("a forged ticket moved the session's last use: %s -> %s", stale, lastUse())
	}
	played("ticket after the forgery", ranged(handler, stream))
	if use := lastUse(); use == stale || !strings.HasSuffix(use, "|198.51.100.23") {
		t.Fatalf("a ticket's use was not recorded: %s -> %s", stale, use)
	}

	// A ticket authorizes no other route.
	for _, target := range []string{"/compat/Items/" + itemWire + "?tag=" + tag, "/compat/UserViews?tag=" + tag, "/compat/Users/" + leakWire(viewer) + "/Items/" + itemWire + "?tag=" + tag,
		"/compat/Videos/" + itemWire + "/AdditionalParts?tag=" + tag} {
		refused(target, serve(handler, http.MethodGet, target, "", exo()))
	}
	refused("PlaybackInfo", serve(handler, http.MethodPost, "/compat/Items/"+itemWire+"/PlaybackInfo?tag="+tag, `{}`, exo()))
	refused("playback report", serve(handler, http.MethodPost, "/compat/Sessions/Playing?tag="+tag, `{"ItemId":"`+itemWire+`"}`, exo()))

	// The unified filter decides every use: without the grant the item is
	// hidden, as for a request with credentials.
	compatInsert(t, ctx, store, `DELETE FROM library_acl WHERE user_id=$1::uuid RETURNING user_id::text`, viewer)
	if w := ranged(handler, stream); w.Code != http.StatusNotFound || w.Body.Len() != 0 {
		t.Fatalf("ticket after the grant was withdrawn: %d", w.Code)
	}
	compatInsert(t, ctx, store, `INSERT INTO library_acl(user_id,library_id) VALUES($1::uuid,$2::uuid) RETURNING user_id::text`, viewer, library)
	played("grant restored", ranged(handler, stream))

	// Client control decides with the session's recorded labels.
	rule := ccDo(t, handler, ccRequest{method: http.MethodPost, path: "/api/v1/client-control/rules", token: adminToken,
		body: map[string]any{"dimension": "device_id", "match": "exact", "pattern": "atv-1", "action": "deny", "enabled": true}})
	var created struct{ ID string }
	if rule.status != http.StatusCreated {
		t.Fatalf("create rule: %d %s", rule.status, rule.body)
	}
	rule.data(t, &created)
	if w := ranged(handler, stream); w.Code != http.StatusForbidden || w.Body.Len() != 0 {
		t.Fatalf("blocked device with a ticket: %d", w.Code)
	}
	if w := serve(handler, http.MethodGet, "/compat/Videos/"+itemWire+"/stream?static=true", "", authOf(token)); w.Code != http.StatusForbidden {
		t.Fatalf("blocked device with its token: %d", w.Code)
	}
	if r := ccDo(t, handler, ccRequest{method: http.MethodDelete, path: "/api/v1/client-control/rules/" + created.ID, token: adminToken}); r.status != http.StatusNoContent {
		t.Fatalf("delete rule: %d", r.status)
	}
	played("rule removed", ranged(handler, stream))

	// So does every other decision: the fingerprint of the session's token
	// (api_key_fingerprint, the answer to a leaked token) blocks its ticket
	// requests like those that send the token, and the libraries a
	// restrict_libraries or a library-scoped deny decision leaves reach the
	// unified filter, so the item is hidden from ticket requests exactly as
	// from requests with credentials. A poster ticket is decided the same.
	compatInsert(t, ctx, store, `INSERT INTO item_images(item_id,library_id,image_type,image_index,source_kind,remote_url,content_sha256,width,height,format,byte_size,fetched_at)
 VALUES($1::uuid,$2::uuid,'Primary',0,'remote','https://images.invalid/ticket.jpg',$3,600,900,'jpeg',100,now()) RETURNING id::text`, item, library,
		func() []byte { s := sha256.Sum256([]byte("ticket poster")); return s[:] }())
	listed := serve(handler, http.MethodGet, "/compat/Items?Ids="+itemWire, "", authOf(token))
	var page struct {
		Items []struct{ ImageTags map[string]string }
	}
	if listed.Code != http.StatusOK || json.Unmarshal(listed.Body.Bytes(), &page) != nil || len(page.Items) != 1 || !strings.Contains(page.Items[0].ImageTags["Primary"], ".jt1.") {
		t.Fatalf("listed image tag: %d %s", listed.Code, listed.Body.String())
	}
	poster := "/compat/Items/" + itemWire + "/Images/Primary?fillWidth=220&fillHeight=330&tag=" + page.Items[0].ImageTags["Primary"]
	tokenStream, tokenPoster := "/compat/Videos/"+itemWire+"/stream?static=true", "/compat/Items/"+itemWire+"/Images/Primary?fillWidth=220&fillHeight=330"
	posterShown := func(name string, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/jpeg" {
			t.Fatalf("%s: %d %v", name, w.Code, w.Header())
		}
	}
	posterShown("ticket poster", serve(handler, http.MethodGet, poster, "", exo()))
	otherLibrary := compatInsert(t, ctx, store, `INSERT INTO libraries(name) VALUES('Ticket Elsewhere') RETURNING id::text`)
	for _, c := range []struct {
		name   string
		rule   map[string]any
		status int
	}{
		{"token fingerprint", map[string]any{"dimension": "api_key_fingerprint", "match": "exact", "pattern": APIKeyFingerprint(token), "action": "deny", "enabled": true}, http.StatusForbidden},
		{"restrict_libraries", map[string]any{"dimension": "device_id", "match": "exact", "pattern": "atv-1", "action": "restrict_libraries", "libraries": []string{otherLibrary}, "enabled": true}, http.StatusNotFound},
		{"library-scoped deny", map[string]any{"dimension": "device_id", "match": "exact", "pattern": "atv-1", "action": "deny", "scopeKind": "library", "scopeValues": []string{library}, "enabled": true}, http.StatusNotFound},
	} {
		r := ccDo(t, handler, ccRequest{method: http.MethodPost, path: "/api/v1/client-control/rules", token: adminToken, body: c.rule})
		var rule struct{ ID string }
		if r.status != http.StatusCreated {
			t.Fatalf("create %s rule: %d %s", c.name, r.status, r.body)
		}
		r.data(t, &rule)
		for _, probe := range []struct {
			name   string
			w      *httptest.ResponseRecorder
			ticket bool
		}{
			{"ticket stream", ranged(handler, stream), true},
			{"ticket subtitle", serve(handler, http.MethodGet, "/compat"+delivery, "", exo()), true},
			{"ticket poster", serve(handler, http.MethodGet, poster, "", exo()), true},
			{"token stream", serve(handler, http.MethodGet, tokenStream, "", authOf(token)), false},
			{"token poster", serve(handler, http.MethodGet, tokenPoster, "", authOf(token)), false},
		} {
			if probe.w.Code != c.status || probe.ticket && probe.w.Body.Len() != 0 {
				t.Fatalf("%s under %s: %d with %d body bytes, want %d", probe.name, c.name, probe.w.Code, probe.w.Body.Len(), c.status)
			}
		}
		if r := ccDo(t, handler, ccRequest{method: http.MethodDelete, path: "/api/v1/client-control/rules/" + rule.ID, token: adminToken}); r.status != http.StatusNoContent {
			t.Fatalf("delete %s rule: %d", c.name, r.status)
		}
		played(c.name+" rule removed", ranged(handler, stream))
		posterShown(c.name+" rule removed", serve(handler, http.MethodGet, poster, "", exo()))
	}

	// Logging out ends the session's tickets.
	if w := serve(handler, http.MethodPost, "/compat/Sessions/Logout", "", authOf(token)); w.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", w.Code)
	}
	refused("stream after logout", ranged(handler, stream))
	refused("subtitle after logout", serve(handler, http.MethodGet, "/compat"+delivery, "", exo()))

	// Revocation cuts a running ticket stream. The stream is throttled so
	// it is still running when the session ends; the watcher checks every
	// second.
	throttled := leakConfig(t, dsn, 0)
	throttled.Accounts.LoginUserLimit = 100
	throttled.Streaming = config.DefaultStreamingConfig()
	throttled.Streaming.RevokeCheckSeconds = 1
	throttled.Streaming.MaxKbpsPerUser = 1000
	server := httptest.NewServer(leakHandlerWith(t, store, throttled, passwords))
	t.Cleanup(server.Close)
	victim := login()
	_, victimTag, _ := playbackInfo(handler, victim)
	request, err := http.NewRequest(http.MethodGet, server.URL+streamOf(itemWire, victimTag), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("User-Agent", "ExoPlayerLib/1.11.1")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("throttled ticket stream: %d", response.StatusCode)
	}
	head := make([]byte, 32<<10)
	if _, err := io.ReadFull(response.Body, head); err != nil {
		t.Fatal(err)
	}
	if w := serve(handler, http.MethodPost, "/compat/Sessions/Logout", "", authOf(victim)); w.Code != http.StatusNoContent {
		t.Fatalf("victim logout: %d", w.Code)
	}
	revoked := time.Now()
	rest, err := io.Copy(io.Discard, response.Body)
	cut := time.Since(revoked)
	if err == nil || len(head)+int(rest) >= len(original) || cut > 5*time.Second || errors.Is(err, io.EOF) {
		t.Fatalf("revoked ticket stream kept going: err=%v bytes=%d after %v", err, len(head)+int(rest), cut)
	}
	t.Logf("revoked ticket stream cut %v after revocation with %d of %d bytes", cut, len(head)+int(rest), len(original))
}
