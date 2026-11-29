package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/jackc/pgx/v5"
)

// browsePrincipalSQL resolves the live user once per statement. A disabled
// or deleted user (or an unknown ID) yields no row, so every join on it is
// empty.
const browsePrincipalSQL = `WITH principal AS MATERIALIZED (
 SELECT ` + visibilityUserColumns + ` FROM users WHERE id=@user::uuid AND NOT disabled AND deleted_at IS NULL
)`

// browseMetadataSQL joins the display metadata of an item i: the sort
// title, overview and release date fields and the release year fact.
const browseMetadataSQL = ` LEFT JOIN item_parent_links p ON p.item_id=i.id
 LEFT JOIN item_metadata_fields fs ON fs.item_id=i.id AND fs.field='sortTitle'
 LEFT JOIN item_metadata_fields fo ON fo.item_id=i.id AND fo.field='overview'
 LEFT JOIN item_metadata_fields fd ON fd.item_id=i.id AND fd.field='date'
 LEFT JOIN item_metadata_facts fy ON fy.item_id=i.id AND fy.field='year'`

// browseYearSQL is the release year: the year fact, else the year of the
// release date.
const browseYearSQL = `CASE WHEN jsonb_typeof(fy.value)='number' THEN (fy.value::text)::int WHEN fd.value ~ '^[0-9]{4}-' THEN left(fd.value,4)::int END`

// libraryKindsSQL lists which top-level kinds the library in column holds
// among the items the principal u can see. Each probe stops at the first
// matching visible item.
func libraryKindsSQL(rq, column string) string {
	return `ARRAY(SELECT k FROM unnest(ARRAY['Movie','Series','Episode','HomeVideo']) WITH ORDINALITY AS t(k,n) WHERE EXISTS(SELECT 1 FROM items c WHERE c.library_id=` + column + ` AND c.kind=t.k AND ` + contentVisibleSQL(rq, "c.id") + `) ORDER BY t.n)`
}

func (s *Store) ListLibraryViews(ctx context.Context, userID string) ([]domain.LibraryView, error) {
	rows, err := s.Pool.Query(ctx, browsePrincipalSQL+`
SELECT l.id::text,l.name,`+libraryKindsSQL("@rq", "l.id")+` FROM principal u JOIN libraries l ON `+libraryVisibleSQL("@rq", "l.id")+`
ORDER BY lower(l.name) COLLATE "C",l.id LIMIT @limit`, pgx.NamedArgs{"user": userID, "limit": domain.BrowseViewsMax, "rq": requestScopeArg(ctx)})
	if err != nil {
		return nil, storageError(err)
	}
	defer rows.Close()
	views := make([]domain.LibraryView, 0)
	for rows.Next() {
		var view domain.LibraryView
		if err = rows.Scan(&view.ID, &view.Name, &view.ContentKinds); err != nil {
			return nil, storageError(err)
		}
		views = append(views, view)
	}
	if err = rows.Err(); err != nil {
		return nil, storageError(err)
	}
	return views, nil
}

