package compat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

// The shows library's series Dark (testSeries) has a specials season and
// season 1 with a first episode and a double episode, as the catalog
// reports them: numbers, the visible season and series, a date added.
const (
	testSpecialsID = "d1000000-0000-4000-8000-000000000000"
	testSeason1ID  = "d1000000-0000-4000-8000-000000000001"
	testEpisode1ID = "d2000000-0000-4000-8000-000000000001"
	testEpisode2ID = "d2000000-0000-4000-8000-000000000002"
)

func intp(v int) *int { return &v }

var (
	testSpecials = domain.BrowseItem{ID: testSpecialsID, LibraryID: testLibShows, ParentID: testSeriesID, Kind: "Season", Title: "Specials", Index: intp(0),
		SeriesID: testSeriesID, SeriesTitle: "Dark"}
	testSeason1 = domain.BrowseItem{ID: testSeason1ID, LibraryID: testLibShows, ParentID: testSeriesID, Kind: "Season", Title: "Season 1", Year: 2017, Index: intp(1),
		SeriesID: testSeriesID, SeriesTitle: "Dark"}
	testEpisode1 = domain.BrowseItem{ID: testEpisode1ID, LibraryID: testLibShows, ParentID: testSeason1ID, Kind: "Episode", Title: "Secrets", Overview: "A boy disappears.",
		PremiereDate: "2017-12-01", Year: 2017, Index: intp(1), ParentIndex: intp(1), SeasonID: testSeason1ID, SeasonTitle: "Season 1", SeriesID: testSeriesID, SeriesTitle: "Dark",
		AddedAt: time.Date(2024, 3, 1, 20, 15, 0, 0, time.UTC)}
	testEpisode2 = domain.BrowseItem{ID: testEpisode2ID, LibraryID: testLibShows, ParentID: testSeason1ID, Kind: "Episode", Title: "Lies / Past and Present",
		PremiereDate: "2017-12-01", Year: 2017, Index: intp(2), IndexEnd: intp(3), ParentIndex: intp(1), SeasonID: testSeason1ID, SeasonTitle: "Season 1",
		SeriesID: testSeriesID, SeriesTitle: "Dark", AddedAt: time.Date(2024, 3, 2, 8, 0, 0, 0, time.UTC)}
)

const emptyQueryResult = `{"Items":[],"TotalRecordCount":0,"StartIndex":0}`

// showNames decodes the item names of a QueryResult or an item array.
func showNames(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	type named struct {
		Name string `json:"Name"`
	}
	var items []named
	if strings.HasPrefix(w.Body.String(), "[") {
		if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
			t.Fatal(err)
		}
	} else {
		var page struct{ Items []named }
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		items = page.Items
	}
	out := []string{}
	for _, item := range items {
		out = append(out, item.Name)
	}
	return out
}

