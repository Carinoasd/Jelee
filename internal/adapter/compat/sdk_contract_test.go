package compat

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

// sdkVersion is the Jellyfin Kotlin SDK release whose generated models
// (org.jellyfin.sdk:jellyfin-model, API 10.11.11) the table below follows.
// Its decoder (ApiSerializer) uses explicitNulls=false and
// coerceInputValues=true, so a member is required exactly when its Kotlin
// type is non-null and has no default value: a missing required member, or a
// null in it, makes the whole response undecodable (MissingFieldException).
// An unknown value of a required enum member has no default to fall back to
// and fails the same way. Kotlin Int is 32-bit; a larger number fails too.
const sdkVersion = "1.8.12"

// jsonKind is the JSON type a member must have.
type jsonKind string

const (
	kindBool   jsonKind = "bool"
	kindNumber jsonKind = "number"
	kindString jsonKind = "string"
	kindArray  jsonKind = "array"
	kindObject jsonKind = "object"
)

// sdkDTO describes one SDK model as far as the layer emits it.
type sdkDTO struct {
	// required lists every member without a default value, with its kind.
	required map[string]jsonKind
	// enums lists the values of required enum members (SerialName values).
	enums map[string][]string
	// int32s are the members of Kotlin type Int, required or not.
	int32s []string
	// uuids are the members of Kotlin type UUID, required or not.
	uuids []string
	// objects and lists name the model of nested members the walk follows.
	objects map[string]string
	lists   map[string]string
}

