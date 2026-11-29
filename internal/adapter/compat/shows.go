package compat

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/go-chi/chi/v5"
)

// TV shows and latest additions module (G24.2): the seasons and episodes of
// a series, the next episode to watch of each series and the latest
// additions. Like the library module it only adapts the catalog's Browse,
// BrowseItem, Episodes and NextUp reads, which bind every row (season,
// episode and the series and season they name) to the reading user in
// storage (G48.3), and every listing is decorated by attachUserData and
// attachImages like the others. Upstream answers a series or season it does
// not find with 404; here a visible item that is not a series lists
// nothing, and a hidden or missing one gets the hidden status like every
// other lookup.

const (
	// latestLimitDefault and latestLimitMax bound a latest additions
	// answer: upstream's default and the layer's ceiling.
	latestLimitDefault = 20
	latestLimitMax     = 100
	// latestReadFactor is how many items per wanted group are read before
	// grouping, as upstream reads limit times five.
	latestReadFactor = 5
)

// latestSort is upstream's latest order: date added, then sort name, then
// production year, all descending.
var latestSort = []domain.BrowseSort{
	{Key: domain.BrowseSortDateAdded, Descending: true},
	{Key: domain.BrowseSortNumbered, Descending: true},
	{Key: domain.BrowseSortProductionYear, Descending: true},
}

// latestKinds are the kinds a latest additions answer lists without
// IncludeItemTypes: the playable ones (upstream excludes folders).
var latestKinds = []string{"Episode", "HomeVideo", "Movie"}

func (rt *router) showsRoutes() {
	rt.handle(http.MethodGet, "/Shows/{seriesId}/Seasons", true, rt.bounded(rt.seasons))
	rt.handle(http.MethodGet, "/Shows/{seriesId}/Episodes", true, rt.bounded(rt.episodes))
	rt.handle(http.MethodGet, "/Shows/NextUp", true, rt.bounded(rt.nextUp))
	rt.handle(http.MethodGet, "/Items/Latest", true, rt.bounded(rt.latest))
	rt.handle(http.MethodGet, "/Users/{id}/Items/Latest", true, rt.bounded(rt.latest))
}

// seasons answers GET /Shows/{seriesId}/Seasons: the visible seasons of a
// visible series in season number order (specials first, unnumbered last),
// unpaged. isSpecialSeason keeps or drops season 0, adjacentTo keeps one
// season and its neighbours; Jelee keeps no missing seasons.
func (rt *router) seasons(w http.ResponseWriter, r *http.Request) {
	q := readQuery(r)
	_, userID, ok := rt.libraryUser(w, r, q)
	if !ok {
		return
	}
	seriesID, err := ParseID(chi.URLParam(r, "seriesId"))
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	opts, err := parseListOptions(q)
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	special, specialSet, err := q.boolean("isspecialseason")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	missing, _, err := q.boolean("ismissing")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	adjacent, err := optionalID(q, "adjacentto")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	catalog := rt.opts.Library.Catalog
	series, err := catalog.BrowseItem(r.Context(), userID, seriesID)
	if err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	result := queryResult{Items: []baseItemDto{}}
	if series.Kind != "Series" || missing {
		writeJSON(w, result)
		return
	}
	page, err := catalog.Browse(r.Context(), userID, domain.BrowseQuery{Scope: domain.BrowseParent, ParentID: series.ID, Kinds: []string{"Season"},
		Sort: []domain.BrowseSort{{Key: domain.BrowseSortNumbered}}, Limit: domain.BrowseLimitMax, WithOverview: opts.fields[fieldOverview]})
	if err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	// The page stays the catalog's: filter into a new slice.
	items := make([]domain.BrowseItem, 0, len(page.Items))
	for _, item := range page.Items {
		if !specialSet || (item.Index != nil && *item.Index == 0) == special {
			items = append(items, item)
		}
	}
	if !rt.writeItems(w, r, userID, &result, adjacentItems(items, adjacent), opts) {
		return
	}
	result.TotalRecordCount = len(result.Items)
	writeJSON(w, result)
}