// TestSeasons checks /Shows/{seriesId}/Seasons (P1-1): the visible seasons
// in number order with their numbers and series, the special season and
// adjacency filters, and the hidden status of an invisible series.
func TestSeasons(t *testing.T) {
	h := newLibraryHarness(t, http.StatusNotFound, true)
	h.catalog.page = domain.BrowsePage{Items: []domain.BrowseItem{testSpecials, testSeason1}, Total: 2}
	target := "/compat/Shows/" + wire(testSeriesID) + "/Seasons"
	checkGolden(t, "shows_seasons.json", h.get(target+"?Fields=Overview&userId="+wire(testOtherID), testOtherToken))
	want := domain.BrowseQuery{Scope: domain.BrowseParent, ParentID: testSeriesID, Kinds: []string{"Season"}, Sort: []domain.BrowseSort{{Key: domain.BrowseSortNumbered}},
		Limit: domain.BrowseLimitMax, WithOverview: true}
	if len(h.catalog.queries) != 1 || !reflect.DeepEqual(h.catalog.queries[0], want) {
		t.Fatalf("query %+v\nwant  %+v", h.catalog.queries, want)
	}
	for query, names := range map[string][]string{
		"?isSpecialSeason=true":                   {"Specials"},
		"?IsSpecialSeason=FALSE":                  {"Season 1"},
		"?adjacentTo=" + wire(testSpecialsID):     {"Specials", "Season 1"},
		"?AdjacentTo=" + strings.Repeat("ab", 16): {"Specials", "Season 1"},
	} {
		if got := showNames(t, h.get(target+query, testOtherToken)); !slices.Equal(got, names) {
			t.Fatalf("%s: %v, want %v", query, got, names)
		}
	}
	// Jelee keeps no missing seasons; a visible item that is not a series
	// has none either.
	h.catalog.queries = nil
	for _, path := range []string{target + "?isMissing=true", "/compat/Shows/" + wire(testMovieID) + "/Seasons", "/compat/Shows/" + wire(testLibShows) + "/Seasons"} {
		token := testOtherToken
		if strings.Contains(path, wire(testMovieID)) {
			token = nativeToken
		}
		if body := h.get(path, token).Body.String(); body != emptyQueryResult {
			t.Fatalf("%s: %s", path, body)
		}
	}
	if len(h.catalog.queries) != 0 {
		t.Fatalf("listed seasons of nothing: %+v", h.catalog.queries)
	}
	// Invisible and missing series look the same.
	invisible := h.get(target, nativeToken)
	missing := h.get("/compat/Shows/"+strings.Repeat("ab", 16)+"/Seasons", nativeToken)
	assertEmpty(t, "invisible", invisible, http.StatusNotFound)
	assertEmpty(t, "missing", missing, http.StatusNotFound)
	if !reflect.DeepEqual(invisible.Header(), missing.Header()) {
		t.Fatal("invisible and missing series are distinguishable")
	}
	assertGeneric(t, "malformed series", h.get("/compat/Shows/x/Seasons", testOtherToken), http.StatusBadRequest)
	assertGeneric(t, "malformed flag", h.get(target+"?isSpecialSeason=maybe", testOtherToken), http.StatusBadRequest)
	assertGeneric(t, "malformed neighbour", h.get(target+"?adjacentTo=x", testOtherToken), http.StatusBadRequest)
	lookups := len(h.catalog.lookups)
	assertEmpty(t, "other user", h.get(target+"?userId="+wire(testOtherID), nativeToken), http.StatusForbidden)
	if len(h.catalog.lookups) != lookups {
		t.Fatal("a refused request read the catalog")
	}
	h403 := newLibraryHarness(t, http.StatusForbidden, true)
	assertEmpty(t, "invisible 403", h403.get(target, nativeToken), http.StatusForbidden)
}