// sdkModels holds every SDK model the layer emits, keyed by the SDK name. A
// new DTO needs an entry here, and its wire type a row in
// TestSDKRequiredMembersAreUnconditional.
var sdkModels = map[string]sdkDTO{
	"PublicSystemInfo": {},
	"SystemInfo": {
		required: map[string]jsonKind{"HasPendingRestart": kindBool, "IsShuttingDown": kindBool, "SupportsLibraryMonitor": kindBool, "WebSocketPortNumber": kindNumber},
		int32s:   []string{"WebSocketPortNumber"},
	},
	"AuthenticationResult": {
		objects: map[string]string{"User": "UserDto", "SessionInfo": "SessionInfoDto"},
	},
	"UserDto": {
		required: map[string]jsonKind{"Id": kindString, "HasPassword": kindBool, "HasConfiguredPassword": kindBool, "HasConfiguredEasyPassword": kindBool},
		uuids:    []string{"Id"},
		objects:  map[string]string{"Configuration": "UserConfiguration", "Policy": "UserPolicy"},
	},
	"UserConfiguration": {
		required: map[string]jsonKind{"PlayDefaultAudioTrack": kindBool, "DisplayMissingEpisodes": kindBool, "GroupedFolders": kindArray, "SubtitleMode": kindString,
			"DisplayCollectionsView": kindBool, "EnableLocalPassword": kindBool, "OrderedViews": kindArray, "LatestItemsExcludes": kindArray, "MyMediaExcludes": kindArray,
			"HidePlayedInLatest": kindBool, "RememberAudioSelections": kindBool, "RememberSubtitleSelections": kindBool, "EnableNextEpisodeAutoPlay": kindBool},
		enums: map[string][]string{"SubtitleMode": {"Default", "Always", "OnlyForced", "None", "Smart"}},
	},
	"UserPolicy": {
		required: map[string]jsonKind{"IsAdministrator": kindBool, "IsHidden": kindBool, "IsDisabled": kindBool, "EnableUserPreferenceAccess": kindBool,
			"EnableRemoteControlOfOtherUsers": kindBool, "EnableSharedDeviceControl": kindBool, "EnableRemoteAccess": kindBool, "EnableLiveTvManagement": kindBool,
			"EnableLiveTvAccess": kindBool, "EnableMediaPlayback": kindBool, "EnableAudioPlaybackTranscoding": kindBool, "EnableVideoPlaybackTranscoding": kindBool,
			"EnablePlaybackRemuxing": kindBool, "ForceRemoteSourceTranscoding": kindBool, "EnableContentDeletion": kindBool, "EnableContentDownloading": kindBool,
			"EnableSyncTranscoding": kindBool, "EnableMediaConversion": kindBool, "EnableAllDevices": kindBool, "EnableAllChannels": kindBool, "EnableAllFolders": kindBool,
			"InvalidLoginAttemptCount": kindNumber, "LoginAttemptsBeforeLockout": kindNumber, "MaxActiveSessions": kindNumber, "EnablePublicSharing": kindBool,
			"RemoteClientBitrateLimit": kindNumber, "AuthenticationProviderId": kindString, "PasswordResetProviderId": kindString, "SyncPlayAccess": kindString},
		enums:  map[string][]string{"SyncPlayAccess": {"CreateAndJoinGroups", "JoinGroups", "None"}},
		int32s: []string{"MaxParentalRating", "MaxParentalSubRating", "InvalidLoginAttemptCount", "LoginAttemptsBeforeLockout", "MaxActiveSessions", "RemoteClientBitrateLimit"},
	},
	"SessionInfoDto": {
		required: map[string]jsonKind{"PlayableMediaTypes": kindArray, "UserId": kindString, "LastActivityDate": kindString, "LastPlaybackCheckIn": kindString,
			"IsActive": kindBool, "SupportsMediaControl": kindBool, "SupportsRemoteControl": kindBool, "HasCustomDeviceName": kindBool, "SupportedCommands": kindArray},
		uuids: []string{"UserId"},
	},
	"BaseItemDtoQueryResult": {
		required: map[string]jsonKind{"Items": kindArray, "TotalRecordCount": kindNumber, "StartIndex": kindNumber},
		int32s:   []string{"TotalRecordCount", "StartIndex"},
		lists:    map[string]string{"Items": "BaseItemDto"},
	},
	"BaseItemDto": {
		required: map[string]jsonKind{"Id": kindString, "Type": kindString},
		enums: map[string][]string{"Type": {"AggregateFolder", "Audio", "AudioBook", "BasePluginFolder", "Book", "BoxSet", "Channel", "ChannelFolderItem", "CollectionFolder",
			"Episode", "Folder", "Genre", "ManualPlaylistsFolder", "Movie", "LiveTvChannel", "LiveTvProgram", "MusicAlbum", "MusicArtist", "MusicGenre", "MusicVideo", "Person",
			"Photo", "PhotoAlbum", "Playlist", "PlaylistsFolder", "Program", "Recording", "Season", "Series", "Studio", "Trailer", "TvChannel", "TvProgram", "UserRootFolder",
			"UserView", "Video", "Year"}},
		int32s: []string{"AirsBeforeSeasonNumber", "AirsAfterSeasonNumber", "AirsBeforeEpisodeNumber", "ProductionYear", "IndexNumber", "IndexNumberEnd", "ParentIndexNumber",
			"LocalTrailerCount", "RecursiveItemCount", "ChildCount", "SpecialFeatureCount", "PartCount", "MediaSourceCount", "TrailerCount", "MovieCount", "SeriesCount",
			"ProgramCount", "EpisodeCount", "SongCount", "AlbumCount", "ArtistCount", "MusicVideoCount", "Width", "Height", "IsoSpeedRating"},
		uuids:   []string{"Id", "ChannelId", "ParentId", "ParentLogoItemId", "ParentBackdropItemId", "SeriesId", "SeasonId", "AlbumId", "ParentArtItemId", "ParentThumbItemId", "ParentPrimaryImageItemId"},
		objects: map[string]string{"UserData": "UserItemDataDto"},
		lists:   map[string]string{"MediaSources": "MediaSourceInfo", "MediaStreams": "MediaStream", "Chapters": "ChapterInfo"},
	},
	"UserItemDataDto": {
		required: map[string]jsonKind{"PlaybackPositionTicks": kindNumber, "PlayCount": kindNumber, "IsFavorite": kindBool, "Played": kindBool, "Key": kindString, "ItemId": kindString},
		int32s:   []string{"UnplayedItemCount", "PlayCount"},
		uuids:    []string{"ItemId"},
	},
	"MediaSourceInfo": {
		required: map[string]jsonKind{"Protocol": kindString, "Type": kindString, "IsRemote": kindBool, "ReadAtNativeFramerate": kindBool, "IgnoreDts": kindBool,
			"IgnoreIndex": kindBool, "GenPtsInput": kindBool, "SupportsTranscoding": kindBool, "SupportsDirectStream": kindBool, "SupportsDirectPlay": kindBool,
			"IsInfiniteStream": kindBool, "RequiresOpening": kindBool, "RequiresClosing": kindBool, "RequiresLooping": kindBool, "SupportsProbing": kindBool,
			"TranscodingSubProtocol": kindString, "HasSegments": kindBool},
		enums: map[string][]string{"Protocol": {"File", "Http", "Rtmp", "Rtsp", "Udp", "Rtp", "Ftp"}, "Type": {"Default", "Grouping", "Placeholder"},
			"TranscodingSubProtocol": {"http", "hls"}},
		int32s: []string{"BufferMs", "Bitrate", "FallbackMaxStreamingBitrate", "AnalyzeDurationMs", "DefaultAudioStreamIndex", "DefaultSubtitleStreamIndex"},
		lists:  map[string]string{"MediaStreams": "MediaStream", "MediaAttachments": "MediaAttachment"},
	},
	"MediaStream": {
		required: map[string]jsonKind{"IsInterlaced": kindBool, "IsDefault": kindBool, "IsForced": kindBool, "IsHearingImpaired": kindBool, "Type": kindString,
			"Index": kindNumber, "IsExternal": kindBool, "IsTextSubtitleStream": kindBool, "SupportsExternalStream": kindBool},
		enums: map[string][]string{"Type": {"Audio", "Video", "Subtitle", "EmbeddedImage", "Data", "Lyric"}},
		int32s: []string{"DvVersionMajor", "DvVersionMinor", "DvProfile", "DvLevel", "RpuPresentFlag", "ElPresentFlag", "BlPresentFlag", "DvBlSignalCompatibilityId",
			"Rotation", "BitRate", "BitDepth", "RefFrames", "PacketLength", "Channels", "SampleRate", "Height", "Width", "Index", "Score"},
	},
	"MediaAttachment": {
		required: map[string]jsonKind{"Index": kindNumber},
		int32s:   []string{"Index"},
	},
	"ChapterInfo": {
		required: map[string]jsonKind{"StartPositionTicks": kindNumber, "ImageDateModified": kindString},
	},
	"PlaybackInfoResponse": {
		required: map[string]jsonKind{"MediaSources": kindArray},
		lists:    map[string]string{"MediaSources": "MediaSourceInfo"},
	},
	"PlaylistCreationResult": {
		required: map[string]jsonKind{"Id": kindString},
	},
}

