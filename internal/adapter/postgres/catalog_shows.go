package postgres

import (
	"context"
	"time"

	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/jackc/pgx/v5"
)

var _ app.CatalogBrowseRepository = (*Store)(nil)

// TV shows reads of the browse model (G24.2): the numbering, series, season
// and date added of a browse row, the episodes of a series or season and
// the next episode to watch of each series. Every row is bound to the
// principal u with itemVisibleSQL in the same statement, a series and a
// season are named only when they are visible themselves, and the listings
// run without JIT (readWithoutJIT). The numbers follow the identification
// order of readItemIdentity (G21.2): a locked correction, else the NFO
// facts, else the file name; effectiveNumbersSQL and factNumberSQL are the
// fragments every reader shares. Aliases inside the fragments carry their
// own prefixes (sn_, bn_, bp, bl, ba, bs, ad_, se_), apart from the
// metadata joins (p, fs, fo, fd, fy) and the visibility predicates (vz_).

// seasonNumberSQL is the effective season number of the item in column
// item, as one scalar for an order or a filter.
func seasonNumberSQL(item string) string {
	return `COALESCE((SELECT sn_k.season FROM item_identity_corrections sn_k WHERE sn_k.item_id=` + item + `),` +
		factNumberSQL(item, "seasonNumber") + `,(SELECT sn_c.season FROM catalog_scan_items sn_c WHERE sn_c.item_id=` + item + `))`
}

// episodeNumberSQL is seasonNumberSQL for the episode number.
func episodeNumberSQL(item string) string {
	return `COALESCE((SELECT sn_k.episode FROM item_identity_corrections sn_k WHERE sn_k.item_id=` + item + `),` +
		factNumberSQL(item, "episodeNumber") + `,(SELECT sn_c.episode FROM catalog_scan_items sn_c WHERE sn_c.item_id=` + item + `))`
}

// browseShowJoinsSQL joins what browseShowColumns selects for the item in
// column id of kind kind, linked to link of kind linkKind: its own
// numbers, the season number of the season an episode is linked to, and
// the season and series above a season or episode, each only when the
// principal u can see it. visible names a relation (id, kind, title) of
// items already checked for the principal to read them from; empty checks
// them here with one expansion of itemVisibleSQL for both (the lateral
// ba). The predicate is long and PostgreSQL plans it at every execution,
// so a statement expands it as few times as it can.
func browseShowJoinsSQL(id, kind, link, linkKind, visible string) string {
	ancestors, check := "items", ` AND `+itemVisibleSQL("@rq", "ba.library_id", "ba.id")
	if visible != "" {
		ancestors, check = visible, ""
	}
	return ` LEFT JOIN LATERAL (SELECT ` + effectiveNumbersSQL(id, "bn_k", "bn_c") + ` FROM (SELECT 1) bn_x
  LEFT JOIN item_identity_corrections bn_k ON bn_k.item_id=` + id + `
  LEFT JOIN catalog_scan_items bn_c ON bn_c.item_id=` + id + `
  WHERE ` + kind + ` IN ('Season','Episode')) bn ON true
 LEFT JOIN LATERAL (SELECT ` + seasonNumberSQL(link) + ` AS season WHERE ` + kind + `='Episode' AND ` + linkKind + `='Season') bp ON true
 LEFT JOIN item_parent_links bl ON ` + kind + `='Episode' AND ` + linkKind + `='Season' AND bl.item_id=` + link + `
 LEFT JOIN LATERAL (SELECT max(ba.id::text) FILTER (WHERE ba.kind='Season') AS season_id,max(ba.title) FILTER (WHERE ba.kind='Season') AS season_title,
   max(ba.id::text) FILTER (WHERE ba.kind='Series') AS series_id,max(ba.title) FILTER (WHERE ba.kind='Series') AS series_title
  FROM ` + ancestors + ` ba WHERE ` + kind + ` IN ('Season','Episode') AND ba.id IN (` + link + `,bl.parent_id)
   AND (ba.kind='Series' OR ba.kind='Season' AND ` + kind + `='Episode')` + check + `) bs ON true`
}

// browseShowColumns are the columns browseShow scans.
const browseShowColumns = `bn.season,bn.episode,bn.episode_end,bp.season,bs.season_id,bs.season_title,bs.series_id,bs.series_title`

// browseShow holds browseShowColumns of one row.
type browseShow struct {
	season, episode, episodeEnd, linkSeason      *int
	seasonID, seasonTitle, seriesID, seriesTitle *string
}

