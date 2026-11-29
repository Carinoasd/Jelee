package compat

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/adapter/media"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/go-chi/chi/v5"
)

// Catalog is the server's own catalog service. The library module only
// adapts its results: every read is evaluated for one user and applies the
// library grants in storage, so the layer has no authorization of its own
// beyond deciding which user a request reads as.
type Catalog interface {
	LibraryViews(ctx context.Context, userID string) ([]domain.LibraryView, error)
	Browse(ctx context.Context, userID string, query domain.BrowseQuery) (domain.BrowsePage, error)
	BrowseItem(ctx context.Context, userID, id string) (domain.BrowseItem, error)
	// Episodes and NextUp are the TV shows listings (shows.go).
	Episodes(ctx context.Context, userID string, query domain.EpisodeQuery) (domain.BrowsePage, error)
	NextUp(ctx context.Context, userID string, query domain.NextUpQuery) (domain.BrowsePage, error)
	PlaybackSources(ctx context.Context, actor domain.Actor, itemID string) ([]domain.PlaybackSource, error)
}

// LibraryOptions connects the library module to the server's catalog.
type LibraryOptions struct {
	Catalog Catalog
	// HiddenStatus answers a missing or invisible item: 404, or 403 when the
	// server is configured to (G48.3). Both cases always look the same.
	HiddenStatus int
	// DirectPlay reports whether the server delivers original resources
	// (direct delivery enabled). Nothing is ever converted.
	DirectPlay bool
	// ClientIP returns the client address as the server derived it.
	ClientIP func(*http.Request) string
	// Logger receives the default version choice of PlaybackInfo at debug
	// level (G20.2); nil discards it.
	Logger *slog.Logger
	// Images is the server's image pipeline. Nil leaves the image routes
	// unregistered and every item without image tags.
	Images Images
	// Delivery is the server's direct delivery handler. Nil leaves the
	// stream and subtitle routes unregistered and external subtitles
	// unlisted; set it only with direct delivery enabled.
	Delivery Delivery
	// Extracted serves embedded text subtitles and font attachments copied
	// unconverted out of Matroska sources (G15.5, G15.7). Nil keeps embedded
	// subtitles Embed-only and lists no attachments; set it only with
	// Delivery.
	Extracted media.ExtractedResolver
	// UTF8 makes UTF-8 copies of external text subtitles whose recorded
	// charset is another one (G15.4). Upstream clients expect UTF-8, so the
	// subtitle route delivers the copy and falls back to the original when
	// there is none. Nil delivers every original; set it only with Delivery.
	UTF8 media.UTF8Resolver
	// Playstate is the server's progress service. Nil leaves the report,
	// played and resume routes unregistered and every item unplayed.
	Playstate Playstate
	// Collections is the server's collection and playlist service. Nil
	// leaves the playlist routes unregistered, the BoxSet and Playlist types
	// matching nothing and no virtual folder in the user views.
	Collections Collections
}

// Delivery is the server's one direct delivery handler (media.Handler):
// authorization, revocation, concurrency and bandwidth limits, Range and
// HEAD all happen there. The layer never streams on its own.
type Delivery interface {
	ServeSource(w http.ResponseWriter, r *http.Request, sourceID string)
	ServeTrack(w http.ResponseWriter, r *http.Request, sourceID string, kind media.TrackKind, trackID string)
	ServeExtracted(w http.ResponseWriter, r *http.Request, resolver media.ExtractedResolver, sourceID string, kind media.ExtractedKind, index int)
	ServeUTF8Track(w http.ResponseWriter, r *http.Request, resolver media.UTF8Resolver, sourceID, trackID string, fallback bool)
	ServeSidecarOCR(w http.ResponseWriter, r *http.Request, resolver media.SidecarOCRResolver, sourceID, trackID string)
}

func (o *LibraryOptions) valid() bool {
	return o.Catalog != nil && o.ClientIP != nil && (o.HiddenStatus == http.StatusNotFound || o.HiddenStatus == http.StatusForbidden)
}

// Listing bounds. Upstream has no page bound; here a missing or larger
// Limit is clamped and TotalRecordCount tells clients to page.
const (
	itemsPageMax = domain.BrowseLimitMax
	// itemIDsMax bounds an Ids lookup.
	itemIDsMax = 100
)

// queryResult mirrors the upstream QueryResult.
type queryResult struct {
	Items            []baseItemDto `json:"Items"`
	TotalRecordCount int           `json:"TotalRecordCount"`
	StartIndex       int           `json:"StartIndex"`
}

// baseItemDto carries the members Jelee has a source for. Null-able members
// without one (image tags beyond the empty maps, people, genres, provider
// identifiers, series images, child counts of seasons, dates the catalog
// does not keep) are omitted, which is the same as null on the wire. ImageTags and
// BackdropImageTags list the item's image slots (see attachImages); they are
// null (omitted) when the request turns images off, as upstream.
type baseItemDto struct {
	Name         string            `json:"Name"`
	ServerID     string            `json:"ServerId"`
	ID           string            `json:"Id"`
	SortName     string            `json:"SortName,omitempty"`
	PremiereDate string            `json:"PremiereDate,omitempty"`
	MediaSources []mediaSourceInfo `json:"MediaSources,omitempty"`
	Overview     string            `json:"Overview,omitempty"`
	RunTimeTicks *int64            `json:"RunTimeTicks,omitempty"`
	// PartCount is the number of files of a multi-part default version
	// (G21.1); absent for a single file, as upstream. The later parts are
	// listed by /Videos/{itemId}/AdditionalParts.
	PartCount      int    `json:"PartCount,omitempty"`
	ProductionYear int    `json:"ProductionYear,omitempty"`
	IsFolder       bool   `json:"IsFolder"`
	ParentID       string `json:"ParentId,omitempty"`
	// Season and episode members, sent whatever Fields asks for, as
	// upstream: the season number of a season and the episode number of an
	// episode (IndexNumber, 0 for specials), the last episode of a
	// multi-episode file (IndexNumberEnd), the season number of an episode
	// (ParentIndexNumber), and the series and season, named only when the
	// reading user can see them.
	IndexNumber       *int         `json:"IndexNumber,omitempty"`
	IndexNumberEnd    *int         `json:"IndexNumberEnd,omitempty"`
	ParentIndexNumber *int         `json:"ParentIndexNumber,omitempty"`
	SeriesName        string       `json:"SeriesName,omitempty"`
	SeriesID          string       `json:"SeriesId,omitempty"`
	SeasonID          string       `json:"SeasonId,omitempty"`
	SeasonName        string       `json:"SeasonName,omitempty"`
	Type              string       `json:"Type"`
	UserData          userItemData `json:"UserData"`
	CollectionType    string       `json:"CollectionType,omitempty"`
	// PrimaryImageAspectRatio is width over height of the primary image,
	// sent when asked for in Fields and the size is known.
	PrimaryImageAspectRatio *float64          `json:"PrimaryImageAspectRatio,omitempty"`
	ImageTags               map[string]string `json:"ImageTags,omitzero"`
	BackdropImageTags       []string          `json:"BackdropImageTags,omitzero"`
	LocationType            string            `json:"LocationType"`
	MediaType               string            `json:"MediaType"`
	// ChildCount is the number of members of a collection, entries of a
	// playlist or grouped episodes of a latest additions series the reading
	// user can see; absent on every other item.
	ChildCount *int `json:"ChildCount,omitempty"`
	// Chapters are those of the first (best) media source; item detail only.
	Chapters []chapterInfo `json:"Chapters,omitempty"`
	// DateCreated is sent for collections and playlists, and for catalog
	// items asked for in Fields (DateCreated, always on the item detail)
	// when their date added is known.
	DateCreated string `json:"DateCreated,omitempty"`
	// PlaylistItemID names the playlist entry of an item listed as a
	// playlist's content; clients send it back to remove or move the entry.
	PlaylistItemID string `json:"PlaylistItemId,omitempty"`
}