// goldenModels names the SDK model of every golden response. A golden file
// that is not a response of an SDK model is listed in goldenExempt instead,
// so a new golden file cannot escape the check.
var goldenModels = map[string]string{
	"system_info_public.json":             "PublicSystemInfo",
	"system_info.json":                    "SystemInfo",
	"users_authenticate_by_name.json":     "AuthenticationResult",
	"users_me.json":                       "UserDto",
	"users_by_id_admin.json":              "UserDto",
	"library_user_views.json":             "BaseItemDtoQueryResult",
	"library_user_views_admin.json":       "BaseItemDtoQueryResult",
	"library_items.json":                  "BaseItemDtoQueryResult",
	"library_items_images.json":           "BaseItemDtoQueryResult",
	"library_items_root.json":             "BaseItemDtoQueryResult",
	"library_item_detail.json":            "BaseItemDto",
	"library_item_detail_images.json":     "BaseItemDto",
	"library_item_folder.json":            "BaseItemDto",
	"collections_boxsets.json":            "BaseItemDtoQueryResult",
	"collections_user_views.json":         "BaseItemDtoQueryResult",
	"collections_view_detail.json":        "BaseItemDto",
	"collections_boxset_detail.json":      "BaseItemDto",
	"collections_boxset_members.json":     "BaseItemDtoQueryResult",
	"playlists_items.json":                "BaseItemDtoQueryResult",
	"playlists_items_episodes.json":       "BaseItemDtoQueryResult",
	"playlists_detail.json":               "BaseItemDto",
	"playback_info.json":                  "PlaybackInfoResponse",
	"playback_info_codec_conditions.json": "PlaybackInfoResponse",
	"playback_info_no_compatible.json":    "PlaybackInfoResponse",
	"playback_info_tickets.json":          "PlaybackInfoResponse",
	"shows_seasons.json":                  "BaseItemDtoQueryResult",
	"shows_episodes.json":                 "BaseItemDtoQueryResult",
	"shows_next_up.json":                  "BaseItemDtoQueryResult",
	// The latest additions answer a bare array (getLatestMedia returns
	// List<BaseItemDto>).
	"items_latest.json": "List<BaseItemDto>",
}