func (s *browseShow) targets() []any {
	return []any{&s.season, &s.episode, &s.episodeEnd, &s.linkSeason, &s.seasonID, &s.seasonTitle, &s.seriesID, &s.seriesTitle}
}

// apply sets the numbering, season and series of a season or episode; any
// other kind has none.
func (s browseShow) apply(item *domain.BrowseItem) {
	switch item.Kind {
	case "Season":
		item.Index = s.season
	case "Episode":
		item.Index, item.ParentIndex = s.episode, s.season
		if item.ParentIndex == nil {
			item.ParentIndex = s.linkSeason
		}
		if s.episode != nil && s.episodeEnd != nil && *s.episodeEnd > *s.episode {
			item.IndexEnd = s.episodeEnd
		}
		if s.seasonID != nil && s.seasonTitle != nil {
			item.SeasonID, item.SeasonTitle = *s.seasonID, *s.seasonTitle
		}
	default:
		return
	}
	if s.seriesID != nil && s.seriesTitle != nil {
		item.SeriesID, item.SeriesTitle = *s.seriesID, *s.seriesTitle
	}
}

// addedSQL is when the item in column item of kind kind entered the
// catalog: its dateAdded fact (an NFO <dateadded> or an administrator's
// value; a value without a zone is UTC), else the earliest file stamp
// synchronisation recorded for its sources; for a series or season, for
// the sources of its episodes the principal u can see, so an episode
// hidden from the reader never dates or orders its series or season
// (G48.3). NULL when neither exists (an explicit import without NFO). The
// caller has checked the item itself for u, and item_parent_links keeps
// its episodes in its library, so they are checked with
// walkedItemVisibleSQL (the unified predicate without the library grant),
// expanded once for the children and grandchildren; rq names the request
// parameter. The fact is checked by valid_item_metadata_added_date, so the
// casts cannot fail. Each stamp is a scalar subquery on
// catalog_scan_sources_item_idx and item_parent_links_parent_idx.
func addedSQL(rq, item, kind string) string {
	stamp := func(from string) string {
		return `(SELECT to_timestamp(min(ad_s.modified_unix_nano)/1e9) FROM ` + from + `)`
	}
	episodes := `(SELECT ad_l.item_id,ad_l.library_id FROM item_parent_links ad_l WHERE ad_l.parent_id=` + item + `
   UNION ALL SELECT ad_l2.item_id,ad_l2.library_id FROM item_parent_links ad_l1 JOIN item_parent_links ad_l2 ON ad_l2.parent_id=ad_l1.item_id
    WHERE ad_l1.parent_id=` + item + ` AND ` + kind + `='Series') ad_e`
	return `COALESCE((SELECT CASE WHEN ad_f.value#>>'{}' LIKE '%T%' THEN (ad_f.value#>>'{}')::timestamptz ELSE (ad_f.value#>>'{}')::timestamp AT TIME ZONE 'UTC' END
   FROM item_metadata_facts ad_f WHERE ad_f.item_id=` + item + ` AND ad_f.field='dateAdded' AND jsonb_typeof(ad_f.value)='string'),
  CASE WHEN ` + kind + ` IN ('Series','Season') THEN ` +
		stamp(episodes+` JOIN catalog_scan_sources ad_s ON ad_s.item_id=ad_e.item_id WHERE `+walkedItemVisibleSQL(rq, "ad_e.library_id", "ad_e.item_id")) + `
  ELSE ` + stamp(`catalog_scan_sources ad_s WHERE ad_s.item_id=`+item) + ` END)`
}

// seriesEpisodesSQL selects the episodes of the series in column series:
// those linked to it directly (season_id NULL) and those linked to one of
// its seasons (season_id that season).
func seriesEpisodesSQL(series string) string {
	return `SELECT se_l.item_id,NULL::uuid AS season_id FROM item_parent_links se_l WHERE se_l.parent_id=` + series + ` AND se_l.item_kind='Episode'
  UNION ALL SELECT se_l2.item_id,se_l1.item_id FROM item_parent_links se_l1 JOIN item_parent_links se_l2 ON se_l2.parent_id=se_l1.item_id AND se_l2.item_kind='Episode'
   WHERE se_l1.parent_id=` + series + ` AND se_l1.item_kind='Season'`
}

