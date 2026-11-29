package domain

import "time"

// TV shows listings (G24.2): the episodes of a series or season and the
// next episode to watch of each series. Like every browse read they are
// evaluated for one user in storage, so an invisible series, season or
// episode is indistinguishable from a missing one.

const (
	// NextUpSeriesMax bounds the series a next up listing considers: the
	// most recently watched ones.
	NextUpSeriesMax = 1000
	// ShowNumberMax is the largest season or episode number an
	// identification source holds: the NFO facts (corrections and file
	// names stop at ItemIdentityNumberMax).
	ShowNumberMax = 1_000_000
)

// EpisodeQuery lists the episodes of one series in episode order: season
// number, episode number, sort title, ID; episodes without numbers last.
type EpisodeQuery struct {
	// SeriesID names the series. SeasonID instead names one season: its
	// linked episodes and the episodes linked to its series directly that
	// carry its season number (upstream FilterEpisodesBySeason). Exactly one
	// is set.
	SeriesID, SeasonID string
	// Season, only with SeriesID, keeps the episodes with that season number.
	Season *int
	// StartItemID drops the episodes before it, every episode when it is not
	// listed; AdjacentTo then keeps it and its neighbours, every episode when
	// it is not listed (upstream GetEpisodes). Paging comes last; the total
	// counts the episodes after both.
	StartItemID, AdjacentTo string
	Offset, Limit           int
	// WithOverview asks for the overview text, which is otherwise empty.
	WithOverview bool
}

// NextUpQuery lists the next episode to watch of each series (upstream next
// up): the first unplayed episode after the last played one in season and
// episode order, specials (season 0) and unnumbered episodes aside; the
// first unplayed one when none was played. Most recently watched series
// first.
type NextUpQuery struct {
	// SeriesID lists that series only, watched or not; otherwise the series
	// with an episode the user played or started.
	SeriesID string
	// LibraryID keeps the series of one library.
	LibraryID string
	// Since drops series last watched before it; zero keeps every series.
	// It does not apply with SeriesID.
	Since time.Time
	// Resumable keeps a next episode with a resume point; without it such
	// a series is not listed (upstream enableResumable).
	Resumable     bool
	Offset, Limit int
	// WithOverview asks for the overview text, which is otherwise empty.
	WithOverview bool
}

// ValidEpisodeQuery checks an episode listing before it reaches storage.
func ValidEpisodeQuery(q EpisodeQuery) bool {
	if (q.SeriesID == "") == (q.SeasonID == "") || !optionalID(q.SeriesID) || !optionalID(q.SeasonID) {
		return false
	}
	if q.Season != nil && (q.SeriesID == "" || *q.Season < 0 || *q.Season > ShowNumberMax) {
		return false
	}
	return optionalID(q.StartItemID) && optionalID(q.AdjacentTo) && validBrowsePage(q.Offset, q.Limit)
}

// ValidNextUpQuery checks a next up listing before it reaches storage.
func ValidNextUpQuery(q NextUpQuery) bool {
	return optionalID(q.SeriesID) && optionalID(q.LibraryID) && validBrowsePage(q.Offset, q.Limit)
}

func optionalID(id string) bool { return id == "" || ValidID(id) }

// validBrowsePage checks the paging of a listing.
func validBrowsePage(offset, limit int) bool {
	return offset >= 0 && offset <= BrowseOffsetMax && limit >= 1 && limit <= BrowseLimitMax
}