// TestEpisodesQueryMapping checks how /Shows/{seriesId}/Episodes reads its
// members (P1-1): seasonId wins over season, the start and adjacency
// members, paging, and the answers that never reach the episode listing.
func TestEpisodesQueryMapping(t *testing.T) {
	h := newLibraryHarness(t, http.StatusNotFound, true)
	target := "/compat/Shows/" + wire(testSeriesID) + "/Episodes"
	for _, tc := range []struct {
		name, query string
		want        domain.EpisodeQuery
	}{
		{"series", "", domain.EpisodeQuery{SeriesID: testSeriesID, Limit: itemsPageMax}},
		{"season number", "?season=2&StartIndex=3&Limit=10&Fields=Overview", domain.EpisodeQuery{SeriesID: testSeriesID, Season: intp(2), Offset: 3, Limit: 10, WithOverview: true}},
		{"season id wins", "?Season=2&SeasonId=" + wire(testSeason1ID), domain.EpisodeQuery{SeasonID: testSeason1ID, Limit: itemsPageMax}},
		{"start and neighbours", "?startItemId=" + wire(testEpisode1ID) + "&adjacentTo=" + testEpisode2ID,
			domain.EpisodeQuery{SeriesID: testSeriesID, StartItemID: testEpisode1ID, AdjacentTo: testEpisode2ID, Limit: itemsPageMax}},
		{"clamped", "?limit=100000", domain.EpisodeQuery{SeriesID: testSeriesID, Limit: itemsPageMax}},
		{"count only", "?limit=0", domain.EpisodeQuery{SeriesID: testSeriesID, Limit: 1}},
		{"sort ignored", "?sortBy=Random&isMissing=false", domain.EpisodeQuery{SeriesID: testSeriesID, Limit: itemsPageMax}},
	} {
		h.catalog.episodeQueries = nil
		w := h.get(target+tc.query, testOtherToken)
		if w.Code != http.StatusOK || len(h.catalog.episodeQueries) != 1 || !reflect.DeepEqual(h.catalog.episodeQueries[0], tc.want) {
			t.Fatalf("%s: %d %s\nquery %+v\nwant  %+v", tc.name, w.Code, w.Body, h.catalog.episodeQueries, tc.want)
		}
	}
	h.catalog.episodes = domain.BrowsePage{Items: []domain.BrowseItem{testEpisode1}, Total: 7}
	if body := h.get(target+"?Limit=0", testOtherToken).Body.String(); body != `{"Items":[],"TotalRecordCount":7,"StartIndex":0}` {
		t.Fatalf("count only: %s", body)
	}
	if body := h.get(target+"?StartIndex=6", testOtherToken).Body.String(); !strings.HasSuffix(body, `"TotalRecordCount":7,"StartIndex":6}`) {
		t.Fatalf("start index: %s", body)
	}
	// Answers without an episode listing: no missing episodes are kept, a
	// season number no episode can carry, a visible item that is not a
	// series.
	h.catalog.episodeQueries = nil
	for path, token := range map[string]string{
		target + "?isMissing=true":                         testOtherToken,
		target + "?season=2000000":                         testOtherToken,
		"/compat/Shows/" + wire(testMovieID) + "/Episodes": nativeToken,
	} {
		if body := h.get(path, token).Body.String(); body != emptyQueryResult {
			t.Fatalf("%s: %s", path, body)
		}
	}
	if len(h.catalog.episodeQueries) != 0 {
		t.Fatalf("listed episodes: %+v", h.catalog.episodeQueries)
	}
	// A season identifier must name a visible season, like upstream's
	// "no season exists"; the series must be visible.
	assertEmpty(t, "season names a series", h.get(target+"?seasonId="+wire(testSeriesID), testOtherToken), http.StatusNotFound)
	assertEmpty(t, "season names an episode", h.get(target+"?seasonId="+wire(testEpisode1ID), testOtherToken), http.StatusNotFound)
	assertEmpty(t, "invisible season", h.get("/compat/Shows/"+wire(testMovieID)+"/Episodes?seasonId="+wire(testSeason1ID), nativeToken), http.StatusNotFound)
	assertEmpty(t, "invisible series", h.get(target, nativeToken), http.StatusNotFound)
	for _, query := range []string{"?season=x", "?season=-1", "?seasonId=x", "?startItemId=" + strings.Repeat("0", 32), "?adjacentTo=nope", "?isMissing=1", "?StartIndex=-1"} {
		assertGeneric(t, query, h.get(target+query, testOtherToken), http.StatusBadRequest)
	}
	assertGeneric(t, "malformed series", h.get("/compat/Shows/1/Episodes", testOtherToken), http.StatusBadRequest)
	assertEmpty(t, "other user", h.get(target+"?userId="+wire(testOtherID), nativeToken), http.StatusForbidden)
	if len(h.catalog.episodeQueries) != 0 {
		t.Fatalf("refused requests listed episodes: %+v", h.catalog.episodeQueries)
	}
}

// TestEpisodes checks the episode members (P1-1): numbers, the double
// episode's last number, the visible season and series, the date added
// asked for in Fields.
func TestEpisodes(t *testing.T) {
	h := newLibraryHarness(t, http.StatusNotFound, true)
	h.catalog.episodes = domain.BrowsePage{Items: []domain.BrowseItem{testEpisode1, testEpisode2}, Total: 2}
	checkGolden(t, "shows_episodes.json", h.get("/compat/Shows/"+wire(testSeriesID)+"/Episodes?seasonId="+wire(testSeason1ID)+"&Fields=Overview,ParentId,DateCreated", testOtherToken))
}