// mediaSourceInfo describes one original resource for direct delivery only
// (G10.4). SupportsTranscoding is always false. SupportsDirectStream is
// false too: upstream clients use direct streaming to ask for a remuxed
// container, which this server never produces. Path, file names and every
// transcoding member but the SDK-required TranscodingSubProtocol
// (TranscodingUrl, TranscodingContainer, ...) are omitted; the struct
// deliberately has no field for them.
type mediaSourceInfo struct {
	Protocol  string `json:"Protocol"`
	ID        string `json:"Id"`
	Type      string `json:"Type"`
	Container string `json:"Container,omitempty"`
	Size      *int64 `json:"Size,omitempty"`
	Name      string `json:"Name"`
	IsRemote  bool   `json:"IsRemote"`
	// ETag is the calling session's delivery ticket for this source
	// (ticket.go, ADR 0015); clients echo it as the tag member of the
	// stream URL. Absent without tickets.
	ETag                  string        `json:"ETag,omitempty"`
	RunTimeTicks          *int64        `json:"RunTimeTicks,omitempty"`
	ReadAtNativeFramerate bool          `json:"ReadAtNativeFramerate"`
	IgnoreDts             bool          `json:"IgnoreDts"`
	IgnoreIndex           bool          `json:"IgnoreIndex"`
	GenPtsInput           bool          `json:"GenPtsInput"`
	SupportsTranscoding   bool          `json:"SupportsTranscoding"`
	SupportsDirectStream  bool          `json:"SupportsDirectStream"`
	SupportsDirectPlay    bool          `json:"SupportsDirectPlay"`
	IsInfiniteStream      bool          `json:"IsInfiniteStream"`
	RequiresOpening       bool          `json:"RequiresOpening"`
	RequiresClosing       bool          `json:"RequiresClosing"`
	RequiresLooping       bool          `json:"RequiresLooping"`
	SupportsProbing       bool          `json:"SupportsProbing"`
	MediaStreams          []mediaStream `json:"MediaStreams"`
	Bitrate               *int64        `json:"Bitrate,omitempty"`
	// TranscodingSubProtocol is required by the SDK; upstream defaults it to
	// http on every source. No TranscodingUrl ever accompanies it.
	TranscodingSubProtocol fixedSubProtocol `json:"TranscodingSubProtocol"`
	// DefaultAudioStreamIndex is the audio stream the user's track
	// preferences pick (G16.5), embedded or, with direct delivery, external;
	// else the default embedded one, else the first one.
	DefaultAudioStreamIndex *int `json:"DefaultAudioStreamIndex,omitempty"`
	// DefaultSubtitleStreamIndex is the subtitle stream the preferences
	// pick, embedded or external, and -1 for none; absent without
	// preference information.
	DefaultSubtitleStreamIndex *int `json:"DefaultSubtitleStreamIndex,omitempty"`
	HasSegments                bool `json:"HasSegments"`
	// MediaAttachments lists Matroska attachments known from the MediaInfo
	// supplement, with a DeliveryUrl for fonts when extraction is wired.
	MediaAttachments []mediaAttachment `json:"MediaAttachments,omitempty"`
	// Chapters lists the container chapters (G09.1); ImageTag is never sent.
	Chapters []chapterInfo `json:"Chapters,omitempty"`
}

// chapterInfo mirrors the upstream ChapterInfo without image paths or tags.
type chapterInfo struct {
	StartPositionTicks int64       `json:"StartPositionTicks"`
	Name               string      `json:"Name"`
	ImageDateModified  minimumDate `json:"ImageDateModified"`
}

// fixedSubProtocol always marshals as the upstream default sub protocol.
// Its zero value is the only value, so no construction path can send an
// empty string, which is no MediaStreamProtocol.
type fixedSubProtocol struct{}

func (fixedSubProtocol) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Quote(mediaStreamProtocolHTTP)), nil
}

// minimumDate is a required upstream date member without a Jelee source: it
// always marshals as DateTime.MinValue in the wire format.
type minimumDate struct{}

func (minimumDate) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Quote(time.Time{}.Format(wireTime))), nil
}

// chapterInfos converts playback chapters; a chapter without a title gets
// the numbered name upstream clients show ("Chapter 1").
func chapterInfos(source domain.PlaybackSource) []chapterInfo {
	var out []chapterInfo
	for _, c := range source.Chapters {
		start := c.StartMicros
		t := ticks(&start)
		if t == nil {
			continue
		}
		name := c.Title
		if name == "" {
			name = "Chapter " + strconv.Itoa(c.Index+1)
		}
		out = append(out, chapterInfo{StartPositionTicks: *t, Name: name})
	}
	return out
}

// mediaAttachment mirrors the upstream MediaAttachment. Index is the probe
// stream index of the attachment.
type mediaAttachment struct {
	Index       int    `json:"Index"`
	FileName    string `json:"FileName,omitempty"`
	MimeType    string `json:"MimeType,omitempty"`
	DeliveryURL string `json:"DeliveryUrl,omitempty"`
}