// browseItemColumnsSQL are the nine item columns of a listing row of the
// item i with browseMetadataSQL joined.
const browseItemColumnsSQL = `i.id::text,i.library_id::text,COALESCE(p.parent_id,i.library_id)::text,i.kind,i.title,COALESCE(fs.value,''),
 CASE WHEN @overview::boolean THEN COALESCE(fo.value,'') ELSE '' END,COALESCE(NULLIF(fd.value,''),''),COALESCE(` + browseYearSQL + `,0)`

// scanBrowseRow reads one listing row: the nine item columns, the total,
// browseShowColumns and the date added.
func scanBrowseRow(row pgx.Row, item *domain.BrowseItem, total *int) error {
	var show browseShow
	var added *time.Time
	targets := append([]any{&item.ID, &item.LibraryID, &item.ParentID, &item.Kind, &item.Title, &item.SortTitle, &item.Overview, &item.PremiereDate, &item.Year, total},
		show.targets()...)
	if err := row.Scan(append(targets, &added)...); err != nil {
		return err
	}
	show.apply(item)
	if added != nil {
		item.AddedAt = added.UTC()
	}
	return nil
}

// readBrowsePage reads the listing rows of query. The window total is only
// seen with at least one row, so a page past the end runs count for it.
func readBrowsePage(ctx context.Context, tx pgx.Tx, query, count string, args pgx.NamedArgs, offset, limit int) (domain.BrowsePage, error) {
	rows, err := tx.Query(ctx, query, args)
	if err != nil {
		return domain.BrowsePage{}, storageError(err)
	}
	defer rows.Close()
	page := domain.BrowsePage{Items: make([]domain.BrowseItem, 0, min(limit, 64))}
	for rows.Next() {
		var item domain.BrowseItem
		if err = scanBrowseRow(rows, &item, &page.Total); err != nil {
			return domain.BrowsePage{}, storageError(err)
		}
		page.Items = append(page.Items, item)
	}
	if err = rows.Err(); err != nil {
		return domain.BrowsePage{}, storageError(err)
	}
	rows.Close()
	if len(page.Items) == 0 && offset > 0 {
		if err = tx.QueryRow(ctx, count, args).Scan(&page.Total); err != nil {
			return domain.BrowsePage{}, storageError(err)
		}
	}
	return page, nil
}

// listEpisodesSQL selects the windowed episodes of a series (@series) or a
// season (@season) in episode order. A season lists its linked episodes
// and the episodes linked to its series directly that carry its season
// number (upstream FilterEpisodesBySeason); @number keeps one season
// number. @start drops the episodes before it, all of them when it is not
// listed (upstream SkipWhile); @adjacent then keeps it and its neighbours,
// all of them when it is not listed. A series or season (tg, the one
// named) the principal cannot see, or an identifier of another kind, lists
// nothing.
var listEpisodesSQL = browsePrincipalSQL + `, scope AS (
 SELECT sr.id AS series_id,ss.id AS season_id,CASE WHEN ss.id IS NOT NULL THEN ` + seasonNumberSQL("ss.id") + ` END AS season_no
 FROM principal u
 JOIN items sr ON sr.kind='Series' AND sr.id=CASE WHEN @season::text='' THEN NULLIF(@series::text,'')::uuid
   ELSE (SELECT sl.parent_id FROM item_parent_links sl WHERE sl.item_id=NULLIF(@season::text,'')::uuid AND sl.item_kind='Season') END
 LEFT JOIN items ss ON ss.id=NULLIF(@season::text,'')::uuid AND ss.kind='Season'
 JOIN items tg ON tg.id=CASE WHEN @season::text='' THEN sr.id ELSE ss.id END
 WHERE ` + itemVisibleSQL("@rq", "tg.library_id", "tg.id") + `
), listed AS (
 SELECT e.id,e.title,x.season_id AS via_season
 FROM scope sc CROSS JOIN principal u
 CROSS JOIN LATERAL (` + seriesEpisodesSQL("sc.series_id") + `) x
 JOIN items e ON e.id=x.item_id
 WHERE ` + itemVisibleSQL("@rq", "e.library_id", "e.id") + `
), numbered AS (
 SELECT i.*,COALESCE(n.season,CASE WHEN i.via_season IS NOT NULL THEN ` + seasonNumberSQL("i.via_season") + ` END) AS season_no,n.episode AS episode_no,
  lower(COALESCE(NULLIF(ns.value,''),i.title)) AS name_key
 FROM listed i
 LEFT JOIN LATERAL (SELECT ` + effectiveNumbersSQL("i.id", "nk", "nc") + ` FROM (SELECT 1) n_x
  LEFT JOIN item_identity_corrections nk ON nk.item_id=i.id LEFT JOIN catalog_scan_items nc ON nc.item_id=i.id) n ON true
 LEFT JOIN item_metadata_fields ns ON ns.item_id=i.id AND ns.field='sortTitle'
), filtered AS (
 SELECT nb.* FROM numbered nb CROSS JOIN scope sc
 WHERE (sc.season_id IS NULL OR nb.via_season=sc.season_id OR nb.via_season IS NULL AND nb.season_no=sc.season_no)
  AND (@number::int IS NULL OR nb.season_no=@number::int)
), ordered AS (
 SELECT fl.*,row_number() OVER (ORDER BY COALESCE(fl.season_no,2147483647),COALESCE(fl.episode_no,2147483647),fl.name_key COLLATE "C",fl.id) AS rn FROM filtered fl
), started AS (
 SELECT o.* FROM ordered o WHERE @start::text='' OR o.rn>=(SELECT st.rn FROM ordered st WHERE st.id=NULLIF(@start::text,'')::uuid)
), windowed AS (
 SELECT w.* FROM started w WHERE @adjacent::text='' OR NOT EXISTS(SELECT 1 FROM started a WHERE a.id=NULLIF(@adjacent::text,'')::uuid)
  OR w.rn BETWEEN (SELECT a.rn FROM started a WHERE a.id=NULLIF(@adjacent::text,'')::uuid)-1 AND (SELECT a.rn FROM started a WHERE a.id=NULLIF(@adjacent::text,'')::uuid)+1
)`