// TestNextUp checks /Shows/NextUp (P1-1): the member mapping, the parent
// forms and the answers that never reach the next up listing.
func TestNextUp(t *testing.T) {
	h := newLibraryHarness(t, http.StatusNotFound, true)
	h.catalog.nextUp = domain.BrowsePage{Items: []domain.BrowseItem{testEpisode2}, Total: 1}
	checkGolden(t, "shows_next_up.json", h.get("/compat/Shows/NextUp?Limit=20&Fields=Overview&enableUserData=true", testOtherToken))
	cutoff := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, query string
		want        domain.NextUpQuery
	}{
		{"defaults", "", domain.NextUpQuery{Resumable: true, Limit: itemsPageMax}},
		{"not resumable", "?enableResumable=false", domain.NextUpQuery{Limit: itemsPageMax}},
		{"cutoff", "?nextUpDateCutoff=2026-11-01T00:00:00.0000000Z&StartIndex=2&Limit=5", domain.NextUpQuery{Since: cutoff, Resumable: true, Offset: 2, Limit: 5}},
		{"compact cutoff", "?NextUpDateCutoff=20261101000000", domain.NextUpQuery{Since: cutoff, Resumable: true, Limit: itemsPageMax}},
		{"series", "?seriesId=" + wire(testSeriesID), domain.NextUpQuery{SeriesID: testSeriesID, Resumable: true, Limit: itemsPageMax}},
		{"library parent", "?parentId=" + wire(testLibShows), domain.NextUpQuery{LibraryID: testLibShows, Resumable: true, Limit: itemsPageMax}},
		{"series parent", "?ParentId=" + wire(testSeriesID) + "&seriesId=" + testSeriesID, domain.NextUpQuery{SeriesID: testSeriesID, Resumable: true, Limit: itemsPageMax}},
		{"season parent", "?parentId=" + wire(testSeason1ID), domain.NextUpQuery{SeriesID: testSeriesID, Resumable: true, Limit: itemsPageMax}},
		{"ignored switches", "?enableRewatching=true&disableFirstEpisode=false&enableTotalRecordCount=false&enableUserData=false",
			domain.NextUpQuery{Resumable: true, Limit: itemsPageMax}},
		{"count only", "?limit=0", domain.NextUpQuery{Resumable: true, Limit: 1}},
	} {
		h.catalog.nextUpQueries = nil
		w := h.get("/compat/Shows/NextUp"+tc.query, testOtherToken)
		if w.Code != http.StatusOK || len(h.catalog.nextUpQueries) != 1 || !reflect.DeepEqual(h.catalog.nextUpQueries[0], tc.want) {
			t.Fatalf("%s: %d %s\nquery %+v\nwant  %+v", tc.name, w.Code, w.Body, h.catalog.nextUpQueries, tc.want)
		}
	}
	// A parent the reader cannot see, a parent of another kind or another
	// series than the one named lists nothing, without a next up read.
	h.catalog.nextUpQueries = nil
	for _, query := range []string{"?parentId=" + wire(testLibMovies), "?parentId=" + strings.Repeat("ab", 16), "?parentId=" + wire(testEpisode1ID),
		"?parentId=" + wire(testSeriesID) + "&seriesId=" + wire(testSeason1ID), "?parentId=" + wire(testSeason1ID) + "&seriesId=" + wire(testEpisode1ID)} {
		if body := h.get("/compat/Shows/NextUp"+query, testOtherToken).Body.String(); body != emptyQueryResult {
			t.Fatalf("%s: %s", query, body)
		}
	}
	for _, query := range []string{"?nextUpDateCutoff=yesterday", "?enableResumable=maybe", "?seriesId=x", "?parentId=" + strings.Repeat("0", 32), "?enableRewatching=1", "?Limit=-1"} {
		assertGeneric(t, query, h.get("/compat/Shows/NextUp"+query, testOtherToken), http.StatusBadRequest)
	}
	assertEmpty(t, "other user", h.get("/compat/Shows/NextUp?userId="+wire(testOtherID), nativeToken), http.StatusForbidden)
	if len(h.catalog.nextUpQueries) != 0 {
		t.Fatalf("read next up: %+v", h.catalog.nextUpQueries)
	}
}

