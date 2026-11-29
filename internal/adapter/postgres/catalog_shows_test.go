package postgres

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/domain"
)

// showsFixture is a series whose seasons and episodes take their numbers
// from every identification source (G21.2): the file name
// (catalog_scan_items), the NFO facts and locked corrections. The job
// fixture's library holds it, three movies with and without a date added,
// and a second watched series; another library holds a series the viewer
// cannot see. The viewer and a second user are granted the library.
type showsFixture struct {
	jobFixture
	lib, other     string
	viewer, second string
	// The series "Show": Specials (season 0), Season 1, Season 2,
	// Season 10, a season without a number, and Direct S02E02 linked to
	// the series itself.
	series, specials, season1, season2, season10, seasonUnknown     string
	special, e01, e02, e0304, e05, e06, e07, s02e01, direct, s10e01 string
	// otherShow is a second series of the library with two episodes.
	otherShow, otherE01, otherE02 string
	// movieNew has a dateAdded fact, movieOld only a file stamp and
	// movieNone neither.
	movieNew, movieOld, movieNone string
	// hiddenSeries and hiddenEpisode are in the library the viewer is not
	// granted.
	hiddenSeries, hiddenEpisode string
	sources                     int
}

func newShowsFixture(t *testing.T) *showsFixture {
	t.Helper()
	f := &showsFixture{jobFixture: newJobFixture(t)}
	f.lib = f.registration.Library.ID
	other, err := f.s.RegisterLibrary(f.ctx, "shows-hidden-Qv5", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.other = other.Library.ID
	f.series = f.item(t, f.lib, "Series", "Show", "", "")
	f.specials = f.item(t, f.lib, "Season", "Specials", f.series, "Series")
	f.scan(t, f.specials, "Season", p(0), nil, nil)
	f.special = f.item(t, f.lib, "Episode", "Special 1", f.specials, "Season")
	f.scan(t, f.special, "Episode", p(0), p(1), p(1))
	// Season 1 is numbered by its NFO only.
	f.season1 = f.item(t, f.lib, "Season", "Season 1", f.series, "Series")
	f.fact(t, f.season1, "seasonNumber", "1")
	f.e01 = f.item(t, f.lib, "Episode", "S01E01", f.season1, "Season")
	f.scan(t, f.e01, "Episode", p(1), p(1), p(1))
	// The NFO episode number wins over the file name's 9.
	f.e02 = f.item(t, f.lib, "Episode", "S01E02 a", f.season1, "Season")
	f.scan(t, f.e02, "Episode", p(1), p(9), p(9))
	f.fact(t, f.e02, "episodeNumber", "2")
	f.e0304 = f.item(t, f.lib, "Episode", "S01E03-E04", f.season1, "Season")
	f.scan(t, f.e0304, "Episode", p(1), p(3), p(4))
	// The locked correction wins over the file name's 50.
	f.e05 = f.item(t, f.lib, "Episode", "S01E05", f.season1, "Season")
	f.scan(t, f.e05, "Episode", p(1), p(50), p(50))
	imageRepositoryExec(t, f.jobFixture, `INSERT INTO item_identity_corrections(item_id,library_id,revision,episode,episode_end) VALUES($1::uuid,$2::uuid,2,5,5)`, f.e05, f.lib)
	f.e06 = f.item(t, f.lib, "Episode", "S01E06 hidden", f.season1, "Season")
	f.scan(t, f.e06, "Episode", p(1), p(6), p(6))
	f.e07 = f.item(t, f.lib, "Episode", "S01E07", f.season1, "Season")
	f.scan(t, f.e07, "Episode", p(1), p(7), p(7))
	f.season2 = f.item(t, f.lib, "Season", "Season 2", f.series, "Series")
	f.scan(t, f.season2, "Season", p(2), nil, nil)
	// Only an NFO episode number: the season number is its season's.
	f.s02e01 = f.item(t, f.lib, "Episode", "S02E01", f.season2, "Season")
	f.fact(t, f.s02e01, "episodeNumber", "1")
	f.direct = f.item(t, f.lib, "Episode", "Direct S02E02", f.series, "Series")
	f.scan(t, f.direct, "Episode", p(2), p(2), p(2))
	f.season10 = f.item(t, f.lib, "Season", "Season 10", f.series, "Series")
	f.scan(t, f.season10, "Season", p(10), nil, nil)
	f.s10e01 = f.item(t, f.lib, "Episode", "S10E01", f.season10, "Season")
	f.scan(t, f.s10e01, "Episode", p(10), p(1), p(1))
	f.seasonUnknown = f.item(t, f.lib, "Season", "Season Unknown", f.series, "Series")

	f.otherShow = f.item(t, f.lib, "Series", "Another Show", "", "")
	otherSeason := f.item(t, f.lib, "Season", "Season 1", f.otherShow, "Series")
	f.scan(t, otherSeason, "Season", p(1), nil, nil)
	f.otherE01 = f.item(t, f.lib, "Episode", "Another E01", otherSeason, "Season")
	f.scan(t, f.otherE01, "Episode", p(1), p(1), p(1))
	f.otherE02 = f.item(t, f.lib, "Episode", "Another E02", otherSeason, "Season")
	f.scan(t, f.otherE02, "Episode", p(1), p(2), p(2))

	f.movieNew = f.item(t, f.lib, "Movie", "Movie New", "", "")
	f.fact(t, f.movieNew, "dateAdded", `"2025-06-01T10:00:00+02:00"`)
	f.source(t, f.movieNew, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	f.movieOld = f.item(t, f.lib, "Movie", "Movie Old", "", "")
	f.source(t, f.movieOld, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC))
	f.movieNone = f.item(t, f.lib, "Movie", "Movie None", "", "")
	// The earliest stamp of a series' or season's episodes dates it.
	f.source(t, f.e01, time.Date(2023, 11, 14, 22, 13, 20, 0, time.UTC))
	f.source(t, f.e07, time.Date(2023, 12, 1, 0, 0, 0, 0, time.UTC))
	f.fact(t, f.e02, "dateAdded", `"2023-01-02"`)

	f.hiddenSeries = f.item(t, f.other, "Series", "Hidden Show Qv5", "", "")
	f.hiddenEpisode = f.item(t, f.other, "Episode", "Hidden E01 Qv5", f.hiddenSeries, "Series")
	f.scan(t, f.hiddenEpisode, "Episode", p(1), p(1), p(1))

	for _, viewer := range []struct {
		name string
		id   *string
	}{{"shows-viewer", &f.viewer}, {"shows-second", &f.second}} {
		token, err := f.s.Provision(f.ctx, viewer.name, access.ClientNative, false)
		if err != nil {
			t.Fatal(err)
		}
		principal, err := f.s.Authenticate(f.ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		*viewer.id = principal.UserID
		imageRepositoryExec(t, f.jobFixture, `INSERT INTO library_acl(user_id,library_id) VALUES($1::uuid,$2::uuid)`, principal.UserID, f.lib)
	}
	if _, err := f.s.SetItemAccessRule(f.ctx, f.a, f.viewer, f.e06, domain.ItemAccessHide); err != nil {
		t.Fatal(err)
	}
	return f
}

func p(v int) *int { return &v }

func (f *showsFixture) item(t *testing.T, library, kind, title, parent, parentKind string) string {
	t.Helper()
	id := detailsItem(t, f.jobFixture, library, title, kind)
	if parent != "" {
		imageRepositoryExec(t, f.jobFixture, `INSERT INTO item_parent_links(item_id,library_id,item_kind,parent_id,parent_kind) VALUES($1::uuid,$2::uuid,$3,$4::uuid,$5)`,
			id, library, kind, parent, parentKind)
	}
	return id
}

// scan records the numbers a file name gave the item.
func (f *showsFixture) scan(t *testing.T, item, kind string, season, episode, end *int) {
	t.Helper()
	imageRepositoryExec(t, f.jobFixture, `INSERT INTO catalog_scan_items(item_id,library_id,kind,group_digest,parser_version,scan_title,season,episode,episode_end)
 SELECT i.id,i.library_id,$2,sha256(convert_to(i.id::text,'UTF8')),'shows-test','scan title',$3,$4,$5 FROM items i WHERE i.id=$1::uuid`, item, kind, season, episode, end)
}

// fact stores one metadata fact the way an NFO projection or an
// administrator would.
func (f *showsFixture) fact(t *testing.T, item, field, value string) {
	t.Helper()
	imageRepositoryExec(t, f.jobFixture, `INSERT INTO item_metadata_facts(item_id,field,value,source,updated_at) VALUES($1::uuid,$2,$3::jsonb,'manual',now())`, item, field, value)
}

// source registers one synchronised source of the item with the file stamp
// modified.
func (f *showsFixture) source(t *testing.T, item string, modified time.Time) {
	t.Helper()
	f.sources++
	relative := fmt.Sprintf("shows/source-%02d.mkv", f.sources)
	source := sidecarSource(t, f.jobFixture, item, relative)
	imageRepositoryExec(t, f.jobFixture, `INSERT INTO catalog_scan_sources(source_id,library_id,item_id,root_id,relative_path,size,modified_unix_nano,parser_version)
 VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,1,$6,'shows-test')`, source, f.lib, item, f.registration.RootID, relative, modified.UnixNano())
}

// watch stores the user's playback state of an episode.
func (f *showsFixture) watch(t *testing.T, user, item string, played bool, resume int64, at time.Time) {
	t.Helper()
	imageRepositoryExec(t, f.jobFixture, `INSERT INTO user_item_data(user_id,item_id,resume_ticks,played,play_count,last_played_at,updated_at) VALUES($1::uuid,$2::uuid,$3,$4,1,$5,now())
 ON CONFLICT (user_id,item_id) DO UPDATE SET resume_ticks=EXCLUDED.resume_ticks,played=EXCLUDED.played,last_played_at=EXCLUDED.last_played_at`, user, item, resume, played, at)
}

// titles maps item IDs to the fixture titles for readable failures.
func (f *showsFixture) titles(t *testing.T, items []domain.BrowseItem) []string {
	t.Helper()
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.Title)
	}
	return out
}