// mediaStream is one embedded stream of a probed source or, with direct
// delivery, one external subtitle or audio file. Upstream itself can only
// merge an external audio file through its encoder; here it is listed with
// a DeliveryUrl that serves the file as it is (see externalAudioURL), and a
// client that picks it plays and synchronizes it on its own.
type mediaStream struct {
	Codec string `json:"Codec,omitempty"`
	// DisplayTitle is the menu label clients show (see displayTitle).
	DisplayTitle  string `json:"DisplayTitle,omitempty"`
	Language      string `json:"Language,omitempty"`
	ChannelLayout string `json:"ChannelLayout,omitempty"`
	BitRate       *int64 `json:"BitRate,omitempty"`
	// BitDepth is the audio probe's bits per sample, or the video bit depth
	// the profile or HDR format implies (domain.VideoBitDepth).
	BitDepth   *int64 `json:"BitDepth,omitempty"`
	Channels   *int64 `json:"Channels,omitempty"`
	SampleRate *int64 `json:"SampleRate,omitempty"`
	IsDefault  bool   `json:"IsDefault"`
	IsForced   bool   `json:"IsForced"`
	// IsInterlaced is required by the SDK; the probe does not record field
	// order, so it is the upstream default.
	IsInterlaced bool   `json:"IsInterlaced"`
	Height       *int64 `json:"Height,omitempty"`
	Width        *int64 `json:"Width,omitempty"`
	Profile      string `json:"Profile,omitempty"`
	Type         string `json:"Type"`
	Index        int    `json:"Index"`
	IsExternal   bool   `json:"IsExternal"`
	// Video members the probe records: the codec level as the probe reports
	// it and the frame rates (avg_frame_rate, r_frame_rate). The probe does
	// not record interlacing, pixel format or display aspect ratio:
	// IsInterlaced is always false (the SDK requires the member), PixelFormat
	// and AspectRatio are never sent.
	Level            *int64   `json:"Level,omitempty"`
	AverageFrameRate *float64 `json:"AverageFrameRate,omitempty"`
	RealFrameRate    *float64 `json:"RealFrameRate,omitempty"`
	// Video range members (VideoRangeType is SDR-less: absent when the
	// probe named no HDR format) and the audio spatial format.
	VideoRange         string `json:"VideoRange,omitempty"`
	VideoRangeType     string `json:"VideoRangeType,omitempty"`
	DvProfile          *int64 `json:"DvProfile,omitempty"`
	DvLevel            *int64 `json:"DvLevel,omitempty"`
	AudioSpatialFormat string `json:"AudioSpatialFormat,omitempty"`
	// Subtitle members. IsHearingImpaired (the SDH flag) and
	// IsTextSubtitleStream (from the format) do not depend on delivery. The
	// SDK requires both and SupportsExternalStream on every stream, so the
	// three are always sent, false where they do not apply. DeliveryMethod,
	// DeliveryUrl and SupportsExternalStream need direct delivery:
	// DeliveryMethod is Embed for a track inside the original file and
	// External for a sidecar file, whose DeliveryUrl serves it as it is. An
	// external audio file has IsExternal, SupportsExternalStream and
	// DeliveryUrl but no DeliveryMethod, which upstream only defines for
	// subtitles.
	Title                  string `json:"Title,omitempty"`
	IsHearingImpaired      bool   `json:"IsHearingImpaired"`
	IsTextSubtitleStream   bool   `json:"IsTextSubtitleStream"`
	SupportsExternalStream bool   `json:"SupportsExternalStream"`
	DeliveryMethod         string `json:"DeliveryMethod,omitempty"`
	DeliveryURL            string `json:"DeliveryUrl,omitempty"`
	// commentary marks a commentary audio track for DisplayTitle only;
	// upstream has no member for it.
	commentary bool
}

func (rt *router) libraryRoutes() {
	rt.handle(http.MethodGet, "/UserViews", true, rt.bounded(rt.userViews))
	rt.handle(http.MethodGet, "/Users/{id}/Views", true, rt.bounded(rt.userViews))
	rt.handle(http.MethodGet, "/Items", true, rt.bounded(rt.items))
	rt.handle(http.MethodGet, "/Users/{id}/Items", true, rt.bounded(rt.items))
	rt.handle(http.MethodGet, "/Items/{itemId}", true, rt.bounded(rt.itemByID))
	rt.handle(http.MethodGet, "/Users/{id}/Items/{itemId}", true, rt.bounded(rt.itemByID))
}

// bounded applies the request timeout to reads, writes and the work itself.
func (rt *router) bounded(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		deadline := time.Now().Add(rt.opts.Timeout)
		controller := http.NewResponseController(w)
		_ = controller.SetReadDeadline(deadline)
		_ = controller.SetWriteDeadline(deadline)
		ctx, cancel := context.WithDeadline(r.Context(), deadline)
		defer cancel()
		h(w, r.WithContext(ctx))
	}
}

// browseQuery holds the query with lower-case keys: upstream binds query
// members case-insensitively. Unknown members are ignored like upstream.
type browseQuery map[string][]string

func readQuery(r *http.Request) browseQuery {
	q := browseQuery{}
	for key, values := range r.URL.Query() {
		lower := strings.ToLower(key)
		q[lower] = append(q[lower], values...)
	}
	return q
}

// get returns the first non-empty value; upstream treats an empty value as
// absent.
func (q browseQuery) get(name string) string {
	for _, v := range q[name] {
		if v != "" {
			return v
		}
	}
	return ""
}