// listShowRowsSQL selects the listing rows of the page g, one item each,
// in the page's order.
func listShowRowsSQL(order string) string {
	return `
SELECT ` + browseItemColumnsSQL + `,g.total,` + browseShowColumns + `,` + addedSQL("@rq", "i.id", "i.kind") + `
 FROM page g CROSS JOIN principal u JOIN items i ON i.id=g.id` + browseMetadataSQL + browseShowJoinsSQL("i.id", "i.kind", "p.parent_id", "p.parent_kind", "") + `
 ORDER BY ` + order
}

// ListEpisodes reads one page of the episodes of a series or season in one
// read-only transaction without JIT.
func (s *Store) ListEpisodes(ctx context.Context, userID string, q domain.EpisodeQuery) (domain.BrowsePage, error) {
	if ctx == nil || !domain.ValidID(userID) || !domain.ValidEpisodeQuery(q) {
		return domain.BrowsePage{}, domain.ErrInvalid
	}
	args := pgx.NamedArgs{"user": userID, "rq": requestScopeArg(ctx), "series": q.SeriesID, "season": q.SeasonID, "number": q.Season, "start": q.StartItemID,
		"adjacent": q.AdjacentTo, "overview": q.WithOverview, "limit": q.Limit, "offset": q.Offset}
	query := listEpisodesSQL + `, page AS MATERIALIZED (
 SELECT w.id,w.rn,count(*) OVER() AS total FROM windowed w ORDER BY w.rn LIMIT @limit OFFSET @offset
)` + listShowRowsSQL("g.rn")
	return readWithoutJIT(ctx, s.Pool, func(tx pgx.Tx) (domain.BrowsePage, error) {
		return readBrowsePage(ctx, tx, query, listEpisodesSQL+` SELECT count(*) FROM windowed`, args, q.Offset, q.Limit)
	})
}