func numberText(v *int) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprint(*v)
}

// showText renders the numbering and show members of one item.
func showText(item domain.BrowseItem) string {
	return fmt.Sprintf("%s index=%s end=%s parent=%s season=%s/%s series=%s/%s", item.Title, numberText(item.Index), numberText(item.IndexEnd), numberText(item.ParentIndex),
		item.SeasonID, item.SeasonTitle, item.SeriesID, item.SeriesTitle)
}

// TestBrowseShowNumbersPostgres checks the numbering, the series and season
// members and the date added of the browse model (P1-1): the effective
// identification order, the season fallback of an episode, visibility of
// the series and season, the numbered default order and the played filter.
func TestBrowseShowNumbersPostgres(t *testing.T) {
	f := newShowsFixture(t)
	get := func(id string) domain.BrowseItem {
		t.Helper()
		item, err := f.s.GetBrowseItem(f.ctx, f.viewer, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return item
	}
	want := map[string]string{
		f.specials:      fmt.Sprintf("Specials index=0 end=- parent=- season=/ series=%s/Show", f.series),
		f.season10:      fmt.Sprintf("Season 10 index=10 end=- parent=- season=/ series=%s/Show", f.series),
		f.seasonUnknown: fmt.Sprintf("Season Unknown index=- end=- parent=- season=/ series=%s/Show", f.series),
		f.e02:           fmt.Sprintf("S01E02 a index=2 end=- parent=1 season=%s/Season 1 series=%s/Show", f.season1, f.series),
		f.e0304:         fmt.Sprintf("S01E03-E04 index=3 end=4 parent=1 season=%s/Season 1 series=%s/Show", f.season1, f.series),
		f.e05:           fmt.Sprintf("S01E05 index=5 end=- parent=1 season=%s/Season 1 series=%s/Show", f.season1, f.series),
		f.s02e01:        fmt.Sprintf("S02E01 index=1 end=- parent=2 season=%s/Season 2 series=%s/Show", f.season2, f.series),
		f.direct:        fmt.Sprintf("Direct S02E02 index=2 end=- parent=2 season=/ series=%s/Show", f.series),
		f.series:        "Show index=- end=- parent=- season=/ series=/",
		f.movieNew:      "Movie New index=- end=- parent=- season=/ series=/",
	}
	for id, text := range want {
		if got := showText(get(id)); got != text {
			t.Errorf("detail:\n got %s\nwant %s", got, text)
		}
	}
	library, err := f.s.GetBrowseItem(f.ctx, f.viewer, f.lib)
	if err != nil || library.Kind != domain.BrowseKindLibrary || library.Index != nil || library.SeriesID != "" || !library.AddedAt.IsZero() {
		t.Fatalf("library detail: %+v %v", library, err)
	}

	// Listings carry the same members; a series and its seasons list in
	// number order, unnumbered last, without an explicit order.
	browse := func(q domain.BrowseQuery) domain.BrowsePage {
		t.Helper()
		if q.Limit == 0 {
			q.Limit = 50
		}
		page, err := f.s.BrowseItems(f.ctx, f.viewer, q)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	seasons := browse(domain.BrowseQuery{Scope: domain.BrowseParent, ParentID: f.series, Kinds: []string{"Season"}})
	if got := f.titles(t, seasons.Items); !slices.Equal(got, []string{"Specials", "Season 1", "Season 2", "Season 10", "Season Unknown"}) {
		t.Fatalf("seasons in number order: %v", got)
	}
	byName := browse(domain.BrowseQuery{Scope: domain.BrowseParent, ParentID: f.series, Kinds: []string{"Season"}, Sort: []domain.BrowseSort{{Key: domain.BrowseSortName}}})
	if got := f.titles(t, byName.Items); !slices.Equal(got, []string{"Season 1", "Season 10", "Season 2", "Season Unknown", "Specials"}) {
		t.Fatalf("seasons by name: %v", got)
	}
	children := browse(domain.BrowseQuery{Scope: domain.BrowseParent, ParentID: f.season1})
	if got := f.titles(t, children.Items); !slices.Equal(got, []string{"S01E01", "S01E02 a", "S01E03-E04", "S01E05", "S01E07"}) {
		t.Fatalf("season 1 in number order: %v", got)
	}
	for _, item := range children.Items {
		if item.ID == f.e0304 && showText(item) != want[f.e0304] {
			t.Fatalf("listed episode: %s", showText(item))
		}
	}
	descending := browse(domain.BrowseQuery{Scope: domain.BrowseParent, ParentID: f.season1, Sort: []domain.BrowseSort{{Key: domain.BrowseSortNumbered, Descending: true}}, Limit: 2})
	if got := f.titles(t, descending.Items); !slices.Equal(got, []string{"S01E07", "S01E05"}) || descending.Total != 5 {
		t.Fatalf("season 1 descending: %v %d", got, descending.Total)
	}
	// Movies without numbers keep the name order.
	movies := browse(domain.BrowseQuery{Kinds: []string{"Movie"}})
	if got := f.titles(t, movies.Items); !slices.Equal(got, []string{"Movie New", "Movie None", "Movie Old"}) {
		t.Fatalf("movies: %v", got)
	}

	// Date added: the fact, else the earliest file stamp of the item or,
	// for a series or season, of its episodes; nothing sorts last.
	latest := browse(domain.BrowseQuery{Kinds: []string{"Movie", "Series"}, Sort: []domain.BrowseSort{{Key: domain.BrowseSortDateAdded, Descending: true}, {Key: domain.BrowseSortName}}})
	if got := f.titles(t, latest.Items); !slices.Equal(got, []string{"Movie New", "Movie Old", "Show", "Another Show", "Movie None"}) {
		t.Fatalf("by date added: %v", got)
	}
	added := map[string]time.Time{}
	for _, item := range latest.Items {
		added[item.Title] = item.AddedAt
	}
	firstEpisode := time.Date(2023, 11, 14, 22, 13, 20, 0, time.UTC)
	if !added["Movie New"].Equal(time.Date(2025, 6, 1, 8, 0, 0, 0, time.UTC)) || !added["Movie Old"].Equal(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)) ||
		!added["Show"].Equal(firstEpisode) || !added["Movie None"].IsZero() || !added["Another Show"].IsZero() {
		t.Fatalf("dates added: %v", added)
	}
	// A season is dated by its episodes' files; an episode by its own fact
	// (a date-only value is midnight UTC), else its file.
	for id, at := range map[string]time.Time{f.season1: firstEpisode, f.e01: firstEpisode, f.e02: time.Date(2023, 1, 2, 0, 0, 0, 0, time.UTC), f.season2: {}} {
		if got := get(id).AddedAt; !got.Equal(at) {
			t.Fatalf("%s date added: %v, want %v", get(id).Title, got, at)
		}
	}
	// Only the episodes the reader can see date a series or season
	// (G48.3): the viewer's hidden S01E06 gets the earliest file stamp of
	// all, which neither the viewer's Show and Season 1 nor their order
	// may reveal; the second user, who sees S01E06, gets its date.
	f.source(t, f.otherE01, time.Date(2022, 6, 1, 0, 0, 0, 0, time.UTC))
	hiddenStamp := time.Date(2021, 3, 4, 5, 6, 7, 0, time.UTC)
	f.source(t, f.e06, hiddenStamp)
	if _, err := f.s.GetBrowseItem(f.ctx, f.viewer, f.e06); err != domain.ErrNotFound {
		t.Fatalf("hidden episode: %v", err)
	}
	latestSeries := func(user string) []string {
		t.Helper()
		page, err := f.s.BrowseItems(f.ctx, user, domain.BrowseQuery{Kinds: []string{"Series"}, Sort: []domain.BrowseSort{{Key: domain.BrowseSortDateAdded, Descending: true}}, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			out = append(out, item.Title+" "+item.AddedAt.Format(time.RFC3339))
		}
		return out
	}
	for _, c := range []struct {
		user   string
		dated  time.Time
		series []string
	}{
		{f.viewer, firstEpisode, []string{"Show 2023-11-14T22:13:20Z", "Another Show 2022-06-01T00:00:00Z"}},
		{f.second, hiddenStamp, []string{"Another Show 2022-06-01T00:00:00Z", "Show 2021-03-04T05:06:07Z"}},
	} {
		for _, id := range []string{f.series, f.season1} {
			item, err := f.s.GetBrowseItem(f.ctx, c.user, id)
			if err != nil || !item.AddedAt.Equal(c.dated) {
				t.Fatalf("%s date added for %s: %v %v, want %v", item.Title, c.user, item.AddedAt, err, c.dated)
			}
		}
		if got := latestSeries(c.user); !slices.Equal(got, c.series) {
			t.Fatalf("series by date added for %s: %v, want %v", c.user, got, c.series)
		}
	}

	// The played filter keeps the user's own state.
	f.watch(t, f.viewer, f.movieNew, true, 0, time.Now())
	f.watch(t, f.second, f.movieOld, true, 0, time.Now())
	played, unplayed := true, false
	if got := f.titles(t, browse(domain.BrowseQuery{Kinds: []string{"Movie"}, Played: &played}).Items); !slices.Equal(got, []string{"Movie New"}) {
		t.Fatalf("played: %v", got)
	}
	if got := f.titles(t, browse(domain.BrowseQuery{Kinds: []string{"Movie"}, Played: &unplayed}).Items); !slices.Equal(got, []string{"Movie None", "Movie Old"}) {
		t.Fatalf("unplayed: %v", got)
	}

	// The continue watching list carries the members too.
	f.watch(t, f.viewer, f.e0304, false, 600_000_000, time.Now())
	resume, err := f.s.ListResume(f.ctx, f.viewer, domain.ResumeQuery{Limit: 10})
	if err != nil || len(resume.Items) != 1 || showText(resume.Items[0].Item) != want[f.e0304] {
		t.Fatalf("resume: %+v %v", resume, err)
	}

	// A series or season the reader cannot see is never named: an episode
	// allowed by its own rule under a hidden series has no series or season.
	if _, err := f.s.SetItemAccessRule(f.ctx, f.a, f.viewer, f.series, domain.ItemAccessHide); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetItemAccessRule(f.ctx, f.a, f.viewer, f.e07, domain.ItemAccessAllow); err != nil {
		t.Fatal(err)
	}
	if got := showText(get(f.e07)); got != "S01E07 index=7 end=- parent=1 season=/ series=/" {
		t.Fatalf("episode of a hidden series: %s", got)
	}
	if listed := browse(domain.BrowseQuery{Kinds: []string{"Episode"}, SearchTerm: "S01E07"}); len(listed.Items) != 1 ||
		showText(listed.Items[0]) != "S01E07 index=7 end=- parent=1 season=/ series=/" {
		t.Fatalf("listed episode of a hidden series: %+v", listed.Items)
	}
	if _, err := f.s.GetBrowseItem(f.ctx, f.viewer, f.e01); err != domain.ErrNotFound {
		t.Fatalf("episode of a hidden series without its own rule: %v", err)
	}
	second, err := f.s.GetBrowseItem(f.ctx, f.second, f.e07)
	if err != nil || showText(second) != fmt.Sprintf("S01E07 index=7 end=- parent=1 season=%s/Season 1 series=%s/Show", f.season1, f.series) {
		t.Fatalf("another user's view: %s %v", showText(second), err)
	}
}

// TestBrowseItemsByIDsPostgres checks the listing of known items (IDs),
// such as one page of playlist entries: only the named items the reader
// can see, with the numbering and show members of every listing and the
// kind filter; a hidden item, one of an ungranted library and a missing
// one are left out alike, and a repeated identifier lists its item once.
func TestBrowseItemsByIDsPostgres(t *testing.T) {
	f := newShowsFixture(t)
	missing := "00000000-0000-4000-8000-0000000000a1"
	ids := []string{f.e0304, f.e06, f.hiddenEpisode, f.movieNew, f.season1, missing, f.e0304}
	listed := func(user string, kinds ...string) (map[string]string, int) {
		t.Helper()
		page, err := f.s.BrowseItems(f.ctx, user, domain.BrowseQuery{IDs: ids, Kinds: kinds, Limit: len(ids)})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, item := range page.Items {
			out[item.ID] = showText(item)
		}
		return out, page.Total
	}
	episode := fmt.Sprintf("S01E03-E04 index=3 end=4 parent=1 season=%s/Season 1 series=%s/Show", f.season1, f.series)
	season := fmt.Sprintf("Season 1 index=1 end=- parent=- season=/ series=%s/Show", f.series)
	if got, total := listed(f.viewer, "Season", "Episode"); !maps.Equal(got, map[string]string{f.e0304: episode, f.season1: season}) || total != 2 {
		t.Fatalf("viewer's seasons and episodes: %v (%d)", got, total)
	}
	want := map[string]string{f.e0304: episode, f.season1: season, f.movieNew: "Movie New index=- end=- parent=- season=/ series=/",
		f.e06: fmt.Sprintf("S01E06 hidden index=6 end=- parent=1 season=%s/Season 1 series=%s/Show", f.season1, f.series)}
	if got, total := listed(f.second); !maps.Equal(got, want) || total != 4 {
		t.Fatalf("second user's items: %v (%d)", got, total)
	}
}

// TestListEpisodesPostgres checks the episode listing of a series or a
// season (P1-1): number order, the season of a directly linked episode,
// the start and adjacency windows before paging, the total and the hidden
// episode, series and season.
func TestListEpisodesPostgres(t *testing.T) {
	f := newShowsFixture(t)
	list := func(q domain.EpisodeQuery) ([]string, int) {
		t.Helper()
		if q.Limit == 0 {
			q.Limit = 50
		}
		page, err := f.s.ListEpisodes(f.ctx, f.viewer, q)
		if err != nil {
			t.Fatalf("%+v: %v", q, err)
		}
		return f.titles(t, page.Items), page.Total
	}
	all := []string{"Special 1", "S01E01", "S01E02 a", "S01E03-E04", "S01E05", "S01E07", "S02E01", "Direct S02E02", "S10E01"}
	for _, tc := range []struct {
		name  string
		q     domain.EpisodeQuery
		want  []string
		total int
	}{
		{"series", domain.EpisodeQuery{SeriesID: f.series}, all, 9},
		{"season 1", domain.EpisodeQuery{SeasonID: f.season1}, all[1:6], 5},
		{"season 2 with the direct episode", domain.EpisodeQuery{SeasonID: f.season2}, []string{"S02E01", "Direct S02E02"}, 2},
		{"season number 2", domain.EpisodeQuery{SeriesID: f.series, Season: p(2)}, []string{"S02E01", "Direct S02E02"}, 2},
		{"specials by number", domain.EpisodeQuery{SeriesID: f.series, Season: p(0)}, []string{"Special 1"}, 1},
		{"start", domain.EpisodeQuery{SeriesID: f.series, StartItemID: f.e05}, all[4:], 5},
		{"start at a hidden episode", domain.EpisodeQuery{SeriesID: f.series, StartItemID: f.e06}, []string{}, 0},
		{"start at a missing episode", domain.EpisodeQuery{SeriesID: f.series, StartItemID: f.hiddenEpisode}, []string{}, 0},
		{"adjacent", domain.EpisodeQuery{SeriesID: f.series, AdjacentTo: f.e05}, []string{"S01E03-E04", "S01E05", "S01E07"}, 3},
		{"adjacent to the first", domain.EpisodeQuery{SeriesID: f.series, AdjacentTo: f.special}, []string{"Special 1", "S01E01"}, 2},
		{"adjacent to the last", domain.EpisodeQuery{SeasonID: f.season1, AdjacentTo: f.e07}, []string{"S01E05", "S01E07"}, 2},
		{"adjacent to nothing listed", domain.EpisodeQuery{SeasonID: f.season2, AdjacentTo: f.e05}, []string{"S02E01", "Direct S02E02"}, 2},
		{"start and adjacent", domain.EpisodeQuery{SeriesID: f.series, StartItemID: f.e05, AdjacentTo: f.e07, Limit: 2}, []string{"S01E05", "S01E07"}, 3},
		{"page", domain.EpisodeQuery{SeriesID: f.series, Offset: 3, Limit: 3}, all[3:6], 9},
		{"past the end", domain.EpisodeQuery{SeriesID: f.series, Offset: 20}, []string{}, 9},
		{"hidden series", domain.EpisodeQuery{SeriesID: f.hiddenSeries}, []string{}, 0},
		{"missing series", domain.EpisodeQuery{SeriesID: "10000000-0000-4000-8000-000000000099"}, []string{}, 0},
		{"an episode is not a series", domain.EpisodeQuery{SeriesID: f.e01}, []string{}, 0},
		{"a season is not a series", domain.EpisodeQuery{SeriesID: f.season1}, []string{}, 0},
		{"a series is not a season", domain.EpisodeQuery{SeasonID: f.series}, []string{}, 0},
	} {
		got, total := list(tc.q)
		if !slices.Equal(got, tc.want) || total != tc.total {
			t.Errorf("%s: %v (total %d), want %v (total %d)", tc.name, got, total, tc.want, tc.total)
		}
	}
	page, err := f.s.ListEpisodes(f.ctx, f.viewer, domain.EpisodeQuery{SeasonID: f.season1, Limit: 50, WithOverview: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.ID == f.e0304 && showText(item) != fmt.Sprintf("S01E03-E04 index=3 end=4 parent=1 season=%s/Season 1 series=%s/Show", f.season1, f.series) {
			t.Fatalf("listed episode: %s", showText(item))
		}
		if item.ID == f.e01 && !item.AddedAt.Equal(time.Date(2023, 11, 14, 22, 13, 20, 0, time.UTC)) {
			t.Fatalf("listed date added: %v", item.AddedAt)
		}
	}
	// Another user sees the episode the viewer's rule hides.
	other, err := f.s.ListEpisodes(f.ctx, f.second, domain.EpisodeQuery{SeasonID: f.season1, Limit: 50})
	if err != nil || other.Total != 6 {
		t.Fatalf("second user: %v %v", f.titles(t, other.Items), err)
	}
	if _, err := f.s.ListEpisodes(f.ctx, f.viewer, domain.EpisodeQuery{Limit: 1}); err != domain.ErrInvalid {
		t.Fatalf("invalid query: %v", err)
	}
	// A series or season the viewer cannot see lists nothing, even with an
	// episode its own rule keeps visible.
	if _, err := f.s.SetItemAccessRule(f.ctx, f.a, f.viewer, f.series, domain.ItemAccessHide); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetItemAccessRule(f.ctx, f.a, f.viewer, f.e07, domain.ItemAccessAllow); err != nil {
		t.Fatal(err)
	}
	for _, q := range []domain.EpisodeQuery{{SeriesID: f.series}, {SeasonID: f.season1}} {
		if got, total := list(q); len(got) != 0 || total != 0 {
			t.Fatalf("hidden %+v: %v (total %d)", q, got, total)
		}
	}
}

// TestListNextUpPostgres replays the next up rules (P1-1): the first
// unplayed episode after the last played one, multi-episode files by their
// last episode, specials and hidden episodes aside, the resumable switch,
// the date cutoff, the library filter, the order of several series and
// another user's state.
func TestListNextUpPostgres(t *testing.T) {
	f := newShowsFixture(t)
	next := func(q domain.NextUpQuery) ([]string, int) {
		t.Helper()
		if q.Limit == 0 {
			q.Limit = 50
		}
		page, err := f.s.ListNextUp(f.ctx, f.viewer, q)
		if err != nil {
			t.Fatalf("%+v: %v", q, err)
		}
		return f.titles(t, page.Items), page.Total
	}
	expect := func(step string, q domain.NextUpQuery, want ...string) {
		t.Helper()
		got, total := next(q)
		if want == nil {
			want = []string{}
		}
		if !slices.Equal(got, want) || total != len(want) {
			t.Fatalf("%s: %v (total %d), want %v", step, got, total, want)
		}
	}
	resumable := domain.NextUpQuery{Resumable: true}
	expect("nothing watched", resumable)
	expect("the series, nothing watched", domain.NextUpQuery{SeriesID: f.series, Resumable: true}, "S01E01")
	start := time.Date(2026, 3, 1, 20, 0, 0, 0, time.UTC)
	f.watch(t, f.viewer, f.e01, true, 0, start)
	expect("after E01", resumable, "S01E02 a")
	f.watch(t, f.viewer, f.e02, true, 0, start.Add(time.Hour))
	f.watch(t, f.viewer, f.e0304, true, 0, start.Add(2*time.Hour))
	expect("after the double episode", resumable, "S01E05")
	f.watch(t, f.viewer, f.e05, false, 600_000_000, start.Add(3*time.Hour))
	expect("E05 in progress", resumable, "S01E05")
	expect("E05 in progress, not resumable", domain.NextUpQuery{})
	f.watch(t, f.viewer, f.e05, true, 0, start.Add(4*time.Hour))
	expect("after E05 with E06 hidden", resumable, "S01E07")
	f.watch(t, f.viewer, f.special, true, 0, start.Add(5*time.Hour))
	expect("after a special", resumable, "S01E07")
	expect("since the future", domain.NextUpQuery{Resumable: true, Since: time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)})
	expect("since before", domain.NextUpQuery{Resumable: true, Since: start}, "S01E07")
	expect("another library", domain.NextUpQuery{Resumable: true, LibraryID: f.other})
	expect("this library", domain.NextUpQuery{Resumable: true, LibraryID: f.lib}, "S01E07")
	// Another user's state changes nothing for the viewer.
	f.watch(t, f.second, f.e07, true, 0, start.Add(6*time.Hour))
	f.watch(t, f.second, f.otherE01, true, 0, start.Add(6*time.Hour))
	expect("another user watched", resumable, "S01E07")
	// Several series: most recently watched first, paged with a total.
	f.watch(t, f.viewer, f.otherE01, true, 0, start.Add(7*time.Hour))
	expect("two series", resumable, "Another E02", "S01E07")
	got, total := next(domain.NextUpQuery{Resumable: true, Offset: 1, Limit: 1})
	if !slices.Equal(got, []string{"S01E07"}) || total != 2 {
		t.Fatalf("second page: %v %d", got, total)
	}
	if got, total = next(domain.NextUpQuery{Resumable: true, Offset: 5, Limit: 1}); len(got) != 0 || total != 2 {
		t.Fatalf("past the end: %v %d", got, total)
	}
	page, err := f.s.ListNextUp(f.ctx, f.viewer, domain.NextUpQuery{SeriesID: f.series, Resumable: true, Limit: 1})
	if err != nil || len(page.Items) != 1 || showText(page.Items[0]) != fmt.Sprintf("S01E07 index=7 end=- parent=1 season=%s/Season 1 series=%s/Show", f.season1, f.series) {
		t.Fatalf("listed next episode: %+v %v", page, err)
	}
	// The series named outright still needs to be visible.
	expect("a hidden series", domain.NextUpQuery{SeriesID: f.hiddenSeries, Resumable: true})
	if _, err := f.s.SetItemAccessRule(f.ctx, f.a, f.viewer, f.otherShow, domain.ItemAccessHide); err != nil {
		t.Fatal(err)
	}
	expect("after hiding a series", resumable, "S01E07")
	// A series the viewer cannot see is no candidate, even named outright
	// and with an episode its own rule keeps visible.
	if _, err := f.s.SetItemAccessRule(f.ctx, f.a, f.viewer, f.series, domain.ItemAccessHide); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetItemAccessRule(f.ctx, f.a, f.viewer, f.e07, domain.ItemAccessAllow); err != nil {
		t.Fatal(err)
	}
	expect("a hidden series with an allowed episode", domain.NextUpQuery{SeriesID: f.series, Resumable: true})
	expect("nothing visible watched", resumable)

	// A multi-episode file counts with its last episode: after D E01-E02
	// comes D E03, not another file of episode 2.
	double := f.item(t, f.lib, "Series", "Double Show", "", "")
	season := f.item(t, f.lib, "Season", "Season 1", double, "Series")
	f.scan(t, season, "Season", p(1), nil, nil)
	first := f.item(t, f.lib, "Episode", "D E01-E02", season, "Season")
	f.scan(t, first, "Episode", p(1), p(1), p(2))
	alternative := f.item(t, f.lib, "Episode", "D E02 alternative", season, "Season")
	f.scan(t, alternative, "Episode", p(1), p(2), p(2))
	third := f.item(t, f.lib, "Episode", "D E03", season, "Season")
	f.scan(t, third, "Episode", p(1), p(3), p(3))
	f.watch(t, f.viewer, first, true, 0, start.Add(8*time.Hour))
	expect("after a double episode file", resumable, "D E03")
}