// episodes answers GET /Shows/{seriesId}/Episodes: the visible episodes of
// a visible series, or of the season seasonId names (which wins over the
// season number season), in season and episode order. startItemId and
// adjacentTo apply before paging and the total counts after them. sortBy
// is not read: upstream only honours Random there, which the layer ignores
// everywhere.
func (rt *router) episodes(w http.ResponseWriter, r *http.Request) {
	q := readQuery(r)
	_, userID, ok := rt.libraryUser(w, r, q)
	if !ok {
		return
	}
	seriesID, err := ParseID(chi.URLParam(r, "seriesId"))
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	opts, err := parseListOptions(q)
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	season, seasonSet, err := q.integer("season")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	var ids [3]string
	for i, name := range []string{"seasonid", "startitemid", "adjacentto"} {
		if ids[i], err = optionalID(q, name); err != nil {
			writeError(w, http.StatusBadRequest)
			return
		}
	}
	seasonID, startID, adjacent := ids[0], ids[1], ids[2]
	missing, _, err := q.boolean("ismissing")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	query := domain.EpisodeQuery{StartItemID: startID, AdjacentTo: adjacent, Offset: opts.offset, Limit: max(opts.limit, 1), WithOverview: opts.fields[fieldOverview]}
	result := queryResult{Items: []baseItemDto{}, StartIndex: opts.offset}
	catalog := rt.opts.Library.Catalog
	if seasonID != "" {
		// Like upstream, the season alone decides; it must be one.
		item, err := catalog.BrowseItem(r.Context(), userID, seasonID)
		if err != nil {
			rt.writeLibraryError(w, err)
			return
		}
		if item.Kind != "Season" {
			writeError(w, rt.opts.Library.HiddenStatus)
			return
		}
		query.SeasonID = item.ID
	} else {
		series, err := catalog.BrowseItem(r.Context(), userID, seriesID)
		if err != nil {
			rt.writeLibraryError(w, err)
			return
		}
		if series.Kind != "Series" || seasonSet && season > domain.ShowNumberMax {
			writeJSON(w, result)
			return
		}
		query.SeriesID = series.ID
		if seasonSet {
			query.Season = &season
		}
	}
	if missing {
		// Jelee keeps no missing episodes.
		writeJSON(w, result)
		return
	}
	page, err := catalog.Episodes(r.Context(), userID, query)
	if err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	result.TotalRecordCount = page.Total
	if opts.limit == 0 {
		writeJSON(w, result)
		return
	}
	if rt.writeItems(w, r, userID, &result, page.Items, opts) {
		writeJSON(w, result)
	}
}

// nextUpSwitches are next up members the layer accepts and ignores:
// rewatching is not offered, disableFirstEpisode is obsolete upstream and
// the total and user data are always sent.
var nextUpSwitches = []string{"enablerewatching", "disablefirstepisode", "enabletotalrecordcount", "enableuserdata"}