// listNextUpSQL selects the next episode to watch of each candidate series
// (upstream TVSeriesManager.GetNextUp). The candidates are the visible
// series of the episodes the principal played or started, most recently
// watched first and at most @seriesMax, or the one series @series watched
// or not. Per series the last played episode is the played one with the
// highest season number and last episode number (a multi-episode file
// counts with its last episode); the next one is the first unplayed episode
// after it in season and episode order, the first unplayed one when none
// was played. Specials (season 0), unnumbered and invisible episodes take
// no part. Without @resumable a series whose next episode has a resume
// point is not listed.
var listNextUpSQL = browsePrincipalSQL + `, watched AS (
 SELECT CASE WHEN wp.parent_kind='Series' THEN wp.parent_id ELSE wl.parent_id END AS series_id,max(d.last_played_at) AS last_played
 FROM principal u
 JOIN user_item_data d ON d.user_id=u.id AND d.last_played_at IS NOT NULL
 JOIN items e ON e.id=d.item_id AND e.kind='Episode'
 JOIN item_parent_links wp ON wp.item_id=e.id
 LEFT JOIN item_parent_links wl ON wp.parent_kind='Season' AND wl.item_id=wp.parent_id
 WHERE @series::text='' AND ` + itemVisibleSQL("@rq", "e.library_id", "e.id") + ` AND (@since::timestamptz IS NULL OR d.last_played_at>=@since::timestamptz)
 GROUP BY 1
), candidates AS (
 SELECT s.id AS series_id,w.last_played
 FROM principal u
 JOIN (SELECT series_id,last_played FROM watched UNION ALL SELECT NULLIF(@series::text,'')::uuid,NULL::timestamptz WHERE @series::text<>'') w ON true
 JOIN items s ON s.id=w.series_id AND s.kind='Series'
 WHERE ` + itemVisibleSQL("@rq", "s.library_id", "s.id") + ` AND (@library::text='' OR s.library_id=NULLIF(@library::text,'')::uuid)
 ORDER BY w.last_played DESC NULLS LAST,s.id LIMIT @seriesMax
), episodes AS (
 SELECT c.series_id,c.last_played,e.id,e.title,COALESCE(n.season,CASE WHEN x.season_id IS NOT NULL THEN ` + seasonNumberSQL("x.season_id") + ` END) AS season_no,
  n.episode AS episode_no,COALESCE(n.episode_end,n.episode) AS episode_last,COALESCE(d.played,false) AS played,COALESCE(d.resume_ticks,0) AS resume_ticks
 FROM candidates c CROSS JOIN principal u
 CROSS JOIN LATERAL (` + seriesEpisodesSQL("c.series_id") + `) x
 JOIN items e ON e.id=x.item_id
 LEFT JOIN user_item_data d ON d.user_id=u.id AND d.item_id=e.id
 LEFT JOIN LATERAL (SELECT ` + effectiveNumbersSQL("e.id", "nk", "nc") + ` FROM (SELECT 1) n_x
  LEFT JOIN item_identity_corrections nk ON nk.item_id=e.id LEFT JOIN catalog_scan_items nc ON nc.item_id=e.id) n ON true
 WHERE ` + itemVisibleSQL("@rq", "e.library_id", "e.id") + `
), numbered AS (
 SELECT * FROM episodes WHERE season_no IS NOT NULL AND episode_no IS NOT NULL AND season_no<>0
), last_played AS (
 SELECT DISTINCT ON (series_id) series_id,season_no,episode_last FROM numbered WHERE played ORDER BY series_id,season_no DESC,episode_last DESC
), next_up AS (
 SELECT DISTINCT ON (nb.series_id) nb.* FROM numbered nb LEFT JOIN last_played lp ON lp.series_id=nb.series_id
 WHERE NOT nb.played AND (lp.series_id IS NULL OR nb.season_no>lp.season_no OR nb.season_no=lp.season_no AND nb.episode_no>lp.episode_last)
 ORDER BY nb.series_id,nb.season_no,nb.episode_no,lower(nb.title) COLLATE "C",nb.id
), listed AS (
 SELECT nu.id,nu.series_id,nu.last_played FROM next_up nu WHERE @resumable::boolean OR nu.resume_ticks=0
)`

// ListNextUp reads one page of next up episodes in one read-only
// transaction without JIT.
func (s *Store) ListNextUp(ctx context.Context, userID string, q domain.NextUpQuery) (domain.BrowsePage, error) {
	if ctx == nil || !domain.ValidID(userID) || !domain.ValidNextUpQuery(q) {
		return domain.BrowsePage{}, domain.ErrInvalid
	}
	var since *time.Time
	if !q.Since.IsZero() {
		since = &q.Since
	}
	args := pgx.NamedArgs{"user": userID, "rq": requestScopeArg(ctx), "series": q.SeriesID, "library": q.LibraryID, "since": since, "resumable": q.Resumable,
		"seriesMax": domain.NextUpSeriesMax, "overview": q.WithOverview, "limit": q.Limit, "offset": q.Offset}
	query := listNextUpSQL + `, page AS MATERIALIZED (
 SELECT ls.id,ls.series_id,ls.last_played,count(*) OVER() AS total FROM listed ls ORDER BY ls.last_played DESC NULLS LAST,ls.series_id LIMIT @limit OFFSET @offset
)` + listShowRowsSQL("g.last_played DESC NULLS LAST,g.series_id")
	return readWithoutJIT(ctx, s.Pool, func(tx pgx.Tx) (domain.BrowsePage, error) {
		return readBrowsePage(ctx, tx, query, listNextUpSQL+` SELECT count(*) FROM listed`, args, q.Offset, q.Limit)
	})
}