var goldenExempt = map[string]string{
	"system_ping.json":           "a JSON string (the product name), not an object",
	"device_profile_matrix.json": "the layer's own DeviceProfile decision matrix, not a response",
}

// goldenUncovered names the SDK models no golden response contains, with
// the tests that check them instead. Every other model must occur in at
// least one golden file: the walk never checks a model it never reaches.
var goldenUncovered = map[string]string{
	"MediaAttachment":        "no golden fixture has attachments; extracted_test.go checks the members and TestSDKRequiredMembersAreUnconditional the zero value",
	"PlaylistCreationResult": "the playlist creation answer has no golden file; collections_test.go checks the body and TestSDKRequiredMembersAreUnconditional the zero value",
}

var uuidWire = regexp.MustCompile(`^[0-9a-f]{32}$`)

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// checkSDKModel walks one decoded JSON value as the SDK model name and
// reports every member the SDK decoder would refuse.
func checkSDKModel(path, name string, value any, report func(string)) {
	walkSDKModel(path, name, value, report, func(string) {})
}

// listModel names the model of a "List<model>" response: a JSON array of
// that model.
func listModel(name string) (string, bool) {
	inner, ok := strings.CutPrefix(name, "List<")
	if !ok {
		return "", false
	}
	return strings.CutSuffix(inner, ">")
}

// walkSDKModel is checkSDKModel that also passes the name of every model
// instance it checks, nested ones included, to visit.
func walkSDKModel(path, name string, value any, report, visit func(string)) {
	if inner, ok := listModel(name); ok {
		items, ok := value.([]any)
		if !ok {
			report(fmt.Sprintf("%s: %s is not a JSON array", path, name))
			return
		}
		for i, item := range items {
			walkSDKModel(fmt.Sprintf("%s[%d]", path, i), inner, item, report, visit)
		}
		return
	}
	model, ok := sdkModels[name]
	if !ok {
		report(fmt.Sprintf("%s: no SDK model %s in the table", path, name))
		return
	}
	object, ok := value.(map[string]any)
	if !ok {
		report(fmt.Sprintf("%s: %s is not a JSON object", path, name))
		return
	}
	visit(name)
	for _, member := range sortedKeys(model.required) {
		v, present := object[member]
		switch {
		case !present:
			report(fmt.Sprintf("%s.%s: required by %s (SDK %s) but missing", path, member, name, sdkVersion))
			continue
		case v == nil:
			report(fmt.Sprintf("%s.%s: required by %s (SDK %s) but null", path, member, name, sdkVersion))
			continue
		}
		if got := kindOf(v); got != model.required[member] {
			report(fmt.Sprintf("%s.%s: %s, want %s", path, member, got, model.required[member]))
		}
		if values, ok := model.enums[member]; ok {
			if s, _ := v.(string); !slices.Contains(values, s) {
				report(fmt.Sprintf("%s.%s: %q is not a %s value", path, member, v, name))
			}
		}
	}
	for _, member := range model.int32s {
		if n, ok := object[member].(float64); ok && (n != math.Trunc(n) || n < math.MinInt32 || n > math.MaxInt32) {
			report(fmt.Sprintf("%s.%s: %v does not fit a Kotlin Int", path, member, n))
		}
	}
	for _, member := range model.uuids {
		if s, ok := object[member].(string); ok && !uuidWire.MatchString(s) {
			report(fmt.Sprintf("%s.%s: %q is not a wire UUID", path, member, s))
		}
	}
	for _, member := range sortedKeys(model.objects) {
		if v, ok := object[member]; ok && v != nil {
			walkSDKModel(path+"."+member, model.objects[member], v, report, visit)
		}
	}
	for _, member := range sortedKeys(model.lists) {
		v, ok := object[member]
		if !ok || v == nil {
			continue
		}
		items, ok := v.([]any)
		if !ok {
			report(fmt.Sprintf("%s.%s: not an array", path, member))
			continue
		}
		for i, item := range items {
			walkSDKModel(fmt.Sprintf("%s.%s[%d]", path, member, i), model.lists[member], item, report, visit)
		}
	}
}