// nextUp answers GET /Shows/NextUp: the next episode to watch of each
// visible series, most recently watched first. parentId narrows to a
// library, a series or a season's series; a parent the reader cannot see
// or of another kind lists nothing. nextUpDateCutoff drops series last
// watched before it; enableResumable (default true) keeps next episodes
// with a resume point.
func (rt *router) nextUp(w http.ResponseWriter, r *http.Request) {
	q := readQuery(r)
	_, userID, ok := rt.libraryUser(w, r, q)
	if !ok {
		return
	}
	opts, err := parseListOptions(q)
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	seriesID, err := optionalID(q, "seriesid")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	parentID, err := optionalID(q, "parentid")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	resumable, set, err := q.boolean("enableresumable")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	since, err := parseDatePlayed(q.get("nextupdatecutoff"))
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	for _, name := range nextUpSwitches {
		if _, _, err := q.boolean(name); err != nil {
			writeError(w, http.StatusBadRequest)
			return
		}
	}
	query := domain.NextUpQuery{SeriesID: seriesID, Resumable: resumable || !set, Offset: opts.offset, Limit: max(opts.limit, 1), WithOverview: opts.fields[fieldOverview]}
	if since != nil {
		query.Since = *since
	}
	result := queryResult{Items: []baseItemDto{}, StartIndex: opts.offset}
	if parentID != "" {
		listed, err := rt.nextUpParent(r.Context(), userID, parentID, &query)
		if err != nil {
			rt.writeLibraryError(w, err)
			return
		}
		if !listed {
			writeJSON(w, result)
			return
		}
	}
	page, err := rt.opts.Library.Catalog.NextUp(r.Context(), userID, query)
	if err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	result.TotalRecordCount = page.Total
	if opts.limit == 0 {
		writeJSON(w, result)
		return
	}
	if rt.writeItems(w, r, userID, &result, page.Items, opts) {
		writeJSON(w, result)
	}
}

// nextUpParent narrows query to the parent: a library, a series, or the
// visible series of a season. It reports false when nothing can be listed:
// the parent is not visible (a listing does not tell missing apart), of
// another kind, or not the series query already names.
func (rt *router) nextUpParent(ctx context.Context, userID, parentID string, query *domain.NextUpQuery) (bool, error) {
	parent, err := rt.opts.Library.Catalog.BrowseItem(ctx, userID, parentID)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	series := ""
	switch parent.Kind {
	case domain.BrowseKindLibrary:
		query.LibraryID = parent.ID
		return true, nil
	case "Series":
		series = parent.ID
	case "Season":
		series = parent.SeriesID
	}
	if series == "" || query.SeriesID != "" && query.SeriesID != series {
		return false, nil
	}
	query.SeriesID = series
	return true, nil
}

// latest answers GET /Items/Latest and the legacy
// /Users/{userId}/Items/Latest with a JSON array, not a QueryResult: the
// newest unplayed playable items (upstream with HidePlayedInLatest, which
// the layer's user configuration reports; isPlayed overrides it), newest
// first. With groupItems (the default) the episodes of one visible series
// form one entry, the series with ChildCount when it holds more than one.
// parentId may name a library, a series or a season; anything else, or a
// parent the reader cannot see, answers an empty array.
func (rt *router) latest(w http.ResponseWriter, r *http.Request) {
	q := readQuery(r)
	_, userID, ok := rt.libraryUser(w, r, q)
	if !ok {
		return
	}
	parentID, err := optionalID(q, "parentid")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	kinds, _, err := itemKinds(q.list("includeitemtypes"))
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	if len(q.list("includeitemtypes")) == 0 {
		kinds = latestKinds
	}
	played, _, err := q.boolean("isplayed")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	limit, set, err := q.integer("limit")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	if !set {
		limit = latestLimitDefault
	}
	limit = min(limit, latestLimitMax)
	group, set, err := q.boolean("groupitems")
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	group = group || !set
	fields := map[string]bool{}
	for _, field := range q.list("fields") {
		fields[strings.ToLower(field)] = true
	}
	images, err := parseImageOptions(q)
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	dtos := []baseItemDto{}
	if limit == 0 || len(kinds) == 0 {
		writeJSON(w, dtos)
		return
	}
	catalog := rt.opts.Library.Catalog
	query := domain.BrowseQuery{Scope: domain.BrowseAll, Kinds: kinds, Sort: latestSort, Limit: min(limit*latestReadFactor, domain.BrowseLimitMax),
		Played: &played, WithOverview: fields[fieldOverview]}
	if parentID != "" {
		parent, err := catalog.BrowseItem(r.Context(), userID, parentID)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			writeJSON(w, dtos)
			return
		case err != nil:
			rt.writeLibraryError(w, err)
			return
		}
		switch parent.Kind {
		case domain.BrowseKindLibrary, "Series", "Season":
			query.Scope, query.ParentID = domain.BrowseParentRecursive, parent.ID
		default:
			writeJSON(w, dtos)
			return
		}
	}
	page, err := catalog.Browse(r.Context(), userID, query)
	if err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	var ids []string
	for _, g := range latestGroups(page.Items, group, limit) {
		item, children := g.items[0], 0
		if g.seriesID != "" && len(g.items) > 1 {
			series, err := catalog.BrowseItem(r.Context(), userID, g.seriesID)
			switch {
			case err == nil && series.Kind == "Series":
				item, children = series, len(g.items)
			case err != nil && !errors.Is(err, domain.ErrNotFound):
				rt.writeLibraryError(w, err)
				return
			}
		}
		dto, err := rt.itemDto(item, fields)
		if err != nil {
			writeError(w, http.StatusInternalServerError)
			return
		}
		if children > 0 {
			dto.ChildCount = &children
		}
		dtos = append(dtos, dto)
		ids = append(ids, item.ID)
	}
	if err := rt.attachUserData(r.Context(), userID, dtos, ids); err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	if err := rt.attachImages(r.Context(), userID, dtos, ids, images, fields[fieldPrimaryImageAspectRatio]); err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	writeJSON(w, dtos)
}

