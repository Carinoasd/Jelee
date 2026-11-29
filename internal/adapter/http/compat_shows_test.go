package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

// compatShowItem is the part of a BaseItemDto the shows checks read.
type compatShowItem struct {
	Name              string `json:"Name"`
	ID                string `json:"Id"`
	Type              string `json:"Type"`
	IndexNumber       *int   `json:"IndexNumber"`
	IndexNumberEnd    *int   `json:"IndexNumberEnd"`
	ParentIndexNumber *int   `json:"ParentIndexNumber"`
	SeriesID          string `json:"SeriesId"`
	SeriesName        string `json:"SeriesName"`
	SeasonID          string `json:"SeasonId"`
	SeasonName        string `json:"SeasonName"`
	ChildCount        *int   `json:"ChildCount"`
	DateCreated       string `json:"DateCreated"`
	UserData          struct {
		Played bool `json:"Played"`
	} `json:"UserData"`
}

// TestCompatShowsPostgres drives the shows module through the real catalog
// tables (P1-1): user B's series lists its seasons and episodes in number
// order with their members, next up and the latest additions follow B's
// playback state, user A reaches none of it, an administrator reads as B,
// and a hidden series and its episodes leave every route.
func TestCompatShowsPostgres(t *testing.T) {
	ctx, store, dsn := leakStore(t)
	f := newCompatLibraryFixture(t, ctx, store)
	pilot, second, special := f.episodes[0], f.episodes[1], f.episodes[2]
	fact := func(item, field, value string) {
		t.Helper()
		compatInsert(t, ctx, store, `INSERT INTO item_metadata_facts(item_id,field,value,source,updated_at) VALUES($1::uuid,$2,$3::jsonb,'manual',now()) RETURNING item_id::text`, item, field, value)
	}
	fact(f.season, "seasonNumber", "1")
	fact(pilot, "episodeNumber", "1")
	fact(second, "episodeNumber", "2")
	// The episode linked to the series directly is a special.
	fact(special, "seasonNumber", "0")
	fact(special, "episodeNumber", "1")
	fact(pilot, "dateAdded", `"2026-01-01"`)
	fact(second, "dateAdded", `"2026-02-01 08:30:00"`)
	fact(special, "dateAdded", `"2026-03-01T12:00:00Z"`)
	compatInsert(t, ctx, store, `INSERT INTO user_item_data(user_id,item_id,resume_ticks,played,play_count,last_played_at,updated_at) VALUES($1::uuid,$2::uuid,0,true,1,now(),now()) RETURNING item_id::text`, f.userB, pilot)
	handler := leakHandler(t, store, leakConfig(t, dsn, 0))
	get := func(target, token string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, compatUserRequest(http.MethodGet, target, "", compatTokenAuth(token)))
		return w
	}
	decode := func(target, token string) []compatShowItem {
		t.Helper()
		w := get(target, token)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %q", target, w.Code, w.Body.String())
		}
		if token == f.tokenA {
			for _, marker := range f.markersB {
				if strings.Contains(w.Body.String(), marker) {
					t.Fatalf("%s: user A sees user B content %q: %s", target, marker, w.Body.String())
				}
			}
		}
		var items []compatShowItem
		body := w.Body.Bytes()
		if len(body) > 0 && body[0] == '[' {
			if err := json.Unmarshal(body, &items); err != nil {
				t.Fatal(err)
			}
			return items
		}
		var page struct{ Items []compatShowItem }
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	names := func(items []compatShowItem) []string {
		out := []string{}
		for _, item := range items {
			out = append(out, item.Name)
		}
		return out
	}
	number := func(v *int) int {
		if v == nil {
			return -1
		}
		return *v
	}
	series, season := leakWire(f.series), leakWire(f.season)

	// B: seasons and episodes in number order, with their members.
	seasons := decode("/compat/Shows/"+series+"/Seasons", f.tokenB)
	if len(seasons) != 1 || seasons[0].Name != "Season 1" || number(seasons[0].IndexNumber) != 1 || seasons[0].SeriesID != series || seasons[0].SeriesName != "Secret Series Zq9" {
		t.Fatalf("seasons: %+v", seasons)
	}
	episodes := decode("/compat/Shows/"+series+"/Episodes", f.tokenB)
	if got := names(episodes); !slices.Equal(got, []string{"Special Zq9", "Pilot Zq9", "Second Zq9"}) {
		t.Fatalf("episodes: %v", got)
	}
	if e := episodes[2]; number(e.IndexNumber) != 2 || number(e.ParentIndexNumber) != 1 || e.SeasonID != season || e.SeasonName != "Season 1" || e.SeriesID != series || e.IndexNumberEnd != nil {
		t.Fatalf("episode members: %+v", e)
	}
	if e := episodes[0]; number(e.IndexNumber) != 1 || number(e.ParentIndexNumber) != 0 || e.SeasonID != "" || e.SeriesID != series {
		t.Fatalf("special members: %+v", e)
	}
	if got := names(decode("/compat/Shows/"+series+"/Episodes?seasonId="+season+"&Fields=DateCreated", f.tokenB)); !slices.Equal(got, []string{"Pilot Zq9", "Second Zq9"}) {
		t.Fatalf("season episodes: %v", got)
	}
	if got := names(decode("/compat/Shows/"+series+"/Episodes?startItemId="+leakWire(second), f.tokenB)); !slices.Equal(got, []string{"Second Zq9"}) {
		t.Fatalf("from the second episode: %v", got)
	}
	// The item listing of a series is in number order too.
	if got := names(decode("/compat/Items?ParentId="+series, f.tokenB)); !slices.Equal(got, []string{"Special Zq9", "Season 1"}) {
		t.Fatalf("series children: %v", got)
	}
	detail := decode("/compat/Items?Ids="+leakWire(second)+"&Fields=DateCreated", f.tokenB)
	if len(detail) != 1 || detail[0].DateCreated != "2026-02-01T08:30:00.0000000Z" || number(detail[0].IndexNumber) != 2 {
		t.Fatalf("listed episode: %+v", detail)
	}
	// Playlist entries carry the members too, read for the page through
	// the browse model as B.
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, compatUserRequest(http.MethodPost, "/compat/Playlists?name=Binge&ids="+leakWire(second)+","+leakWire(special), "", compatTokenAuth(f.tokenB)))
	var playlist struct {
		ID string `json:"Id"`
	}
	if created.Code != http.StatusOK || json.Unmarshal(created.Body.Bytes(), &playlist) != nil {
		t.Fatalf("create playlist: %d %q", created.Code, created.Body.String())
	}
	entries := decode("/compat/Playlists/"+playlist.ID+"/Items", f.tokenB)
	if len(entries) != 2 || entries[0].Name != "Second Zq9" || number(entries[0].IndexNumber) != 2 || number(entries[0].ParentIndexNumber) != 1 || entries[0].SeasonID != season ||
		entries[0].SeasonName != "Season 1" || entries[0].SeriesID != series || entries[0].SeriesName != "Secret Series Zq9" ||
		entries[1].Name != "Special Zq9" || number(entries[1].IndexNumber) != 1 || number(entries[1].ParentIndexNumber) != 0 || entries[1].SeasonID != "" || entries[1].SeriesID != series {
		t.Fatalf("playlist entries: %+v", entries)
	}

	// Next up follows B's state: the pilot is played, the special does not count.
	next := decode("/compat/Shows/NextUp", f.tokenB)
	if len(next) != 1 || next[0].Name != "Second Zq9" || next[0].SeriesName != "Secret Series Zq9" || next[0].UserData.Played {
		t.Fatalf("next up: %+v", next)
	}
	if got := names(decode("/compat/Shows/NextUp?seriesId="+series, f.tokenB)); !slices.Equal(got, []string{"Second Zq9"}) {
		t.Fatalf("next up of the series: %v", got)
	}
	// Latest: the unplayed episodes of the series become the series.
	latest := decode("/compat/Items/Latest", f.tokenB)
	if len(latest) != 1 || latest[0].Type != "Series" || latest[0].ID != series || latest[0].ChildCount == nil || *latest[0].ChildCount != 2 {
		t.Fatalf("latest: %+v", latest)
	}
	if got := names(decode("/compat/Users/"+leakWire(f.userB)+"/Items/Latest?groupItems=false", f.tokenB)); !slices.Equal(got, []string{"Special Zq9", "Second Zq9"}) {
		t.Fatalf("latest ungrouped: %v", got)
	}
	if got := names(decode("/compat/Items/Latest?groupItems=false&isPlayed=true", f.tokenB)); !slices.Equal(got, []string{"Pilot Zq9"}) {
		t.Fatalf("latest played: %v", got)
	}

	// A reaches none of B's shows.
	for _, path := range []string{"/compat/Shows/" + series + "/Seasons", "/compat/Shows/" + series + "/Episodes", "/compat/Shows/" + series + "/Episodes?seasonId=" + season} {
		if w := get(path, f.tokenA); w.Code != http.StatusNotFound || w.Body.Len() != 0 {
			t.Fatalf("A %s: %d %q", path, w.Code, w.Body.String())
		}
	}
	if got := decode("/compat/Shows/NextUp", f.tokenA); len(got) != 0 {
		t.Fatalf("A next up: %v", names(got))
	}
	if got := decode("/compat/Shows/NextUp?seriesId="+series, f.tokenA); len(got) != 0 {
		t.Fatalf("A next up of B's series: %v", names(got))
	}
	if got := names(decode("/compat/Items/Latest?Limit=3", f.tokenA)); len(got) != 3 {
		t.Fatalf("A latest: %v", got)
	}
	if w := get("/compat/Users/"+leakWire(f.userB)+"/Items/Latest", f.tokenA); w.Code != http.StatusForbidden {
		t.Fatalf("A reads as B: %d", w.Code)
	}
	// An administrator reading as B sees what B sees.
	if got := names(decode("/compat/Shows/NextUp?userId="+leakWire(f.userB), f.adminToken)); !slices.Equal(got, []string{"Second Zq9"}) {
		t.Fatalf("admin as B: %v", got)
	}

	// A hidden series leaves every route, also with an episode its own
	// rule keeps visible.
	admin, err := store.Authenticate(ctx, f.adminToken)
	if err != nil {
		t.Fatal(err)
	}
	actor := domain.Actor{UserID: admin.UserID, SessionID: admin.SessionID, IP: "127.0.0.1"}
	if _, err := store.SetItemAccessRule(ctx, actor, f.userB, f.series, domain.ItemAccessHide); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetItemAccessRule(ctx, actor, f.userB, second, domain.ItemAccessAllow); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/compat/Shows/" + series + "/Seasons", "/compat/Shows/" + series + "/Episodes", "/compat/Shows/" + series + "/Episodes?seasonId=" + season} {
		if w := get(path, f.tokenB); w.Code != http.StatusNotFound || w.Body.Len() != 0 {
			t.Fatalf("hidden %s: %d %q", path, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/compat/Shows/NextUp", "/compat/Shows/NextUp?seriesId=" + series} {
		if got := decode(path, f.tokenB); len(got) != 0 {
			t.Fatalf("hidden %s: %v", path, names(got))
		}
	}
	// The allowed episode is still the latest addition, on its own and
	// without naming the hidden series or season.
	latest = decode("/compat/Items/Latest", f.tokenB)
	if len(latest) != 1 || latest[0].Name != "Second Zq9" || latest[0].SeriesID != "" || latest[0].SeriesName != "" || latest[0].SeasonID != "" || latest[0].SeasonName != "" {
		t.Fatalf("latest with the series hidden: %+v", latest)
	}
	// So is the playlist entry; the hidden special is no entry at all.
	entries = decode("/compat/Playlists/"+playlist.ID+"/Items", f.tokenB)
	if len(entries) != 1 || entries[0].Name != "Second Zq9" || number(entries[0].IndexNumber) != 2 || entries[0].SeriesID != "" || entries[0].SeriesName != "" ||
		entries[0].SeasonID != "" || entries[0].SeasonName != "" {
		t.Fatalf("playlist with the series hidden: %+v", entries)
	}
}