func kindOf(v any) jsonKind {
	switch v.(type) {
	case bool:
		return kindBool
	case float64:
		return kindNumber
	case string:
		return kindString
	case []any:
		return kindArray
	case map[string]any:
		return kindObject
	}
	return "null"
}

// assertSDKDecodable checks a response body about to be compared with, or
// written to, the golden file name. It stops the test after reporting the
// problems, so -update cannot write an undecodable golden file.
func assertSDKDecodable(t *testing.T, name string, body []byte) {
	t.Helper()
	model, ok := goldenModels[name]
	if !ok {
		if _, exempt := goldenExempt[name]; !exempt {
			t.Fatalf("%s: golden file without an SDK model (add it to goldenModels or goldenExempt)", name)
		}
		return
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	problems := 0
	checkSDKModel(name, model, value, func(problem string) {
		problems++
		t.Error(problem)
	})
	if problems > 0 {
		t.FailNow()
	}
}

// readGolden decodes the golden file name.
func readGolden(t *testing.T, name string) any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "golden", name))
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return value
}

// TestGoldenResponsesDecodeWithSDK checks every golden response against the
// SDK models: an SDK client must be able to decode each one.
func TestGoldenResponsesDecodeWithSDK(t *testing.T) {
	if *updateGolden {
		t.Skip("golden files are being rewritten; checked as they are written")
	}
	entries, err := os.ReadDir(filepath.Join("testdata", "golden"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		seen[name] = true
		model, checked := goldenModels[name]
		if _, exempt := goldenExempt[name]; exempt {
			if checked {
				t.Errorf("%s is both checked and exempt", name)
			}
			continue
		}
		if !checked {
			t.Errorf("%s: golden file without an SDK model (add it to goldenModels or goldenExempt)", name)
			continue
		}
		checkSDKModel(name, model, readGolden(t, name), func(problem string) { t.Error(problem) })
	}
	for _, name := range sortedKeys(goldenModels) {
		if !seen[name] {
			t.Errorf("goldenModels lists missing file %s", name)
		}
	}
	for _, name := range sortedKeys(goldenExempt) {
		if !seen[name] {
			t.Errorf("goldenExempt lists missing file %s", name)
		}
	}
}

// TestGoldenResponsesCoverSDKModels makes sure the golden walk reaches every
// model of the table, nested ones included, unless goldenUncovered names the
// tests that cover it instead.
func TestGoldenResponsesCoverSDKModels(t *testing.T) {
	if *updateGolden {
		t.Skip("golden files are being rewritten")
	}
	visited := map[string]bool{}
	for _, name := range sortedKeys(goldenModels) {
		walkSDKModel(name, goldenModels[name], readGolden(t, name), func(string) {}, func(model string) { visited[model] = true })
	}
	for _, model := range sortedKeys(sdkModels) {
		_, uncovered := goldenUncovered[model]
		switch {
		case !visited[model] && !uncovered:
			t.Errorf("%s: no golden file contains it, so its members are never checked (extend a fixture, or list it in goldenUncovered with the tests that cover it)", model)
		case visited[model] && uncovered:
			t.Errorf("%s: listed in goldenUncovered, but golden files contain it", model)
		}
	}
	for _, model := range sortedKeys(goldenUncovered) {
		if _, ok := sdkModels[model]; !ok {
			t.Errorf("goldenUncovered lists %s, which is not an SDK model of the table", model)
		}
	}
}

// TestSDKRequiredMembersAreUnconditional marshals the zero value of every
// wire type: a required member must be present even then, so no omitempty,
// omitzero or missing field can drop it on a path the golden files miss.
// Every model of the table needs its wire type here.
func TestSDKRequiredMembersAreUnconditional(t *testing.T) {
	covered := map[string]bool{}
	for _, tc := range []struct {
		value any
		model string
	}{
		{publicSystemInfo{}, "PublicSystemInfo"},
		{systemInfo{}, "SystemInfo"},
		{authenticationResult{}, "AuthenticationResult"},
		{userDto{}, "UserDto"},
		{userConfiguration{}, "UserConfiguration"},
		{userPolicy{}, "UserPolicy"},
		{sessionInfo{}, "SessionInfoDto"},
		{queryResult{}, "BaseItemDtoQueryResult"},
		{baseItemDto{}, "BaseItemDto"},
		{userItemData{}, "UserItemDataDto"},
		{mediaSourceInfo{}, "MediaSourceInfo"},
		{mediaStream{}, "MediaStream"},
		{mediaAttachment{}, "MediaAttachment"},
		{chapterInfo{}, "ChapterInfo"},
		{playbackInfoResponse{}, "PlaybackInfoResponse"},
		{playlistCreationResult{}, "PlaylistCreationResult"},
	} {
		model, ok := sdkModels[tc.model]
		if !ok {
			t.Fatalf("%s: no SDK model %s in the table", reflect.TypeOf(tc.value).Name(), tc.model)
		}
		covered[tc.model] = true
		data, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatal(err)
		}
		var object map[string]any
		if err := json.Unmarshal(data, &object); err != nil {
			t.Fatal(err)
		}
		for _, member := range sortedKeys(model.required) {
			if _, ok := object[member]; !ok {
				t.Errorf("%s (%s): required member %s can be dropped", reflect.TypeOf(tc.value).Name(), tc.model, member)
			}
		}
	}
	for _, model := range sortedKeys(sdkModels) {
		if !covered[model] {
			t.Errorf("%s: no wire type in this table", model)
		}
	}
}