// TestLatest checks /Items/Latest and its legacy route (P1-1): an array of
// the newest unplayed items, episodes of one visible series grouped into
// the series with ChildCount, and the member mapping.
func TestLatest(t *testing.T) {
	h := newLibraryHarness(t, http.StatusNotFound, true)
	// Newest first: the double episode, the movie, the first episode.
	h.catalog.page = domain.BrowsePage{Items: []domain.BrowseItem{testEpisode2, testMovie, testEpisode1}, Total: 3}
	checkGolden(t, "items_latest.json", h.get("/compat/Items/Latest?Fields=Overview,DateCreated", adminToken))
	unplayed := false
	latestSort := []domain.BrowseSort{{Key: domain.BrowseSortDateAdded, Descending: true}, {Key: domain.BrowseSortNumbered, Descending: true}, {Key: domain.BrowseSortProductionYear, Descending: true}}
	want := domain.BrowseQuery{Scope: domain.BrowseAll, Kinds: []string{"Episode", "HomeVideo", "Movie"}, Sort: latestSort, Limit: 100, Played: &unplayed, WithOverview: true}
	if len(h.catalog.queries) != 1 || !reflect.DeepEqual(h.catalog.queries[0], want) {
		t.Fatalf("query %+v\nwant  %+v", h.catalog.queries, want)
	}
	for query, names := range map[string][]string{
		"":                  {"Dark", "Arrival"},
		"?groupItems=false": {"Lies / Past and Present", "Arrival", "Secrets"},
		// Upstream stops at the limit: the group has one episode then.
		"?Limit=1": {"Lies / Past and Present"},
	} {
		if got := showNames(t, h.get("/compat/Items/Latest"+query, adminToken)); !slices.Equal(got, names) {
			t.Fatalf("%q: %v, want %v", query, got, names)
		}
	}
	if body := h.get("/compat/Items/Latest", adminToken).Body.String(); !strings.Contains(body, `"ChildCount":2`) || strings.Count(body, `"ChildCount"`) != 1 {
		t.Fatalf("series group: %s", body)
	}
	played := true
	for _, tc := range []struct {
		name, path string
		change     func(*domain.BrowseQuery)
	}{
		{"played", "/compat/Items/Latest?IsPlayed=true", func(q *domain.BrowseQuery) { q.Played = &played }},
		{"limit", "/compat/Items/Latest?limit=3", func(q *domain.BrowseQuery) { q.Limit = 15 }},
		{"clamped", "/compat/Items/Latest?limit=1000", func(q *domain.BrowseQuery) { q.Limit = domain.BrowseLimitMax }},
		{"types", "/compat/Items/Latest?includeItemTypes=Series,Audio", func(q *domain.BrowseQuery) { q.Kinds = []string{"Series"} }},
		{"library", "/compat/Items/Latest?parentId=" + wire(testLibShows), func(q *domain.BrowseQuery) { q.Scope, q.ParentID = domain.BrowseParentRecursive, testLibShows }},
		{"series", "/compat/Items/Latest?ParentId=" + wire(testSeriesID), func(q *domain.BrowseQuery) { q.Scope, q.ParentID = domain.BrowseParentRecursive, testSeriesID }},
		{"season", "/compat/Items/Latest?parentId=" + testSeason1ID, func(q *domain.BrowseQuery) { q.Scope, q.ParentID = domain.BrowseParentRecursive, testSeason1ID }},
		{"legacy route", "/compat/Users/" + wire(testAdminID) + "/Items/Latest", func(*domain.BrowseQuery) {}},
	} {
		h.catalog.queries = nil
		query := want
		query.WithOverview = false
		tc.change(&query)
		if w := h.get(tc.path, adminToken); w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), "[") || len(h.catalog.queries) != 1 || !reflect.DeepEqual(h.catalog.queries[0], query) {
			t.Fatalf("%s: %d %s\nquery %+v\nwant  %+v", tc.name, w.Code, w.Body, h.catalog.queries, query)
		}
	}
	// Answers without a listing: an empty array.
	h.catalog.queries = nil
	for _, path := range []string{"/compat/Items/Latest?Limit=0", "/compat/Items/Latest?includeItemTypes=Audio", "/compat/Items/Latest?parentId=" + wire(testMovieID),
		"/compat/Items/Latest?parentId=" + strings.Repeat("ab", 16), "/compat/Items/Latest?parentId=" + wire(testEpisode1ID)} {
		if body := h.get(path, adminToken).Body.String(); body != `[]` {
			t.Fatalf("%s: %s", path, body)
		}
	}
	if len(h.catalog.queries) != 0 {
		t.Fatalf("listed: %+v", h.catalog.queries)
	}
	for _, query := range []string{"?parentId=x", "?isPlayed=yes", "?groupItems=0", "?limit=-1", "?includeItemTypes=Mo%20vie", "?enableImages=maybe"} {
		assertGeneric(t, query, h.get("/compat/Items/Latest"+query, adminToken), http.StatusBadRequest)
	}
	assertEmpty(t, "other user", h.get("/compat/Users/"+wire(testOtherID)+"/Items/Latest", nativeToken), http.StatusForbidden)
	assertEmpty(t, "no token", h.do(http.MethodGet, "/compat/Items/Latest", nil), http.StatusUnauthorized)
	// The literal route is not an item lookup.
	if w := h.get("/compat/items/latest", nativeToken); w.Code != http.StatusOK || w.Body.String() == "" || w.Body.String()[0] != '[' {
		t.Fatalf("case-insensitive literal: %d %s", w.Code, w.Body)
	}
	// A group whose series lookup fails lists its newest episode.
	lost := testEpisode1
	lost.ID, lost.SeriesID = "d2000000-0000-4000-8000-000000000003", "d0000000-0000-4000-8000-0000000000ff"
	lostToo := lost
	lostToo.ID = "d2000000-0000-4000-8000-000000000004"
	h.catalog.page = domain.BrowsePage{Items: []domain.BrowseItem{lost, lostToo}, Total: 2}
	if got := showNames(t, h.get("/compat/Items/Latest", adminToken)); !slices.Equal(got, []string{"Secrets"}) {
		t.Fatalf("lost series: %v", got)
	}
}

