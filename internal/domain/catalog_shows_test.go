package domain

import (
	"strings"
	"testing"
	"time"
)

func TestValidEpisodeQuery(t *testing.T) {
	const id = "12345678-1234-4234-8234-123456789abc"
	season := ShowNumberMax
	good := []EpisodeQuery{
		{SeriesID: id, Season: &season, StartItemID: id, AdjacentTo: id, Offset: BrowseOffsetMax, Limit: BrowseLimitMax, WithOverview: true},
		{SeasonID: id, Limit: 1},
	}
	for _, q := range good {
		if !ValidEpisodeQuery(q) {
			t.Fatalf("valid query refused: %+v", q)
		}
	}
	negative, above := -1, ShowNumberMax+1
	for name, change := range map[string]func(*EpisodeQuery){
		"neither series nor season": func(q *EpisodeQuery) { q.SeriesID = "" },
		"series and season":         func(q *EpisodeQuery) { q.SeasonID = id },
		"series malformed":          func(q *EpisodeQuery) { q.SeriesID = strings.ToUpper(id) },
		"season number with season": func(q *EpisodeQuery) { q.SeriesID, q.SeasonID = "", id },
		"negative season number":    func(q *EpisodeQuery) { q.Season = &negative },
		"season number too large":   func(q *EpisodeQuery) { q.Season = &above },
		"start malformed":           func(q *EpisodeQuery) { q.StartItemID = "x' OR true" },
		"adjacent malformed":        func(q *EpisodeQuery) { q.AdjacentTo = id + "0" },
		"negative offset":           func(q *EpisodeQuery) { q.Offset = -1 },
		"offset too large":          func(q *EpisodeQuery) { q.Offset = BrowseOffsetMax + 1 },
		"zero limit":                func(q *EpisodeQuery) { q.Limit = 0 },
		"limit too large":           func(q *EpisodeQuery) { q.Limit = BrowseLimitMax + 1 },
	} {
		q := good[0]
		change(&q)
		if ValidEpisodeQuery(q) {
			t.Errorf("%s accepted", name)
		}
	}
	malformed := EpisodeQuery{SeasonID: "not-an-id", Limit: 1}
	if ValidEpisodeQuery(malformed) {
		t.Error("malformed season accepted")
	}
}

func TestValidNextUpQuery(t *testing.T) {
	const id = "12345678-1234-4234-8234-123456789abc"
	good := NextUpQuery{SeriesID: id, LibraryID: id, Since: time.Unix(1, 0), Resumable: true, Offset: BrowseOffsetMax, Limit: BrowseLimitMax}
	if !ValidNextUpQuery(good) || !ValidNextUpQuery(NextUpQuery{Limit: 1}) {
		t.Fatal("valid query refused")
	}
	for name, change := range map[string]func(*NextUpQuery){
		"series malformed":  func(q *NextUpQuery) { q.SeriesID = strings.ToUpper(id) },
		"library malformed": func(q *NextUpQuery) { q.LibraryID = "x" },
		"negative offset":   func(q *NextUpQuery) { q.Offset = -1 },
		"offset too large":  func(q *NextUpQuery) { q.Offset = BrowseOffsetMax + 1 },
		"zero limit":        func(q *NextUpQuery) { q.Limit = 0 },
		"limit too large":   func(q *NextUpQuery) { q.Limit = BrowseLimitMax + 1 },
	} {
		q := good
		change(&q)
		if ValidNextUpQuery(q) {
			t.Errorf("%s accepted", name)
		}
	}
}