// A List<model> response is a JSON array whose every element is checked as
// the model.
func TestSDKListModel(t *testing.T) {
	var problems []string
	report := func(problem string) { problems = append(problems, problem) }
	checkSDKModel("latest", "List<BaseItemDto>", []any{map[string]any{"Id": strings.Repeat("ab", 16), "Type": "Series"}, map[string]any{"Type": "Movie"}}, report)
	if !slices.Equal(problems, []string{"latest[1].Id: required by BaseItemDto (SDK " + sdkVersion + ") but missing"}) {
		t.Fatalf("array elements: %v", problems)
	}
	problems = nil
	checkSDKModel("latest", "List<BaseItemDto>", map[string]any{"Items": []any{}}, report)
	if !slices.Equal(problems, []string{"latest: List<BaseItemDto> is not a JSON array"}) {
		t.Fatalf("object: %v", problems)
	}
}

// sdkProductName is the product name SDK server discovery requires
// (RecommendedServerDiscovery.PRODUCT_NAME); any other value scores the
// server BAD and SDK clients refuse to add it.
const sdkProductName = "Jellyfin Server"

// TestPublicSystemInfoPassesSDKDiscovery replays the checks of
// RecommendedServerDiscovery.assignScore (SDK 1.8.12) on the public system
// information, plus what clients read from it when they add a server.
func TestPublicSystemInfoPassesSDKDiscovery(t *testing.T) {
	h := newHarness(t)
	var info struct {
		ServerName  string `json:"ServerName"`
		Version     string `json:"Version"`
		ProductName string `json:"ProductName"`
		ID          string `json:"Id"`
	}
	w := h.do(http.MethodGet, "/compat/System/Info/Public", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.ProductName != sdkProductName {
		t.Errorf("ProductName %q: SDK discovery reports InvalidProductName (score BAD)", info.ProductName)
	}
	parts := strings.Split(info.Version, ".")
	numbers := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			numbers = nil
			break
		}
		numbers = append(numbers, n)
	}
	if len(numbers) != 3 && len(numbers) != 4 {
		t.Fatalf("Version %q: SDK discovery reports MissingVersion (score BAD)", info.Version)
	}
	// Jellyfin.minimumVersion of SDK 1.8.12 is 10.11.0.0.
	if numbers[0] < 10 || numbers[0] == 10 && numbers[1] < 11 {
		t.Errorf("Version %q is below the SDK minimum 10.11.0 (score OK, refused)", info.Version)
	}
	if info.ServerName == "" || !uuidWire.MatchString(info.ID) {
		t.Errorf("ServerName %q, Id %q: clients need both", info.ServerName, info.ID)
	}
	if ping := h.do(http.MethodGet, "/compat/System/Ping", nil).Body.String(); ping != strconv.Quote(sdkProductName) {
		t.Errorf("ping answers %s", ping)
	}
}