// TestItemDtoShowMembers pins which kinds carry the season and episode
// members (P1-1): IndexNumber 0 is sent, IndexNumberEnd only past
// IndexNumber, the series and season only when known, and DateCreated
// only when asked for and known.
func TestItemDtoShowMembers(t *testing.T) {
	rt := &router{opts: Options{ServerID: testServerID, Library: &LibraryOptions{}}}
	same := testEpisode1
	same.IndexEnd = intp(1)
	alone := testEpisode1
	alone.SeasonID, alone.SeasonTitle, alone.SeriesID, alone.SeriesTitle = "", "", "", ""
	movie := testMovie
	movie.Index, movie.SeriesID, movie.SeriesTitle, movie.AddedAt = intp(4), testSeriesID, "Dark", testEpisode1.AddedAt
	dated := map[string]bool{fieldDateCreated: true}
	for _, tc := range []struct {
		name    string
		item    domain.BrowseItem
		fields  map[string]bool
		present []string
		absent  []string
	}{
		{"specials", testSpecials, dated, []string{`"IndexNumber":0`, `"SeriesName":"Dark"`, `"SeriesId":"` + wire(testSeriesID) + `"`},
			[]string{"IndexNumberEnd", "ParentIndexNumber", "SeasonId", "SeasonName", "DateCreated"}},
		{"double episode", testEpisode2, dated, []string{`"IndexNumber":2`, `"IndexNumberEnd":3`, `"ParentIndexNumber":1`, `"SeasonId":"` + wire(testSeason1ID) + `"`,
			`"SeasonName":"Season 1"`, `"SeriesId":"` + wire(testSeriesID) + `"`, `"DateCreated":"2024-03-02T08:00:00.0000000Z"`}, nil},
		{"date not asked for", testEpisode1, nil, []string{`"IndexNumber":1`}, []string{"DateCreated", "IndexNumberEnd"}},
		{"end equal to the number", same, nil, []string{`"IndexNumber":1`}, []string{"IndexNumberEnd"}},
		{"series and season unseen", alone, nil, []string{`"IndexNumber":1`, `"ParentIndexNumber":1`}, []string{"SeriesId", "SeriesName", "SeasonId", "SeasonName"}},
		{"movie", movie, dated, []string{`"DateCreated":"2024-03-01T20:15:00.0000000Z"`}, []string{"IndexNumber", "SeriesId", "SeriesName"}},
	} {
		dto, err := rt.itemDto(tc.item, tc.fields)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(dto)
		for _, member := range tc.present {
			if !strings.Contains(string(body), member) {
				t.Errorf("%s: %s missing in %s", tc.name, member, body)
			}
		}
		for _, member := range tc.absent {
			if strings.Contains(string(body), `"`+member+`"`) {
				t.Errorf("%s: %s present in %s", tc.name, member, body)
			}
		}
	}
}