// list splits every value on commas, dropping empty entries.
func (q browseQuery) list(name string) []string {
	var out []string
	for _, v := range q[name] {
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// errBadQuery is answered with the generic 400.
var errBadQuery = errors.New("compat: bad query")

func (q browseQuery) boolean(name string) (value, set bool, err error) {
	raw := q.get(name)
	if raw == "" {
		return false, false, nil
	}
	switch {
	case strings.EqualFold(raw, "true"):
		return true, true, nil
	case strings.EqualFold(raw, "false"):
		return false, true, nil
	}
	return false, false, errBadQuery
}

func (q browseQuery) integer(name string) (value int, set bool, err error) {
	raw := q.get(name)
	if raw == "" {
		return 0, false, nil
	}
	v, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || v < 0 {
		return 0, false, errBadQuery
	}
	return int(v), true, nil
}

// identifier reports whether s looks like an upstream enum name. A name the
// layer does not support is ignored; anything else is a malformed request.
func identifier(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// libraryUser decides which user a request reads as. The {id} path member
// or the userId query member must name the caller, unless the caller is an
// administrator; otherwise 403 before any catalog read. An absent or
// all-zero identifier means the caller, as upstream treats an empty one.
func (rt *router) libraryUser(w http.ResponseWriter, r *http.Request, q browseQuery) (access.Principal, string, bool) {
	raw := chi.URLParam(r, "id")
	if raw == "" {
		raw = q.get("userid")
	}
	return rt.readAs(w, r, raw)
}

// readAs applies the libraryUser rule to an identifier taken from the path,
// the query or a request body.
func (rt *router) readAs(w http.ResponseWriter, r *http.Request, raw string) (access.Principal, string, bool) {
	principal, ok := access.PrincipalFromContext(r.Context())
	if !ok || principal.Kind != access.ClientNative {
		writeError(w, http.StatusUnauthorized)
		return principal, "", false
	}
	if raw == "" || (len(raw) == 32 || len(raw) == 36) && isNilID(raw) {
		return principal, principal.UserID, true
	}
	id, err := ParseID(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return principal, "", false
	}
	if id != principal.UserID && !principal.Admin {
		writeError(w, http.StatusForbidden)
		return principal, "", false
	}
	return principal, id, true
}

func (rt *router) userViews(w http.ResponseWriter, r *http.Request) {
	q := readQuery(r)
	principal, userID, ok := rt.libraryUser(w, r, q)
	if !ok {
		return
	}
	views, err := rt.opts.Library.Catalog.LibraryViews(r.Context(), userID)
	if err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	result := queryResult{Items: make([]baseItemDto, 0, len(views)+2)}
	for _, view := range views {
		dto, err := rt.viewDto(view.ID, view.Name, view.ContentKinds)
		if err != nil {
			writeError(w, http.StatusInternalServerError)
			return
		}
		result.Items = append(result.Items, dto)
	}
	virtual, err := rt.virtualViewDtos(r, principal, userID)
	if err != nil {
		rt.writeContainerError(w, err)
		return
	}
	result.Items = append(result.Items, virtual...)
	result.TotalRecordCount = len(result.Items)
	writeJSON(w, result)
}

// itemsRequest is a parsed listing request.
type itemsRequest struct {
	parentID string
	// recursive is nil when the client did not choose.
	recursive *bool
	// kinds are the catalog kinds asked for; views reports whether library
	// folders may be listed. typed is true when IncludeItemTypes was given.
	kinds  []string
	views  bool
	typed  bool
	search string
	sort   []domain.BrowseSort
	// nameDescending orders library folders, which only sort by name.
	nameDescending bool
	listOptions
	ids []string
	// boxsets and playlists report whether the type filter admits
	// collections and playlists: named in IncludeItemTypes, or no
	// IncludeItemTypes, and not excluded.
	boxsets, playlists bool
	// favorite is the favourite filter (IsFavorite, Filters=IsFavorite):
	// nil keeps every item, true only the user's favourites, false the
	// others. nothing is set when the two disagree, which matches no item.
	favorite *bool
	nothing  bool
}

// containersOnly reports a listing whose type filter names collections or
// playlists and nothing else.
func (req itemsRequest) containersOnly() bool {
	return req.typed && len(req.kinds) == 0 && !req.views && (req.boxsets || req.playlists)
}

// listOptions are the paging, field and image members every listing reads.
type listOptions struct {
	offset int
	limit  int
	fields map[string]bool
	images imageOptions
}

// parseListOptions reads StartIndex (at most domain.BrowseOffsetMax), Limit
// (itemsPageMax when absent, larger values clamped), Fields and the image
// members.
func parseListOptions(q browseQuery) (listOptions, error) {
	opts := listOptions{fields: map[string]bool{}, limit: itemsPageMax}
	var err error
	if opts.offset, _, err = q.integer("startindex"); err != nil || opts.offset > domain.BrowseOffsetMax {
		return opts, errBadQuery
	}
	limit, set, err := q.integer("limit")
	if err != nil {
		return opts, err
	}
	if set {
		opts.limit = min(limit, itemsPageMax)
	}
	for _, field := range q.list("fields") {
		opts.fields[strings.ToLower(field)] = true
	}
	if opts.images, err = parseImageOptions(q); err != nil {
		return opts, err
	}
	return opts, nil
}

// optionalID reads an optional identifier member: empty when absent,
// errBadQuery when malformed (the all-zero identifier included, as for
// ParentId).
func optionalID(q browseQuery, name string) (string, error) {
	raw := q.get(name)
	if raw == "" {
		return "", nil
	}
	id, err := ParseID(raw)
	if err != nil {
		return "", errBadQuery
	}
	return id, nil
}

func parseItemsRequest(q browseQuery) (itemsRequest, error) {
	req := itemsRequest{listOptions: listOptions{fields: map[string]bool{}, limit: itemsPageMax}}
	if raw := q.get("parentid"); raw != "" {
		id, err := ParseID(raw)
		if err != nil {
			return req, errBadQuery
		}
		req.parentID = id
	}
	recursive, set, err := q.boolean("recursive")
	if err != nil {
		return req, err
	}
	if set {
		req.recursive = &recursive
	}
	include, includeViews, err := itemKinds(q.list("includeitemtypes"))
	if err != nil {
		return req, err
	}
	exclude, excludeViews, err := itemKinds(q.list("excludeitemtypes"))
	if err != nil {
		return req, err
	}
	req.typed = len(q.list("includeitemtypes")) > 0
	includeBoxSets, includePlaylists := containerTypes(q.list("includeitemtypes"))
	excludeBoxSets, excludePlaylists := containerTypes(q.list("excludeitemtypes"))
	if !req.typed {
		include, includeViews = []string{"Movie", "Series", "Season", "Episode", "HomeVideo"}, true
		includeBoxSets, includePlaylists = true, true
	}
	req.boxsets, req.playlists = includeBoxSets && !excludeBoxSets, includePlaylists && !excludePlaylists
	for _, kind := range include {
		if !slices.Contains(exclude, kind) {
			req.kinds = append(req.kinds, kind)
		}
	}
	slices.Sort(req.kinds)
	req.views = includeViews && !excludeViews
	if err = req.parseFavorite(q); err != nil {
		return req, err
	}
	req.search = q.get("searchterm")
	if utf8.RuneCountInString(req.search) > domain.BrowseSearchMax || !utf8.ValidString(req.search) || strings.ContainsRune(req.search, 0) {
		return req, errBadQuery
	}
	var orders []bool
	for _, order := range q.list("sortorder") {
		switch strings.ToLower(order) {
		case sortOrderAscending:
			orders = append(orders, false)
		case sortOrderDescending:
			orders = append(orders, true)
		default:
			return req, errBadQuery
		}
	}
	// Like upstream, a key without its own order takes the first order
	// given, else ascending.
	for i, name := range q.list("sortby") {
		if !identifier(name) {
			return req, errBadQuery
		}
		descending := len(orders) > 0 && orders[0]
		if i < len(orders) {
			descending = orders[i]
		}
		var key domain.BrowseSortKey
		switch strings.ToLower(name) {
		case sortBySortName, sortByIndexNumber, sortByParentIndexNumber:
			// Upstream's SortName of seasons and episodes is their number.
			key = domain.BrowseSortNumbered
		case sortByName:
			key = domain.BrowseSortName
		case sortByPremiereDate:
			key = domain.BrowseSortPremiereDate
		case sortByProductionYear:
			key = domain.BrowseSortProductionYear
		case sortByDateCreated:
			key = domain.BrowseSortDateAdded
		default:
			// Supported upstream but not here (Random, ...): ignored, the
			// remaining keys still apply.
			continue
		}
		if !slices.ContainsFunc(req.sort, func(s domain.BrowseSort) bool { return s.Key == key }) && len(req.sort) < domain.BrowseSortMax {
			req.sort = append(req.sort, domain.BrowseSort{Key: key, Descending: descending})
		}
	}
	if len(req.sort) > 0 && (req.sort[0].Key == domain.BrowseSortName || req.sort[0].Key == domain.BrowseSortNumbered) {
		req.nameDescending = req.sort[0].Descending
	}
	if req.listOptions, err = parseListOptions(q); err != nil {
		return req, err
	}
	if len(q.list("ids")) > itemIDsMax {
		return req, errBadQuery
	}
	for _, raw := range q.list("ids") {
		id, err := ParseID(raw)
		if err != nil {
			return req, errBadQuery
		}
		if !slices.Contains(req.ids, id) {
			req.ids = append(req.ids, id)
		}
	}
	return req, nil
}

// itemFilterFavorite and itemFilterFavoriteOrLikes are the upstream
// ItemFilter values that ask for favourites; Jelee keeps no likes, so both
// mean the user's favourites. The other filters are ignored, as before.
const (
	itemFilterFavorite        = "IsFavorite"
	itemFilterFavoriteOrLikes = "IsFavoriteOrLikes"
)

// parseFavorite reads the favourite filter of IsFavorite and Filters (G24.2).
// Library folders, collections and playlists are never favourites, so a
// request for favourites only lists catalog items.
func (req *itemsRequest) parseFavorite(q browseQuery) error {
	value, set, err := q.boolean("isfavorite")
	if err != nil {
		return err
	}
	if set {
		req.favorite = &value
	}
	for _, name := range q.list("filters") {
		if !strings.EqualFold(name, itemFilterFavorite) && !strings.EqualFold(name, itemFilterFavoriteOrLikes) {
			continue
		}
		if req.favorite != nil && !*req.favorite {
			req.nothing = true
		}
		yes := true
		req.favorite = &yes
	}
	if req.favorite != nil && *req.favorite || req.nothing {
		req.views, req.boxsets, req.playlists = false, false, false
	}
	return nil
}

// keepFavorite reports whether a catalog item whose favourite state is
// favorite passes the request's favourite filter.
func (req itemsRequest) keepFavorite(favorite bool) bool {
	return !req.nothing && (req.favorite == nil || *req.favorite == favorite)
}

// itemKinds maps upstream item types to catalog kinds. CollectionFolder
// names library folders. Well-formed types the catalog does not have (Audio,
// Folder, ...) match nothing; BoxSet and Playlist are read by
// containerTypes.
func itemKinds(names []string) (kinds []string, views bool, err error) {
	for _, name := range names {
		if !identifier(name) {
			return nil, false, errBadQuery
		}
		if strings.EqualFold(name, itemTypeCollectionFolder) {
			views = true
			continue
		}
		for kind, wire := range itemTypeByKind {
			if strings.EqualFold(name, wire) && !slices.Contains(kinds, kind) {
				kinds = append(kinds, kind)
			}
		}
	}
	slices.Sort(kinds)
	return kinds, views, nil
}

func (rt *router) items(w http.ResponseWriter, r *http.Request) {
	q := readQuery(r)
	principal, userID, ok := rt.libraryUser(w, r, q)
	if !ok {
		return
	}
	req, err := parseItemsRequest(q)
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	catalog := rt.opts.Library.Catalog
	ctx := r.Context()
	if len(req.ids) > 0 {
		rt.itemsByIDs(w, r, principal, userID, req)
		return
	}
	if rt.containerListing(w, r, principal, userID, req) {
		return
	}
	recursive := req.recursive != nil && *req.recursive
	if req.parentID != "" && req.recursive == nil && req.typed {
		// Upstream lists a library's contents recursively when types are
		// given and the client did not choose.
		parent, err := catalog.BrowseItem(ctx, userID, req.parentID)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			// Not a catalog item: perhaps a collection or a playlist.
			if !rt.containerChildren(w, r, principal, userID, req) {
				writeJSON(w, queryResult{Items: []baseItemDto{}, StartIndex: req.offset})
			}
			return
		case err != nil:
			rt.writeLibraryError(w, err)
			return
		}
		recursive = parent.Kind == domain.BrowseKindLibrary
	}
	if req.parentID == "" && !recursive {
		rt.itemsAtRoot(ctx, w, userID, req)
		return
	}
	result := queryResult{Items: []baseItemDto{}, StartIndex: req.offset}
	if len(req.kinds) == 0 {
		// Only library folders or unsupported types were asked for: the
		// catalog has no matching item.
		writeJSON(w, result)
		return
	}
	if req.nothing {
		writeJSON(w, result)
		return
	}
	query := domain.BrowseQuery{ParentID: req.parentID, SearchTerm: req.search, Sort: req.sort, Offset: req.offset, Limit: max(req.limit, 1), WithOverview: req.fields[fieldOverview], Favorite: req.favorite}
	if len(req.kinds) < len(itemTypeByKind) {
		query.Kinds = req.kinds
	}
	switch {
	case req.parentID == "":
		query.Scope = domain.BrowseAll
	case recursive:
		query.Scope = domain.BrowseParentRecursive
	default:
		query.Scope = domain.BrowseParent
	}
	page, err := catalog.Browse(ctx, userID, query)
	if err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	// The catalog answers an unknown parent with an empty page; the parent
	// may be a collection or a playlist instead.
	if page.Total == 0 && req.parentID != "" && rt.containerChildren(w, r, principal, userID, req) {
		return
	}
	result.TotalRecordCount = page.Total
	var ids []string
	if req.limit > 0 {
		for _, item := range page.Items {
			dto, err := rt.itemDto(item, req.fields)
			if err != nil {
				writeError(w, http.StatusInternalServerError)
				return
			}
			result.Items = append(result.Items, dto)
			ids = append(ids, item.ID)
		}
	}
	if err := rt.attachUserData(ctx, userID, result.Items, ids); err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	if err := rt.attachImages(ctx, userID, result.Items, ids, req.images, req.fields[fieldPrimaryImageAspectRatio]); err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	writeJSON(w, result)
}

// itemsAtRoot answers a non-recursive listing without a parent: upstream
// lists the children of the user's root folder, which are the library
// folders. They are filtered by type and search term and sorted by name.
func (rt *router) itemsAtRoot(ctx context.Context, w http.ResponseWriter, userID string, req itemsRequest) {
	result := queryResult{Items: []baseItemDto{}, StartIndex: req.offset}
	if !req.views {
		writeJSON(w, result)
		return
	}
	views, err := rt.opts.Library.Catalog.LibraryViews(ctx, userID)
	if err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	needle := strings.ToLower(req.search)
	matched := views[:0:0]
	for _, view := range views {
		if strings.Contains(strings.ToLower(view.Name), needle) {
			matched = append(matched, view)
		}
	}
	slices.SortStableFunc(matched, func(a, b domain.LibraryView) int {
		if req.nameDescending {
			a, b = b, a
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	result.TotalRecordCount = len(matched)
	for i := req.offset; i < len(matched) && i < req.offset+req.limit; i++ {
		dto, err := rt.viewDto(matched[i].ID, matched[i].Name, matched[i].ContentKinds)
		if err != nil {
			writeError(w, http.StatusInternalServerError)
			return
		}
		result.Items = append(result.Items, dto)
	}
	writeJSON(w, result)
}

// itemsByIDs answers an Ids listing: the visible ones in the order asked,
// filtered by type. Invisible and missing identifiers are both left out.
func (rt *router) itemsByIDs(w http.ResponseWriter, r *http.Request, principal access.Principal, userID string, req itemsRequest) {
	result := queryResult{Items: []baseItemDto{}, StartIndex: req.offset}
	// Each match is a catalog item or, when item is nil, a collection or
	// playlist.
	type match struct {
		item      *domain.BrowseItem
		container container
	}
	var found []match
	for _, id := range req.ids {
		item, err := rt.opts.Library.Catalog.BrowseItem(r.Context(), userID, id)
		if errors.Is(err, domain.ErrNotFound) {
			c, ok, err := rt.containerByID(r, principal, userID, id, req.boxsets, req.playlists)
			if err != nil {
				rt.writeContainerError(w, err)
				return
			}
			if ok {
				found = append(found, match{container: c})
			}
			continue
		}
		if err != nil {
			rt.writeLibraryError(w, err)
			return
		}
		if item.Kind == domain.BrowseKindLibrary && req.views || slices.Contains(req.kinds, item.Kind) {
			found = append(found, match{item: &item})
		}
	}
	if req.favorite != nil || req.nothing {
		var catalogIDs []string
		for _, m := range found {
			if m.item != nil && m.item.Kind != domain.BrowseKindLibrary {
				catalogIDs = append(catalogIDs, m.item.ID)
			}
		}
		favorites, err := rt.favoriteSet(r.Context(), userID, catalogIDs)
		if err != nil {
			rt.writeLibraryError(w, err)
			return
		}
		found = slices.DeleteFunc(found, func(m match) bool {
			catalogItem := m.item != nil && m.item.Kind != domain.BrowseKindLibrary
			return !req.keepFavorite(catalogItem && favorites[m.item.ID])
		})
	}
	result.TotalRecordCount = len(found)
	var ids []string
	var items []bool
	for i := req.offset; i < len(found) && i < req.offset+req.limit; i++ {
		var dto baseItemDto
		var err error
		if found[i].item != nil {
			dto, err = rt.browseDto(*found[i].item, req.fields)
			ids = append(ids, found[i].item.ID)
		} else {
			dto, err = rt.containerDto(found[i].container, req.fields, req.images)
			ids = append(ids, found[i].container.id)
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError)
			return
		}
		result.Items = append(result.Items, dto)
		items = append(items, found[i].item != nil)
	}
	if err := rt.decorate(r.Context(), userID, result.Items, ids, items, req.images, req.fields[fieldPrimaryImageAspectRatio]); err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	writeJSON(w, result)
}

// itemByID answers one item or library folder with every member it has,
// as upstream answers a single item with all fields. Playable items carry
// their direct delivery sources.
func (rt *router) itemByID(w http.ResponseWriter, r *http.Request) {
	q := readQuery(r)
	principal, userID, ok := rt.libraryUser(w, r, q)
	if !ok {
		return
	}
	id, err := ParseID(chi.URLParam(r, "itemId"))
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	catalog := rt.opts.Library.Catalog
	if view, ok := rt.virtualViewByID(principal, userID, id); ok {
		writeJSON(w, view)
		return
	}
	item, err := catalog.BrowseItem(r.Context(), userID, id)
	if errors.Is(err, domain.ErrNotFound) {
		// Not a catalog item: perhaps a collection or a playlist, which
		// is answered with every member it has, like an item.
		c, ok, err := rt.containerByID(r, principal, userID, id, true, true)
		switch {
		case err != nil:
			rt.writeContainerError(w, err)
		case !ok:
			writeError(w, rt.opts.Library.HiddenStatus)
		default:
			dto, err := rt.containerDto(c, map[string]bool{fieldOverview: true, fieldSortName: true, fieldParentID: true}, defaultImageOptions())
			if err != nil {
				writeError(w, http.StatusInternalServerError)
				return
			}
			writeJSON(w, dto)
		}
		return
	}
	if err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	all := map[string]bool{fieldOverview: true, fieldSortName: true, fieldParentID: true, fieldMediaSources: true, fieldPrimaryImageAspectRatio: true, fieldDateCreated: true}
	dto, err := rt.browseDto(item, all)
	if err != nil {
		writeError(w, http.StatusInternalServerError)
		return
	}
	if dto.MediaType == mediaTypeVideo {
		sources, err := catalog.PlaybackSources(r.Context(), rt.playbackActor(r, principal), item.ID)
		if err != nil {
			rt.writeLibraryError(w, err)
			return
		}
		dto.MediaSources = make([]mediaSourceInfo, 0, len(sources))
		for _, source := range sources {
			info, err := rt.mediaSource(dto.ID, source, item.Title, requestLocale(r))
			if err != nil {
				writeError(w, http.StatusInternalServerError)
				return
			}
			rt.ticketMediaSource(r.Context(), dto.ID, &info)
			dto.MediaSources = append(dto.MediaSources, info)
		}
		if len(sources) > 0 {
			// A multi-part default version runs for the combined duration
			// of its parts; playback progress uses the same timeline.
			dto.RunTimeTicks = ticks(sources[0].RuntimeMicros())
			if n := sources[0].PartCount(); n > 1 {
				dto.PartCount = n
			}
			// Chapters are those of the first part.
			dto.Chapters = chapterInfos(sources[0])
		}
	}
	single := []baseItemDto{dto}
	if err := rt.attachUserData(r.Context(), userID, single, []string{item.ID}); err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	if err := rt.attachImages(r.Context(), userID, single, []string{item.ID}, defaultImageOptions(), true); err != nil {
		rt.writeLibraryError(w, err)
		return
	}
	writeJSON(w, single[0])
}

// playbackActor is the caller's own session: sources are always looked up
// with it, also when an administrator reads as another user.
func (rt *router) playbackActor(r *http.Request, principal access.Principal) domain.Actor {
	return domain.Actor{UserID: principal.UserID, SessionID: principal.SessionID, IP: rt.opts.Library.ClientIP(r)}
}

func (rt *router) browseDto(item domain.BrowseItem, fields map[string]bool) (baseItemDto, error) {
	if item.Kind == domain.BrowseKindLibrary {
		return rt.viewDto(item.ID, item.Title, item.ContentKinds)
	}
	return rt.itemDto(item, fields)
}

// viewDto is a library folder. CollectionType is reported only when the
// library holds a single kind of content; a mixed or empty library has none.
func (rt *router) viewDto(libraryID, name string, contentKinds []string) (baseItemDto, error) {
	id, err := FormatID(libraryID)
	if err != nil {
		return baseItemDto{}, err
	}
	dto := rt.baseDto(id, name)
	dto.IsFolder = true
	dto.Type = itemTypeCollectionFolder
	dto.MediaType = mediaTypeUnknown
	switch {
	case slices.Equal(contentKinds, []string{"Movie"}):
		dto.CollectionType = collectionTypeMovies
	case len(contentKinds) > 0 && !slices.ContainsFunc(contentKinds, func(k string) bool { return k != "Series" && k != "Episode" }):
		dto.CollectionType = collectionTypeTvShows
	case slices.Equal(contentKinds, []string{"HomeVideo"}):
		dto.CollectionType = collectionTypeHomeVideos
	}
	return dto, nil
}

// itemDto maps one catalog item. Like upstream, Overview, SortName,
// ParentId and DateCreated are only sent when asked for in Fields; release
// date, year and the season and episode members always are.
func (rt *router) itemDto(item domain.BrowseItem, fields map[string]bool) (baseItemDto, error) {
	id, err := FormatID(item.ID)
	if err != nil {
		return baseItemDto{}, err
	}
	itemType, ok := itemTypeByKind[item.Kind]
	if !ok {
		return baseItemDto{}, ErrInvalidID
	}
	dto := rt.baseDto(id, item.Title)
	dto.Type = itemType
	dto.IsFolder = item.Kind == "Series" || item.Kind == "Season"
	dto.MediaType = mediaTypeUnknown
	if !dto.IsFolder {
		dto.MediaType = mediaTypeVideo
	}
	if date, err := time.Parse(time.DateOnly, item.PremiereDate); err == nil {
		dto.PremiereDate = date.Format(wireTime)
	}
	dto.ProductionYear = item.Year
	if fields[fieldOverview] {
		dto.Overview = item.Overview
	}
	if fields[fieldSortName] {
		dto.SortName = strings.ToLower(item.Title)
		if item.SortTitle != "" {
			dto.SortName = strings.ToLower(item.SortTitle)
		}
	}
	if fields[fieldParentID] && item.ParentID != "" {
		if dto.ParentID, err = FormatID(item.ParentID); err != nil {
			return baseItemDto{}, err
		}
	}
	if fields[fieldDateCreated] && !item.AddedAt.IsZero() {
		dto.DateCreated = item.AddedAt.UTC().Format(wireTime)
	}
	if item.Kind != "Season" && item.Kind != "Episode" {
		return dto, nil
	}
	dto.IndexNumber = item.Index
	if item.SeriesID != "" {
		if dto.SeriesID, err = FormatID(item.SeriesID); err != nil {
			return baseItemDto{}, err
		}
		dto.SeriesName = item.SeriesTitle
	}
	if item.Kind == "Episode" {
		dto.ParentIndexNumber = item.ParentIndex
		if item.Index != nil && item.IndexEnd != nil && *item.IndexEnd > *item.Index {
			dto.IndexNumberEnd = item.IndexEnd
		}
		if item.SeasonID != "" {
			if dto.SeasonID, err = FormatID(item.SeasonID); err != nil {
				return baseItemDto{}, err
			}
			dto.SeasonName = item.SeasonTitle
		}
	}
	return dto, nil
}

func (rt *router) baseDto(id, name string) baseItemDto {
	return baseItemDto{
		Name:              name,
		ServerID:          rt.opts.ServerID,
		ID:                id,
		UserData:          userItemData{Key: id, ItemID: id},
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		LocationType:      locationFileSystem,
	}
}

// mediaSource describes one source of the item with wire identifier itemID.
func (rt *router) mediaSource(itemID string, source domain.PlaybackSource, name, locale string) (mediaSourceInfo, error) {
	id, err := FormatID(source.ID)
	if err != nil {
		return mediaSourceInfo{}, err
	}
	delivery := rt.opts.Library.Delivery != nil
	info := mediaSourceInfo{
		Protocol:           mediaProtocolFile,
		ID:                 id,
		Type:               mediaSourceDefault,
		Container:          source.Container,
		Size:               source.SizeBytes,
		Name:               name,
		RunTimeTicks:       ticks(source.DurationMicros),
		SupportsDirectPlay: rt.opts.Library.DirectPlay,
		MediaStreams:       []mediaStream{},
		Bitrate:            kotlinInt(source.BitRate),
	}
	for _, v := range source.Video {
		stream := mediaStream{Codec: v.Codec, BitRate: kotlinInt(v.BitRate), IsDefault: v.Default, Height: v.Height, Width: v.Width, Profile: v.Profile, Type: mediaStreamVideo, Index: v.Index,
			DvProfile: v.DolbyVisionProfile, DvLevel: v.DolbyVisionLevel, Level: v.Level, BitDepth: domain.VideoBitDepth(v),
			AverageFrameRate: frameRate(v.AverageFrameRate), RealFrameRate: frameRate(v.RealFrameRate)}
		stream.VideoRange, stream.VideoRangeType = videoRange(v.HDR)
		info.MediaStreams = append(info.MediaStreams, stream)
	}
	for _, a := range source.Audio {
		info.MediaStreams = append(info.MediaStreams, mediaStream{Codec: a.Codec, Language: a.Language, BitRate: kotlinInt(a.BitRate), Channels: a.Channels, ChannelLayout: a.ChannelLayout,
			BitDepth: a.BitDepth, SampleRate: a.SampleRate, Title: a.Title, IsDefault: a.Default, IsForced: a.Forced, Profile: a.Profile, Type: mediaStreamAudio, Index: a.Index,
			AudioSpatialFormat: spatialFormat(a.Features), commentary: a.Commentary})
	}
	info.DefaultAudioStreamIndex = defaultAudioIndex(source, delivery)
	extracted := delivery && rt.extractionAvailable()
	for _, s := range source.Subtitles {
		stream := mediaStream{Codec: s.Format, Language: s.Language, Title: s.Title, IsDefault: s.Default, IsForced: s.Forced, IsHearingImpaired: s.SDH, Type: mediaStreamSubtitle, Index: s.Index,
			IsTextSubtitleStream: textSubtitleFormats[s.Format]}
		if delivery {
			stream.DeliveryMethod = subtitleDeliveryEmbed
			// An extractable embedded text track is delivered as the copy
			// the server keeps in its cache, byte for byte (G15.5).
			if extension, ok := domain.ExtractableSubtitleCodecs[s.Codec]; extracted && s.Extractable && ok {
				stream.DeliveryMethod = subtitleDeliveryExternal
				stream.SupportsExternalStream = true
				stream.DeliveryURL = subtitleURL(itemID, id, s.Index, extension)
			}
		}
		info.MediaStreams = append(info.MediaStreams, stream)
	}
	for _, a := range source.Attachments {
		if a.StreamIndex == nil {
			continue
		}
		attachment := mediaAttachment{Index: *a.StreamIndex, FileName: a.FileName}
		if a.Font {
			attachment.MimeType = media.ExtractedContentType(media.ExtractedAttachment, path.Ext(a.FileName))
			if extracted {
				attachment.DeliveryURL = attachmentURL(itemID, id, *a.StreamIndex)
			}
		}
		info.MediaAttachments = append(info.MediaAttachments, attachment)
	}
	info.DefaultSubtitleStreamIndex = defaultSubtitleIndex(source, delivery)
	info.Chapters = chapterInfos(source)
	if delivery {
		for _, sub := range externalSubtitles(source) {
			t := sub.track
			info.MediaStreams = append(info.MediaStreams, mediaStream{
				Codec: externalSubtitleCodec(t), Language: t.Language, Title: t.Title, IsDefault: t.Default, IsForced: t.Forced, IsHearingImpaired: t.SDH,
				Type: mediaStreamSubtitle, Index: sub.index, IsExternal: true, IsTextSubtitleStream: textSubtitleFormats[t.Codec],
				SupportsExternalStream: true, DeliveryMethod: subtitleDeliveryExternal,
				DeliveryURL: subtitleURL(itemID, id, sub.index, t.Format),
			})
		}
		for _, e := range domain.UpstreamExternalAudio(source) {
			info.MediaStreams = append(info.MediaStreams, externalAudioStream(itemID, id, e))
		}
	}
	setDisplayTitles(&info, locale)
	return info, nil
}

// externalSubtitleCodec names an external subtitle by the canonical format
// the own API reports (webvtt, ttml, sami, microdvd, vobsub, pgs), as
// embedded subtitles are, not by its file extension (vtt, dfxp, smi, sub,
// idx, sup). A ".sub" whose content kind is not known yet keeps the
// extension. The DeliveryUrl still ends in the original extension.
func externalSubtitleCodec(t domain.PlaybackExternalTrack) string {
	if t.Codec != "" {
		return t.Codec
	}
	return t.Format
}

// externalAudioStream describes an external audio file (G16.4): the codec
// and audio facts come from its on-demand probe when it is ready, else the
// codec is the file's format and the facts are absent.
func externalAudioStream(itemID, sourceID string, e domain.UpstreamExternal) mediaStream {
	t := e.Track
	stream := mediaStream{
		Codec: t.Codec, Language: t.Language, Title: t.Title, IsDefault: t.Default, IsForced: t.Forced, Profile: t.Profile, ChannelLayout: t.ChannelLayout,
		Type: mediaStreamAudio, Index: e.Index, IsExternal: true, SupportsExternalStream: true, commentary: t.Commentary,
		DeliveryURL: externalAudioURL(itemID, sourceID, e.Index, t.Format),
	}
	if stream.Codec == "" {
		stream.Codec = t.Format
	}
	positive := func(v int64) *int64 {
		if v <= 0 {
			return nil
		}
		return &v
	}
	stream.Channels, stream.SampleRate, stream.BitRate = positive(int64(t.Channels)), positive(int64(t.SampleRate)), kotlinInt(positive(t.BitRate))
	if t.Atmos {
		stream.AudioSpatialFormat = "DolbyAtmos"
	}
	return stream
}

// defaultAudioIndex maps the preferred audio to its stream index: an
// external audio file the preferences pick by its upstream number when
// direct delivery lists it, else the embedded stream domain.DefaultAudioTrack
// names (the preferred, the default, else the first one).
func defaultAudioIndex(source domain.PlaybackSource, delivery bool) *int {
	if tracks := source.DefaultTracks; delivery && tracks != nil && tracks.Audio != nil && tracks.Audio.Kind == domain.TrackExternal {
		for _, e := range domain.UpstreamExternalAudio(source) {
			if e.Track.ID == tracks.Audio.ID {
				index := e.Index
				return &index
			}
		}
	}
	if audio, ok := domain.DefaultAudioTrack(source); ok {
		index := audio.Index
		return &index
	}
	return nil
}

// defaultSubtitleIndex maps the preferred subtitle to its stream index: an
// embedded stream by its own index, an external file by its upstream
// number, which only exists with direct delivery. Without preference
// information the member stays absent and clients use the stream flags.
func defaultSubtitleIndex(source domain.PlaybackSource, delivery bool) *int {
	tracks := source.DefaultTracks
	if tracks == nil {
		return nil
	}
	none := -1
	sub := tracks.Subtitle
	switch {
	case sub == nil:
		return &none
	case sub.Kind == domain.TrackEmbedded && sub.Index != nil:
		index := *sub.Index
		return &index
	case sub.Kind == domain.TrackExternal && delivery:
		for _, external := range externalSubtitles(source) {
			if external.track.ID == sub.ID {
				index := external.index
				return &index
			}
		}
	}
	return &none
}

// ticks converts microseconds to the upstream 100-nanosecond ticks.
// videoRange maps the strongest HDR token to the upstream VideoRangeType;
// nothing is reported for a stream with no HDR format.
func videoRange(hdr []string) (string, string) {
	if len(hdr) == 0 {
		return "", ""
	}
	switch hdr[0] {
	case string(domain.VersionHDRDolbyVision):
		return "HDR", "DOVI"
	case string(domain.VersionHDR10Plus):
		return "HDR", "HDR10Plus"
	case string(domain.VersionHDRHLG):
		return "HDR", "HLG"
	}
	return "HDR", "HDR10"
}

func spatialFormat(features []string) string {
	switch {
	case slices.Contains(features, domain.AudioFeatureAtmos):
		return "DolbyAtmos"
	case slices.Contains(features, domain.AudioFeatureDTSX):
		return "DTSX"
	}
	return ""
}

// kotlinInt drops a number that does not fit the 32-bit integer upstream
// and the SDK use for bit rates: one such member makes the whole response
// undecodable, while an absent one is only unknown.
func kotlinInt(v *int64) *int64 {
	if v == nil || *v < math.MinInt32 || *v > math.MaxInt32 {
		return nil
	}
	return v
}

func ticks(micros *int64) *int64 {
	if micros == nil || *micros < 0 || *micros > 1<<62/10 {
		return nil
	}
	v := *micros * 10
	return &v
}

// writeLibraryError maps catalog errors to the layer's error forms. A
// missing and an invisible item get the same configured status.
func (rt *router) writeLibraryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, rt.opts.Library.HiddenStatus)
	case errors.Is(err, domain.ErrInvalid):
		writeError(w, http.StatusBadRequest)
	case errors.Is(err, domain.ErrDatabase), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		writeError(w, http.StatusServiceUnavailable)
	default:
		writeError(w, http.StatusInternalServerError)
	}
}