// A bit rate above the 32-bit range (a corrupt probe value, or one derived
// from a tiny duration) is dropped, so the source stays decodable.
func TestMediaSourceDropsOutOfRangeBitRates(t *testing.T) {
	huge := int64(3_000_000_000)
	source := domain.PlaybackSource{ID: testSourceID, Container: "mkv", BitRate: &huge,
		Video: []domain.PlaybackVideoTrack{{Index: 0, Codec: "h264", BitRate: &huge}},
		Audio: []domain.PlaybackAudioTrack{{Index: 1, Codec: "aac", BitRate: &huge}}}
	rt := &router{opts: Options{Library: &LibraryOptions{}}}
	info, err := rt.mediaSource(wire(testMovieID), source, "Movie", "en-US")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(info)
	if strings.Contains(string(raw), "3000000000") {
		t.Fatalf("out-of-range bit rate sent: %s", raw)
	}
	var value any
	_ = json.Unmarshal(raw, &value)
	checkSDKModel("source", "MediaSourceInfo", value, func(problem string) { t.Error(problem) })
}

func TestKotlinIntRange(t *testing.T) {
	for _, tc := range []struct {
		in   int64
		keep bool
	}{{0, true}, {math.MaxInt32, true}, {math.MaxInt32 + 1, false}, {math.MinInt32, true}, {math.MinInt32 - 1, false}, {math.MaxInt64, false}} {
		v := tc.in
		if got := kotlinInt(&v); (got != nil) != tc.keep {
			t.Errorf("kotlinInt(%d) = %v", tc.in, got)
		}
	}
	if kotlinInt(nil) != nil {
		t.Error("nil kept")
	}
}

// IsTextSubtitleStream is a property of the subtitle format, as upstream
// computes it, so it does not depend on direct delivery: an embedded text
// track is text either way and a bitmap one never is.
func TestTextSubtitleFlagFollowsFormat(t *testing.T) {
	source := domain.PlaybackSource{ID: testSourceID, Container: "mkv", Subtitles: []domain.PlaybackSubtitleTrack{
		{Index: 2, Codec: "subrip", Format: "srt"}, {Index: 3, Codec: "hdmv_pgs_subtitle", Format: "pgs"}}}
	for _, delivery := range []Delivery{nil, struct{ Delivery }{}} {
		rt := &router{opts: Options{Library: &LibraryOptions{Delivery: delivery}}}
		info, err := rt.mediaSource(wire(testMovieID), source, "Movie", "en-US")
		if err != nil {
			t.Fatal(err)
		}
		text := map[int]bool{}
		for _, s := range info.MediaStreams {
			text[s.Index] = s.IsTextSubtitleStream
		}
		if !text[2] || text[3] {
			t.Errorf("delivery %v: IsTextSubtitleStream by index %v, want srt (2) true and pgs (3) false", delivery != nil, text)
		}
	}
}