func TestLatestGroups(t *testing.T) {
	episode := func(id, series string) domain.BrowseItem {
		return domain.BrowseItem{ID: id, Kind: "Episode", SeriesID: series}
	}
	movie := func(id string) domain.BrowseItem { return domain.BrowseItem{ID: id, Kind: "Movie"} }
	render := func(groups []latestGroup) string {
		var parts []string
		for _, g := range groups {
			var ids []string
			for _, item := range g.items {
				ids = append(ids, item.ID)
			}
			parts = append(parts, g.seriesID+":"+strings.Join(ids, ","))
		}
		return strings.Join(parts, " ")
	}
	items := []domain.BrowseItem{episode("e1", "A"), movie("m1"), episode("e2", "B"), episode("e3", "A"), episode("e4", ""), episode("e5", "B"), movie("m2")}
	for _, tc := range []struct {
		name  string
		group bool
		limit int
		want  string
	}{
		// A group keeps the position of its newest episode; an episode of
		// a series the reader cannot see stands alone.
		{"grouped", true, 20, "A:e1,e3 :m1 B:e2,e5 :e4 :m2"},
		{"not grouped", false, 20, ":e1 :m1 :e2 :e3 :e4 :e5 :m2"},
		// Like upstream the walk stops once the limit is reached, so later
		// episodes of a listed series are not counted.
		{"limit", true, 2, "A:e1 :m1"},
		{"limit not grouped", false, 3, ":e1 :m1 :e2"},
		{"limit after a group grew", true, 4, "A:e1,e3 :m1 B:e2 :e4"},
	} {
		if got := render(latestGroups(items, tc.group, tc.limit)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := latestGroups(nil, true, 5); len(got) != 0 {
		t.Fatalf("nothing: %v", got)
	}
}

func TestAdjacentItems(t *testing.T) {
	items := []domain.BrowseItem{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	ids := func(items []domain.BrowseItem) string {
		var out []string
		for _, item := range items {
			out = append(out, item.ID)
		}
		return strings.Join(out, "")
	}
	for id, want := range map[string]string{"": "abcd", "b": "abc", "a": "ab", "d": "cd", "x": "abcd"} {
		if got := ids(adjacentItems(items, id)); got != want {
			t.Errorf("adjacent to %q: %s, want %s", id, got, want)
		}
	}
	if got := adjacentItems([]domain.BrowseItem{{ID: "a"}}, "a"); ids(got) != "a" {
		t.Fatalf("single item: %v", got)
	}
}