// GetBrowseItem reads one visible item, with its numbering, visible series
// and season and date added (catalog_shows.go), or one visible library.
// The item and the season and series above it are checked for the
// principal together (the chain and visible CTEs), so the statement expands
// itemVisibleSQL once, as before it named them; the date added of a series
// or season checks its episodes with one walkedItemVisibleSQL (addedSQL).
func (s *Store) GetBrowseItem(ctx context.Context, userID, id string) (domain.BrowseItem, error) {
	var item domain.BrowseItem
	var show browseShow
	var added *time.Time
	targets := append([]any{&item.ID, &item.LibraryID, &item.ParentID, &item.Kind, &item.Title, &item.SortTitle, &item.Overview, &item.PremiereDate, &item.Year, &item.ContentKinds},
		show.targets()...)
	err := s.Pool.QueryRow(ctx, browsePrincipalSQL+`, chain AS (
 SELECT c.id,cp.parent_id,cg.parent_id AS grandparent FROM items c
 LEFT JOIN item_parent_links cp ON cp.item_id=c.id
 LEFT JOIN item_parent_links cg ON cp.parent_kind='Season' AND cg.item_id=cp.parent_id
 WHERE c.id=@id::uuid
), visible AS (
 SELECT v.id,v.kind,v.title FROM chain ch CROSS JOIN principal u JOIN items v ON v.id IN (ch.id,ch.parent_id,ch.grandparent)
 WHERE `+itemVisibleSQL("@rq", "v.library_id", "v.id")+`
)
SELECT i.id::text,i.library_id::text,COALESCE(p.parent_id,i.library_id)::text,i.kind,i.title,COALESCE(fs.value,''),COALESCE(fo.value,''),COALESCE(NULLIF(fd.value,''),''),COALESCE(`+browseYearSQL+`,0),'{}'::text[],
 `+browseShowColumns+`,`+addedSQL("@rq", "i.id", "i.kind")+`
 FROM visible vi CROSS JOIN principal u JOIN items i ON i.id=vi.id`+browseMetadataSQL+browseShowJoinsSQL("i.id", "i.kind", "p.parent_id", "p.parent_kind", "visible")+`
 WHERE vi.id=@id::uuid
UNION ALL
SELECT l.id::text,l.id::text,'',@library,l.name,'','','',0,`+libraryKindsSQL("@rq", "l.id")+`,
 NULL::int,NULL::int,NULL::int,NULL::int,NULL::text,NULL::text,NULL::text,NULL::text,NULL::timestamptz
 FROM principal u JOIN libraries l ON l.id=@id::uuid WHERE `+libraryVisibleSQL("@rq", "l.id")+`
LIMIT 1`, pgx.NamedArgs{"user": userID, "id": id, "library": domain.BrowseKindLibrary, "rq": requestScopeArg(ctx)}).Scan(append(targets, &added)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.BrowseItem{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.BrowseItem{}, storageError(err)
	}
	if item.Kind == domain.BrowseKindLibrary {
		item.ParentID = ""
		return item, nil
	}
	show.apply(&item)
	if added != nil {
		item.AddedAt = added.UTC()
	}
	return item, nil
}

// Browse scopes, chosen after the parent was resolved. Children share their
// parent's library (enforced by item_parent_links), and the library grant is
// still checked on every returned row. browseScopeIDs lists known items
// (BrowseQuery.IDs, BrowseAll only) by primary key.
const (
	browseScopeAll         = `true`
	browseScopeIDs         = `i.id=ANY(@ids::uuid[])`
	browseScopeLibraryTop  = `i.library_id=@parent::uuid AND NOT EXISTS(SELECT 1 FROM item_parent_links l WHERE l.item_id=i.id)`
	browseScopeLibraryAll  = `i.library_id=@parent::uuid`
	browseScopeChildren    = `i.id IN (SELECT l.item_id FROM item_parent_links l WHERE l.parent_id=@parent::uuid)`
	browseScopeDescendants = `i.id IN (SELECT l.item_id FROM item_parent_links l WHERE l.parent_id=@parent::uuid
  UNION SELECT l2.item_id FROM item_parent_links l1 JOIN item_parent_links l2 ON l2.parent_id=l1.item_id WHERE l1.parent_id=@parent::uuid)`
)

// browseNameSortSQL is the name order: the sort title, else the title,
// case-insensitively.
const browseNameSortSQL = `lower(COALESCE(NULLIF(sort_title,''),title)) COLLATE "C"`

// browseSortSQL maps the supported sort keys to expressions over the
// described rows, each taking the key's direction. Only these fixed
// fragments reach the statement text. The numbered order puts the items
// without a season or episode number (and every other kind) after the
// numbered ones and orders them by name.
var browseSortSQL = map[domain.BrowseSortKey][]string{
	domain.BrowseSortName:           {browseNameSortSQL},
	domain.BrowseSortPremiereDate:   {`premiere`},
	domain.BrowseSortProductionYear: {`production_year`},
	domain.BrowseSortNumbered:       {`COALESCE(number_season,2147483647)`, `COALESCE(number_episode,2147483647)`, browseNameSortSQL},
	domain.BrowseSortDateAdded:      {`added`},
}

// browseOrderSQL is the ORDER BY list of sorts; the ID breaks every tie.
// Without a sort the order is BrowseSortNumbered.
func browseOrderSQL(sorts []domain.BrowseSort) string {
	if len(sorts) == 0 {
		sorts = []domain.BrowseSort{{Key: domain.BrowseSortNumbered}}
	}
	var order strings.Builder
	for _, sort := range sorts {
		for _, expression := range browseSortSQL[sort.Key] {
			order.WriteString(expression)
			if sort.Descending {
				order.WriteString(" DESC NULLS LAST,")
			} else {
				order.WriteString(" ASC NULLS FIRST,")
			}
		}
	}
	order.WriteString("id")
	return order.String()
}

// txBeginner opens transactions: the store's pool, or one connection of it.
type txBeginner interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// readWithoutJIT runs read in a read-only transaction with JIT compilation
// switched off (SET LOCAL jit=off), and commits it. The browse listings
// bind every row to the principal with correlated subqueries, which push
// the estimated cost of the statement past the JIT thresholds of a default
// PostgreSQL while the statement itself runs in milliseconds: compiling it
// costs far more than running it (the JIT note in docs/access-control.md;
// 20,000 movies: latest additions 9.3 s with JIT, 0.2 s without, the name
// order 293 ms against 101 ms). The setting ends with the transaction.
// read returns storage errors (storageError) or domain errors as they are.
func readWithoutJIT[T any](ctx context.Context, db txBeginner, read func(pgx.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return zero, storageError(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL jit=off`); err != nil {
		return zero, storageError(err)
	}
	out, err := read(tx)
	if err != nil {
		return zero, err
	}
	if err = tx.Commit(ctx); err != nil {
		return zero, storageError(err)
	}
	return out, nil
}

// BrowseItems reads one page of a listing in one read-only transaction
// without JIT (readWithoutJIT).
func (s *Store) BrowseItems(ctx context.Context, userID string, q domain.BrowseQuery) (domain.BrowsePage, error) {
	if !domain.ValidBrowseQuery(q) {
		return domain.BrowsePage{}, domain.ErrInvalid
	}
	return readWithoutJIT(ctx, s.Pool, func(tx pgx.Tx) (domain.BrowsePage, error) { return browseItems(ctx, tx, userID, q) })
}

func browseItems(ctx context.Context, tx pgx.Tx, userID string, q domain.BrowseQuery) (domain.BrowsePage, error) {
	args := pgx.NamedArgs{"user": userID, "rq": requestScopeArg(ctx), "parent": q.ParentID, "library": q.LibraryID, "kinds": append([]string{}, q.Kinds...), "search": "",
		"overview": q.WithOverview, "limit": q.Limit, "offset": q.Offset, "favorite": filterArg(q.Favorite), "played": filterArg(q.Played)}
	if q.SearchTerm != "" {
		args["search"] = "%" + escapeLike(q.SearchTerm) + "%"
	}
	scope := browseScopeAll
	if len(q.IDs) > 0 {
		// ValidBrowseQuery allows IDs with BrowseAll only.
		scope, args["ids"] = browseScopeIDs, q.IDs
	}
	if q.Scope != domain.BrowseAll {
		var kind string
		err := tx.QueryRow(ctx, browsePrincipalSQL+`
SELECT 'library' FROM principal u JOIN libraries l ON l.id=@parent::uuid WHERE `+libraryVisibleSQL("@rq", "l.id")+`
UNION ALL
SELECT 'item' FROM principal u JOIN items i ON i.id=@parent::uuid WHERE `+itemVisibleSQL("@rq", "i.library_id", "i.id")+`
LIMIT 1`, args).Scan(&kind)
		if errors.Is(err, pgx.ErrNoRows) {
			// A missing and an invisible parent look the same: nothing.
			return domain.BrowsePage{Items: []domain.BrowseItem{}}, nil
		}
		if err != nil {
			return domain.BrowsePage{}, storageError(err)
		}
		recursive := q.Scope == domain.BrowseParentRecursive
		switch {
		case kind == "library" && recursive:
			scope = browseScopeLibraryAll
		case kind == "library":
			scope = browseScopeLibraryTop
		case recursive:
			scope = browseScopeDescendants
		default:
			scope = browseScopeChildren
		}
	}
	matched := browsePrincipalSQL + `, matched AS (
 SELECT i.id,i.library_id,i.title,i.kind FROM principal u JOIN items i ON ` + scope + `
 WHERE ` + itemVisibleSQL("@rq", "i.library_id", "i.id") + `
  AND (@library::text='' OR i.library_id=NULLIF(@library::text,'')::uuid)
  AND (cardinality(@kinds::text[])=0 OR i.kind=ANY(@kinds::text[]))
  AND (@search::text='' OR i.title ILIKE @search::text ESCAPE '\')
  AND (@favorite::text='' OR ` + favoriteSQL("i.id") + `=(@favorite::text='yes'))
  AND (@played::text='' OR COALESCE((SELECT d.played FROM user_item_data d WHERE d.user_id=u.id AND d.item_id=i.id),false)=(@played::text='yes'))
)`
	// Three stages: described names every column an order may use (the
	// planner drops the unreferenced numbering and date subqueries), page
	// orders, counts and cuts the page, and only its rows get the series,
	// season and date columns.
	query := matched + `, described AS (
 SELECT i.id,i.library_id,COALESCE(p.parent_id,i.library_id) AS parent,p.parent_id AS link_parent,p.parent_kind,i.kind,i.title,fs.value AS sort_title,
  CASE WHEN @overview::boolean THEN fo.value END AS overview,NULLIF(fd.value,'') AS premiere,` + browseYearSQL + ` AS production_year,
  CASE WHEN i.kind IN ('Season','Episode') THEN COALESCE(` + seasonNumberSQL("i.id") + `,CASE WHEN i.kind='Episode' AND p.parent_kind='Season' THEN ` + seasonNumberSQL("p.parent_id") + ` END) END AS number_season,
  CASE WHEN i.kind='Episode' THEN ` + episodeNumberSQL("i.id") + ` END AS number_episode,
  ` + addedSQL("@rq", "i.id", "i.kind") + ` AS added
 FROM matched i CROSS JOIN principal u` + browseMetadataSQL + `
), page AS MATERIALIZED (
 SELECT id,library_id,parent,link_parent,parent_kind,kind,title,sort_title,overview,premiere,production_year,
  count(*) OVER() AS total,row_number() OVER(ORDER BY ` + browseOrderSQL(q.Sort) + `) AS rn
 FROM described ORDER BY rn LIMIT @limit OFFSET @offset
)
SELECT i.id::text,i.library_id::text,i.parent::text,i.kind,i.title,COALESCE(i.sort_title,''),COALESCE(i.overview,''),COALESCE(i.premiere,''),COALESCE(i.production_year,0),i.total,
 ` + browseShowColumns + `,` + addedSQL("@rq", "i.id", "i.kind") + `
 FROM page i CROSS JOIN principal u` + browseShowJoinsSQL("i.id", "i.kind", "i.link_parent", "i.parent_kind", "") + `
 ORDER BY i.rn`
	return readBrowsePage(ctx, tx, query, matched+` SELECT count(*) FROM matched`, args, q.Offset, q.Limit)
}

// filterArg passes an optional filter as a statement parameter: "" for
// none, else "yes" or "no".
func filterArg(v *bool) string {
	switch {
	case v == nil:
		return ""
	case *v:
		return "yes"
	}
	return "no"
}

// escapeLike quotes the LIKE wildcards and the escape character itself so a
// search term only ever matches literally.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// GetItemDetails reads the display metadata of one visible item with the
// same principal, grant and metadata joins as GetBrowseItem. Only display
// values leave this statement: no NFO origins, provider origins, roots or
// paths.
func (s *Store) GetItemDetails(ctx context.Context, userID, id string) (domain.ItemDetailsRecord, error) {
	var r domain.ItemDetailsRecord
	var observation []byte
	item := &r.Item
	err := s.Pool.QueryRow(ctx, browsePrincipalSQL+`
SELECT i.id::text,i.library_id::text,COALESCE(p.parent_id,i.library_id)::text,i.kind,i.title,COALESCE(fs.value,''),COALESCE(fo.value,''),COALESCE(NULLIF(fd.value,''),''),COALESCE(`+browseYearSQL+`,0),
 COALESCE((SELECT f.value FROM item_metadata_fields f WHERE f.item_id=i.id AND f.field='originalTitle'),''),
 COALESCE((SELECT f.value FROM item_metadata_fields f WHERE f.item_id=i.id AND f.field='tagline'),''),
 (SELECT f.value FROM item_metadata_facts f WHERE f.item_id=i.id AND f.field='genres'),
 (SELECT f.value FROM item_metadata_facts f WHERE f.item_id=i.id AND f.field='uniqueIds'),
 (SELECT o.observation FROM item_nfo_observations o WHERE o.item_id=i.id),
 COALESCE((SELECT m.revision FROM item_metadata_state m WHERE m.item_id=i.id),1),
 ARRAY(SELECT f.field FROM item_metadata_fields f WHERE f.item_id=i.id AND f.source='nfo' AND f.value<>'' AND f.field=ANY(@public::text[])
  UNION SELECT f.field FROM item_metadata_facts f WHERE f.item_id=i.id AND f.source='nfo' AND f.value<>'null'::jsonb AND f.field=ANY(@public::text[])),
 `+favoriteSQL("i.id")+`
 FROM principal u JOIN items i ON i.id=@id::uuid`+browseMetadataSQL+`
 WHERE `+itemVisibleSQL("@rq", "i.library_id", "i.id"), pgx.NamedArgs{"user": userID, "id": id, "public": domain.ItemDetailsNFOFieldNames(), "rq": requestScopeArg(ctx)}).Scan(
		&item.ID, &item.LibraryID, &item.ParentID, &item.Kind, &item.Title, &item.SortTitle, &item.Overview, &item.PremiereDate, &item.Year,
		&r.OriginalTitle, &r.Tagline, &r.Genres, &r.UniqueIDs, &observation, &r.Revision, &r.NFOFields, &r.IsFavorite)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ItemDetailsRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.ItemDetailsRecord{}, storageError(err)
	}
	if len(observation) > 0 {
		var value domain.LastConfirmedNFOObservation
		// An undecodable observation is reported as unread by the domain
		// projection rather than failing the whole view.
		if json.Unmarshal(observation, &value) == nil {
			r.Observation = &value
		}
	}
	return r, nil
}