// writeItems appends the DTOs of items to result with their user data and
// images. It answers the request itself and reports false on an error.
func (rt *router) writeItems(w http.ResponseWriter, r *http.Request, userID string, result *queryResult, items []domain.BrowseItem, opts listOptions) bool {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		dto, err := rt.itemDto(item, opts.fields)
		if err != nil {
			writeError(w, http.StatusInternalServerError)
			return false
		}
		result.Items = append(result.Items, dto)
		ids = append(ids, item.ID)
	}
	if err := rt.attachUserData(r.Context(), userID, result.Items, ids); err != nil {
		rt.writeLibraryError(w, err)
		return false
	}
	if err := rt.attachImages(r.Context(), userID, result.Items, ids, opts.images, opts.fields[fieldPrimaryImageAspectRatio]); err != nil {
		rt.writeLibraryError(w, err)
		return false
	}
	return true
}

// latestGroup is one entry of a latest additions answer (upstream
// UserViewManager.GetLatestItems): one item, or with grouping the newest
// episodes of one visible series.
type latestGroup struct {
	seriesID string
	items    []domain.BrowseItem
}

// latestGroups walks items newest first. With group, an episode whose
// series is visible joins the group of that series, which keeps the
// position of its newest episode. Like upstream it stops as soon as limit
// groups exist, so a later episode of a listed series is not counted.
func latestGroups(items []domain.BrowseItem, group bool, limit int) []latestGroup {
	var out []latestGroup
	bySeries := map[string]int{}
	for _, item := range items {
		if len(out) >= limit {
			break
		}
		if group && item.Kind == "Episode" && item.SeriesID != "" {
			if i, ok := bySeries[item.SeriesID]; ok {
				out[i].items = append(out[i].items, item)
				continue
			}
			bySeries[item.SeriesID] = len(out)
			out = append(out, latestGroup{seriesID: item.SeriesID, items: []domain.BrowseItem{item}})
			continue
		}
		out = append(out, latestGroup{items: []domain.BrowseItem{item}})
	}
	return out
}

// adjacentItems keeps the item with ID id and its neighbours, every item
// when id is empty or not listed (upstream FilterForAdjacency keeps only
// the first item then; the layer keeps the listing, like ListEpisodes).
func adjacentItems(items []domain.BrowseItem, id string) []domain.BrowseItem {
	i := slices.IndexFunc(items, func(item domain.BrowseItem) bool { return item.ID == id })
	if id == "" || i < 0 {
		return items
	}
	return items[max(i-1, 0):min(i+2, len(items))]
}
