package domain

import (
	"math/big"
	"slices"
	"strings"
)

// Direct play reason codes (G10.5). They only explain why a client cannot
// play an original resource as it is; none of them names a conversion,
// because the server never offers one.
const (
	PlaybackReasonContainer      = "container_unsupported"
	PlaybackReasonVideoCodec     = "video_codec_unsupported"
	PlaybackReasonAudioCodec     = "audio_codec_unsupported"
	PlaybackReasonBitrate        = "bitrate_exceeds_client"
	PlaybackReasonSourceNotProbe = "source_not_probed"
	// Track level codes. A subtitle or an external audio file the client
	// cannot read never blocks the source itself; it is reported per track.
	PlaybackReasonSubtitleFormat = "subtitle_format_unsupported"
	PlaybackReasonTrackNotProbed = "track_not_probed"

	// PlaybackUnsupportedCode marks a source decision that is not direct
	// playable. It is a decision code inside a successful check, not an
	// HTTP error.
	PlaybackUnsupportedCode = "direct_play_unsupported"

	// ClientCapabilityListMax bounds every declared list; ClientCapabilityTokenMax
	// bounds every token in it.
	ClientCapabilityListMax  = 32
	ClientCapabilityTokenMax = 32
	// ClientCapabilityBitrateMax is one terabit per second, far above any
	// real decoder, so a declared ceiling never overflows arithmetic.
	ClientCapabilityBitrateMax = 1_000_000_000_000

	// DeviceProfileListMax bounds the distinct tokens the evaluation reads
	// from one list of an upstream device profile (G24.2). Third-party
	// profile builders already declare 28 audio codecs; a longer list is
	// read up to the bound instead of refused (ReadProfileCapabilities).
	// ClientCapabilities keeps its documented ClientCapabilityListMax
	// contract.
	DeviceProfileListMax = 64
)

// ClientCapabilities is what a client declares it can decode. Every field
// is a statement about the client, never a request to change the resource:
// MaxBitrate is the highest average bit rate the client can sustain, used
// only to report bitrate_exceeds_client. Field names deliberately differ from
// the upstream transformation parameters (videoCodec, maxStreamingBitrate,
// ...), which the production guard keeps rejecting.
type ClientCapabilities struct {
	Containers      []string `json:"containers"`
	VideoCodecs     []string `json:"videoCodecs"`
	AudioCodecs     []string `json:"audioCodecs"`
	SubtitleFormats []string `json:"subtitleFormats"`
	// MaxBitrate is in bits per second; zero declares no ceiling.
	MaxBitrate int64 `json:"maxBitrate"`
}

// PlaybackSourceRecord is what storage returns for one authorized media
// source. FileName is only the last path element; no root or directory
// reaches this layer. Metadata is nil when no current probe result exists.
type PlaybackSourceRecord struct {
	ID          string
	ContentType string
	FileName    string
	Metadata    *MediaMetadata
	// ScanSize is the size the catalog scan observed, if any.
	ScanSize *int64
	Sidecars []SidecarTrackRecord
	// Primary marks the administrator's main version of the item (G20.3).
	Primary bool
	// PartOf names the first part of the multi-part version this source
	// belongs to (itself for the first part) and PartNumber its 1-based
	// position (G21.1); empty and zero for a single-file version.
	PartOf     string
	PartNumber int
	// Layout is the container layout read for the scan's current stamp of
	// the file; nil when it was not read yet or the file changed since.
	Layout *SourceLayout
}

func (PlaybackSourceRecord) String() string   { return "playback source (redacted)" }
func (PlaybackSourceRecord) GoString() string { return "playback source (redacted)" }

// PlaybackSource is the client facing description of one original resource
// (G10.4, G15.2, G16.3). Probed is false when no current probe result
// exists; the stream lists are then empty and only the container, the
// file-name version labels, the scan size and external tracks are known.
type PlaybackSource struct {
	ID             string                  `json:"id"`
	Container      string                  `json:"container"`
	ContentType    string                  `json:"contentType"`
	Probed         bool                    `json:"probed"`
	SizeBytes      *int64                  `json:"sizeBytes,omitempty"`
	DurationMicros *int64                  `json:"durationMicros,omitempty"`
	BitRate        *int64                  `json:"bitRate,omitempty"`
	Version        VersionLabels           `json:"version"`
	Video          []PlaybackVideoTrack    `json:"videoTracks"`
	Audio          []PlaybackAudioTrack    `json:"audioTracks"`
	Subtitles      []PlaybackSubtitleTrack `json:"subtitleTracks"`
	External       []PlaybackExternalTrack `json:"externalTracks"`
	// Attachments are the Matroska attachments the MediaInfo supplement
	// listed (G15.7); empty without the supplement.
	Attachments []PlaybackAttachment `json:"attachments,omitempty"`
	// Chapters are the container's chapters in start order (G09.1); empty
	// when the file has none or the source is unprobed.
	Chapters []PlaybackChapter `json:"chapters,omitempty"`
	// Primary marks the administrator's main version; it is listed first.
	Primary bool `json:"primary"`
	// DefaultTracks is the audio and subtitle the user's preferences pick
	// (G16.5, G20.4); only playback information fills it.
	DefaultTracks *DefaultTracks `json:"defaultTracks,omitempty"`
	// Parts lists every file of a multi-part version in play order, the
	// first being this source itself (G21.1); absent for a single file. The
	// other members describe the first part.
	Parts []PlaybackPart `json:"parts,omitempty"`
	// TotalDurationMicros is the combined duration of all parts; absent for
	// a single file or when a part's duration is unknown.
	TotalDurationMicros *int64 `json:"totalDurationMicros,omitempty"`
	// Layout is where the file keeps its start and seek index (G10.6);
	// absent until a catalog sync read it, and for containers that are not
	// inspected. LayoutHints is advice for the administrator, such as
	// faststart_recommended; the server never rewrites the file (G10.10).
	Layout      ContainerLayout `json:"layout,omitempty"`
	LayoutHints []string        `json:"layoutHints,omitempty"`
}

type PlaybackVideoTrack struct {
	Index     int            `json:"index"`
	Codec     string         `json:"codec,omitempty"`
	Profile   string         `json:"profile,omitempty"`
	Level     *int64         `json:"level,omitempty"`
	Width     *int64         `json:"width,omitempty"`
	Height    *int64         `json:"height,omitempty"`
	FrameRate *MediaRational `json:"frameRate,omitempty"`
	BitRate   *int64         `json:"bitRate,omitempty"`
	Default   bool           `json:"default"`
	// HDR lists the HDR formats (VersionHDR tokens, strongest first).
	// ffprobe's findings come first; MediaInfo only adds formats the probe
	// did not name. DolbyVisionProfile and Level follow the same rule.
	HDR                []string `json:"hdr,omitempty"`
	DolbyVisionProfile *int64   `json:"dolbyVisionProfile,omitempty"`
	DolbyVisionLevel   *int64   `json:"dolbyVisionLevel,omitempty"`
	// Primary marks the stream the decision checks: the default, else the
	// largest, else the first real video stream. Cover art is never listed.
	Primary bool `json:"primary"`
	// AverageFrameRate and RealFrameRate are the probe's avg_frame_rate and
	// r_frame_rate as they are (FrameRate is the first known of them); they
	// only feed the compatibility layer's stream description.
	AverageFrameRate *MediaRational `json:"-"`
	RealFrameRate    *MediaRational `json:"-"`
}

type PlaybackAudioTrack struct {
	Index         int    `json:"index"`
	Codec         string `json:"codec,omitempty"`
	Profile       string `json:"profile,omitempty"`
	Language      string `json:"language,omitempty"`
	Channels      *int64 `json:"channels,omitempty"`
	ChannelLayout string `json:"channelLayout,omitempty"`
	SampleRate    *int64 `json:"sampleRate,omitempty"`
	BitRate       *int64 `json:"bitRate,omitempty"`
	Default       bool   `json:"default"`
	Forced        bool   `json:"forced"`
	Atmos         bool   `json:"atmos"`
	// Title is the track name: the file's own title tag, else the Matroska
	// track name from the MediaInfo supplement (see streamLabel).
	Title string `json:"title,omitempty"`
	// Commentary is the comment disposition; VisualImpaired is the
	// visual_impaired or descriptions disposition (audio description).
	Commentary     bool `json:"commentary"`
	VisualImpaired bool `json:"visualImpaired"`
	// BitDepth is the probe's bits per raw sample, else bits per sample
	// (lossless and PCM streams); it only feeds device profile conditions.
	BitDepth *int64 `json:"-"`
	// Features lists commercial formats (dolby_atmos, dolby_truehd, dts_x,
	// dts_hd_ma): from the probe's codec and profile first, then MediaInfo.
	Features []string `json:"features,omitempty"`
}

// PlaybackChapter is one chapter start with its title when known.
type PlaybackChapter struct {
	Index       int    `json:"index"`
	StartMicros int64  `json:"startMicros"`
	Title       string `json:"title,omitempty"`
}

type PlaybackSubtitleTrack struct {
	Index int `json:"index"`
	// Codec is the probed codec name; Format is its canonical subtitle format
	// as clients declare it (srt, ass, webvtt, pgs, ...).
	Codec    string `json:"codec,omitempty"`
	Format   string `json:"format,omitempty"`
	Language string `json:"language,omitempty"`
	Default  bool   `json:"default"`
	Forced   bool   `json:"forced"`
	// SDH is the hearing_impaired or captions disposition.
	SDH bool `json:"sdh"`
	// Charset is UTF-8 for an embedded text track (the container stores text
	// subtitles as UTF-8 and extraction keeps them unconverted); bitmap and
	// closed-caption tracks carry none.
	Charset string `json:"charset,omitempty"`
	// Title is the track name: the file's own title tag, else the Matroska
	// track name from the MediaInfo supplement (see streamLabel).
	Title string `json:"title,omitempty"`
	// Extractable marks a text, PGS or VobSub subtitle inside a
	// Matroska/WebM source that mkvextract can copy to the rebuildable cache
	// unconverted (G15.5). DVB bitmaps, MP4 mov_text and any track of
	// another container stay inside the original file only.
	Extractable bool `json:"extractable"`
	// URL is set by the API layer when extraction is available. For VobSub
	// it is the .idx index and DataURL the .sub program stream next to it.
	URL     string `json:"url,omitempty"`
	DataURL string `json:"dataUrl,omitempty"`
	// OCRSource marks a PGS or VobSub track inside a Matroska/WebM source
	// whose text subtitle OCR can derive (G15.6). The track itself is still
	// only delivered as it is.
	OCRSource bool `json:"-"`
	// OCR is the derived SRT track, set by the API layer once it exists.
	OCR *PlaybackOCRTrack `json:"ocr,omitempty"`
}

// PlaybackOCRTrack is an additional SubRip track recognized from a bitmap
// subtitle by subtitle OCR (G15.6). It is derived data in a rebuildable
// cache, never a replacement of the original track.
type PlaybackOCRTrack struct {
	Format string `json:"format"`
	// Title names the source track and marks the text as OCR-derived.
	Title string `json:"title"`
	URL   string `json:"url"`
}

// OCRSubtitleCodecs are the probed bitmap codecs subtitle OCR reads.
var OCRSubtitleCodecs = map[string]bool{"hdmv_pgs_subtitle": true, "dvd_subtitle": true}

// OCRTrackTitle is the display title of a derived OCR track: the source
// track's title or language, followed by the OCR marker.
func OCRTrackTitle(track PlaybackSubtitleTrack) string {
	return ocrTitle(track.Title, track.Language)
}

// OCRExternalTrackTitle is OCRTrackTitle for an external bitmap subtitle.
func OCRExternalTrackTitle(track PlaybackExternalTrack) string {
	return ocrTitle(track.Title, track.Language)
}

func ocrTitle(title, language string) string {
	base := title
	if base == "" {
		base = language
	}
	if base == "" {
		return "OCR"
	}
	return base + " (OCR)"
}

// PlaybackAttachment is one Matroska attachment of a source. ID is the
// 1-based attachment ID; StreamIndex is the probe stream index of the same
// attachment when the probe listed exactly as many attachment streams.
type PlaybackAttachment struct {
	ID          int    `json:"id"`
	StreamIndex *int   `json:"streamIndex,omitempty"`
	FileName    string `json:"fileName"`
	Font        bool   `json:"font"`
	// URL is set by the API layer for fonts when extraction is available.
	URL string `json:"url,omitempty"`
}

// EmbeddedTextCharset is the charset reported for an embedded text subtitle.
const EmbeddedTextCharset = "UTF-8"

// embeddedTextSubtitles are the probe codecs of embedded text subtitles, all
// stored or decoded as UTF-8 by their containers.
var embeddedTextSubtitles = map[string]bool{"subrip": true, "srt": true, "ass": true, "ssa": true, "webvtt": true, "mov_text": true, "text": true}

// ExtractableSubtitleCodecs are the embedded text subtitle codecs that are
// extracted as they are (G15.5), keyed by probe codec, with the file
// extension the extracted text keeps.
var ExtractableSubtitleCodecs = map[string]string{"subrip": "srt", "ass": "ass", "ssa": "ssa", "webvtt": "vtt"}

// ExtractableBitmapSubtitleCodecs are the embedded bitmap subtitle codecs
// copied out as they are (G15.5), keyed by probe codec, with the extension
// of the extracted file: the raw PGS stream (.sup) and the VobSub index
// (.idx), whose program stream is the .sub next to it. Nothing is decoded,
// recognized, rendered or converted; dvb_subtitle has no file form
// mkvextract writes and is absent.
var ExtractableBitmapSubtitleCodecs = map[string]string{"hdmv_pgs_subtitle": "sup", "dvd_subtitle": "idx"}

// IsMatroskaMetadata reports whether the probe identified Matroska or WebM.
func IsMatroskaMetadata(meta MediaMetadata) bool {
	return slices.Contains(meta.Format.Names, "matroska") || slices.Contains(meta.Format.Names, "webm")
}

// PlaybackExternalTrack is a sidecar file delivered as it is. Format is the
// file extension; Codec is the probed codec once the sandboxed probe read
// the file, before that the canonical subtitle format or audio codec the
// extension (or, for ".sub", the content check) determines, and empty when
// only probing can tell (mka, m4a, ogg, oga, or a probe that failed).
// ProbeState says which: pending and failed tracks are still listed, their
// probe facts unknown. The ".sub" data half of a VobSub pair is not a track
// of its own; its ".idx" names it in PairedTrackID.
type PlaybackExternalTrack struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Format     string   `json:"format"`
	Codec      string   `json:"codec,omitempty"`
	Language   string   `json:"language,omitempty"`
	Languages  []string `json:"languages,omitempty"`
	Title      string   `json:"title,omitempty"`
	Forced     bool     `json:"forced"`
	SDH        bool     `json:"sdh"`
	Default    bool     `json:"default"`
	Commentary bool     `json:"commentary"`
	Charset    string   `json:"charset,omitempty"`
	// CharsetState says whether a UTF-8 copy can be offered for a text
	// subtitle (SidecarCharsetState); empty for every other track.
	CharsetState string `json:"charsetState,omitempty"`
	SizeBytes    int64  `json:"sizeBytes"`
	ProbeState   string `json:"probeState"`
	// Probe facts of an audio file (and the duration of a probed subtitle).
	Profile        string `json:"profile,omitempty"`
	Channels       int    `json:"channels,omitempty"`
	ChannelLayout  string `json:"channelLayout,omitempty"`
	SampleRate     int    `json:"sampleRate,omitempty"`
	BitRate        int64  `json:"bitRate,omitempty"`
	DurationMicros int64  `json:"durationMicros,omitempty"`
	Atmos          bool   `json:"atmos,omitempty"`
	PairedTrackID  string `json:"pairedTrackId,omitempty"`
	// URL is the direct delivery route of the original file. The HTTP
	// adapter fills it; this layer does not know routes.
	URL string `json:"url,omitempty"`
	// UTF8URL is the route of the derived UTF-8 copy (G15.4), filled by the
	// HTTP adapter only for CharsetState convertible when the derived
	// subtitle cache is wired. URL stays the default.
	UTF8URL string `json:"utf8Url,omitempty"`
	// OCRSource marks an external bitmap subtitle subtitle OCR can derive
	// text from (G15.6): a ".sup" PGS stream, or a VobSub ".idx" paired with
	// its ".sub". The file itself is still only delivered as it is.
	OCRSource bool `json:"-"`
	// OCR is the derived SRT track, set by the API layer once it exists.
	OCR *PlaybackOCRTrack `json:"ocr,omitempty"`
}

// PlaybackDecision is the direct play verdict for one source. Reasons is
// empty exactly when DirectPlay is true. Tracks reports every audio and
// subtitle track, embedded or external, the client could not read.
type PlaybackDecision struct {
	SourceID   string                  `json:"sourceId"`
	DirectPlay bool                    `json:"directPlay"`
	Code       string                  `json:"code,omitempty"`
	Reasons    []string                `json:"reasons"`
	Tracks     []PlaybackTrackDecision `json:"tracks"`
}

type PlaybackTrackDecision struct {
	Kind string `json:"kind"`
	// Index names an embedded stream; ID names an external track.
	Index     *int   `json:"index,omitempty"`
	ID        string `json:"id,omitempty"`
	External  bool   `json:"external"`
	Supported bool   `json:"supported"`
	// Code is PlaybackUnsupportedCode exactly when Supported is false: the
	// track cannot be direct played by this client and no conversion is
	// offered in its place.
	Code   string `json:"code,omitempty"`
	Reason string `json:"reason,omitempty"`
	// URL is the direct delivery route of an external track's original
	// file, filled by the HTTP adapter.
	URL string `json:"url,omitempty"`
}

var playbackContainerTypes = map[string]string{
	"video/mp4": "mp4", "video/x-matroska": "mkv", "video/webm": "webm",
	"video/quicktime": "mov", "video/x-msvideo": "avi", "video/mp2t": "mpegts",
}

// Client tokens are lower-cased first; aliases map common spellings to the
// probe vocabulary so a client need not know ffprobe names.
var playbackContainerAliases = map[string]string{
	"matroska": "mkv", "m4v": "mp4", "ts": "mpegts", "m2ts": "mpegts", "mts": "mpegts", "quicktime": "mov",
}
var playbackVideoAliases = map[string]string{
	"avc": "h264", "avc1": "h264", "h.264": "h264", "x264": "h264",
	"h265": "hevc", "h.265": "hevc", "hvc1": "hevc", "hev1": "hevc", "x265": "hevc",
	"av01": "av1", "vp09": "vp9", "mpeg2": "mpeg2video", "vc-1": "vc1",
}
var playbackAudioAliases = map[string]string{
	"ac-3": "ac3", "e-ac-3": "eac3", "ec-3": "eac3", "ec3": "eac3", "dca": "dts", "mp4a": "aac",
}
var playbackSubtitleAliases = map[string]string{
	"subrip": "srt", "vtt": "webvtt", "dfxp": "ttml", "smi": "sami",
	"hdmv_pgs_subtitle": "pgs", "sup": "pgs", "dvd_subtitle": "vobsub", "idx": "vobsub",
	"dvb_subtitle": "dvb", "tx3g": "mov_text",
	// Upstream device profile spellings.
	"pgssub": "pgs", "dvdsub": "vobsub", "dvbsub": "dvb",
}

// Embedded subtitle codecs from the probe whitelist and their formats.
var playbackSubtitleCodecs = map[string]string{
	"subrip": "srt", "srt": "srt", "ass": "ass", "ssa": "ssa", "webvtt": "webvtt", "mov_text": "mov_text",
	"hdmv_pgs_subtitle": "pgs", "dvd_subtitle": "vobsub", "dvb_subtitle": "dvb", "eia_608": "eia_608", "text": "text",
	"microdvd": "microdvd",
}

// External subtitle extensions and their formats. ".sub" is absent: it is
// MicroDVD text or VobSub data and only its content can tell.
var playbackSidecarSubtitles = map[string]string{
	"srt": "srt", "ass": "ass", "ssa": "ssa", "vtt": "webvtt", "webvtt": "webvtt", "ttml": "ttml", "dfxp": "ttml",
	"smi": "sami", "sami": "sami", "idx": "vobsub", "sup": "pgs",
}

// External audio extensions with exactly one codec. mka, m4a, ogg, oga and
// wav may hold several codecs and are absent until probed: a WAV file is a
// RIFF container whose PCM sample format (pcm_s16le, pcm_s24le, pcm_f32le,
// ...) or non-PCM codec only the probe can name. Reporting a bare "pcm"
// before the probe and "pcm_s16le" after it named one file two ways; the
// probe name is what embedded PCM streams report, and a declared "pcm"
// still covers every PCM sample format (supportedCodec).
var playbackSidecarAudio = map[string]string{
	"aac": "aac", "ac3": "ac3", "eac3": "eac3", "ec3": "eac3", "dts": "dts", "dtshd": "dts",
	"thd": "truehd", "truehd": "truehd", "mlp": "mlp", "flac": "flac", "alac": "alac",
	"opus": "opus", "mp3": "mp3",
}

// ContainerFromContentType maps a stored media content type to the
// container token clients declare. Unknown types yield "".
func ContainerFromContentType(contentType string) string { return playbackContainerTypes[contentType] }

// NormalizeClientCapabilities validates a declaration and maps aliases to
// canonical tokens. Lists are deduplicated; empty lists declare nothing.
// More than ClientCapabilityListMax entries in a list, or a token that is
// not 1 to ClientCapabilityTokenMax characters of [a-z0-9_.-] in any case,
// is ErrInvalid: the documented contract of the server's own API.
func NormalizeClientCapabilities(c ClientCapabilities) (ClientCapabilities, error) {
	out, _, err := readCapabilities(c, normalizeCapabilityList)
	return out, err
}

// ReadProfileCapabilities is NormalizeClientCapabilities for the lists of an
// upstream device profile, which a third-party client builds on its own:
// each list is read up to DeviceProfileListMax distinct tokens instead of
// refused, and unread counts the entries left over in all lists. An
// unreadable token among the read entries still makes the declaration
// unreadable (ErrInvalid).
func ReadProfileCapabilities(c ClientCapabilities) (ClientCapabilities, int, error) {
	return readCapabilities(c, readCapabilityList)
}

// readCapabilities checks the bit rate ceiling and reads every list with
// read, summing the entries it left unread.
func readCapabilities(c ClientCapabilities, read func([]string, map[string]string) ([]string, int, error)) (ClientCapabilities, int, error) {
	if c.MaxBitrate < 0 || c.MaxBitrate > ClientCapabilityBitrateMax {
		return ClientCapabilities{}, 0, ErrInvalid
	}
	out := ClientCapabilities{MaxBitrate: c.MaxBitrate}
	unread := 0
	for _, list := range []struct {
		values  []string
		aliases map[string]string
		out     *[]string
	}{
		{c.Containers, playbackContainerAliases, &out.Containers},
		{c.VideoCodecs, playbackVideoAliases, &out.VideoCodecs},
		{c.AudioCodecs, playbackAudioAliases, &out.AudioCodecs},
		{c.SubtitleFormats, playbackSubtitleAliases, &out.SubtitleFormats},
	} {
		tokens, left, err := read(list.values, list.aliases)
		if err != nil {
			return ClientCapabilities{}, 0, err
		}
		*list.out, unread = tokens, unread+left
	}
	return out, unread, nil
}

// capabilityToken canonicalizes one declared token: lower case, 1 to
// ClientCapabilityTokenMax characters of [a-z0-9_.-], aliases mapped. False
// when the token cannot be read.
func capabilityToken(value string, aliases map[string]string) (string, bool) {
	token := strings.ToLower(value)
	if len(token) < 1 || len(token) > ClientCapabilityTokenMax {
		return "", false
	}
	for _, r := range token {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return "", false
		}
	}
	if alias, ok := aliases[token]; ok {
		token = alias
	}
	return token, true
}

// normalizeCapabilityList reads a list of the server's own API: more than
// ClientCapabilityListMax raw entries or an unreadable token is ErrInvalid.
// It never leaves an entry unread.
func normalizeCapabilityList(values []string, aliases map[string]string) ([]string, int, error) {
	if len(values) > ClientCapabilityListMax {
		return nil, 0, ErrInvalid
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		token, ok := capabilityToken(value, aliases)
		if !ok {
			return nil, 0, ErrInvalid
		}
		if !slices.Contains(out, token) {
			out = append(out, token)
		}
	}
	return out, 0, nil
}

// readCapabilityList reads a device profile list: the first
// DeviceProfileListMax distinct tokens in declared order, and how many
// entries after them it left unread. Duplicates and aliases of a read token
// take no place. An unreadable token among the read entries makes the list
// unreadable (ErrInvalid); the entries after the bound are not checked.
// The work is bounded by len(values) times DeviceProfileListMax.
func readCapabilityList(values []string, aliases map[string]string) ([]string, int, error) {
	out := make([]string, 0, min(len(values), DeviceProfileListMax))
	for i, value := range values {
		token, ok := capabilityToken(value, aliases)
		if ok && slices.Contains(out, token) {
			continue
		}
		if len(out) == DeviceProfileListMax {
			return out, len(values) - i, nil
		}
		if !ok {
			return nil, 0, ErrInvalid
		}
		out = append(out, token)
	}
	return out, 0, nil
}

// BuildPlaybackSource projects a stored record. It never fails: a record
// without usable probe metadata becomes an unprobed source.
func BuildPlaybackSource(r PlaybackSourceRecord) PlaybackSource {
	var meta MediaMetadata
	if r.Metadata != nil {
		meta = *r.Metadata
	}
	s := PlaybackSource{ID: r.ID, ContentType: r.ContentType, Container: ContainerFromContentType(r.ContentType),
		Probed: r.Metadata != nil, Version: VersionLabelsFromProbe(meta, r.FileName),
		Video: []PlaybackVideoTrack{}, Audio: []PlaybackAudioTrack{}, Subtitles: []PlaybackSubtitleTrack{}, External: []PlaybackExternalTrack{}}
	s.SizeBytes = r.ScanSize
	s.Primary = r.Primary
	if r.Layout != nil && ValidContainerLayout(r.Layout.Layout) {
		s.Layout = r.Layout.Layout
		s.LayoutHints = LayoutHints(r.Layout.Layout)
	}
	if s.Probed {
		if meta.Format.SizeBytes != nil {
			s.SizeBytes = meta.Format.SizeBytes
		}
		s.DurationMicros = meta.Format.DurationMicros
		s.BitRate = meta.Format.BitRate
		if s.BitRate == nil {
			s.BitRate = averageBitRate(s.SizeBytes, s.DurationMicros)
		}
		primary := primaryVideoStream(meta)
		for _, stream := range meta.Streams {
			switch stream.Kind {
			case "video":
				if stream.Video == nil || stream.Codec != nil && versionImageCodecs[*stream.Codec] {
					continue
				}
				v := stream.Video
				detail := streamDetail(meta.Matroska, stream.Index)
				track := PlaybackVideoTrack{Index: stream.Index, Codec: playbackText(stream.Codec), Profile: playbackText(stream.Profile), Level: v.Level,
					Width: v.Width, Height: v.Height, FrameRate: v.AverageFrameRate, BitRate: stream.BitRate, Default: playbackFlag(stream.Default),
					Primary: primary != nil && primary.Index == stream.Index, AverageFrameRate: v.AverageFrameRate, RealFrameRate: v.FrameRate}
				if track.FrameRate == nil {
					track.FrameRate = v.FrameRate
				}
				mergeVideoDetail(&track, *v, detail)
				s.Video = append(s.Video, track)
			case "audio":
				track := PlaybackAudioTrack{Index: stream.Index, Codec: playbackText(stream.Codec), Profile: playbackText(stream.Profile),
					Language: playbackText(stream.Language), BitRate: stream.BitRate, Default: playbackFlag(stream.Default), Forced: playbackFlag(stream.Forced),
					Title: streamLabel(stream, meta.Matroska), Commentary: playbackFlag(stream.Comment),
					VisualImpaired: playbackFlag(stream.VisualImpaired) || playbackFlag(stream.Descriptions)}
				if a := stream.Audio; a != nil {
					track.Channels, track.ChannelLayout, track.SampleRate, track.Atmos = a.Channels, playbackText(a.ChannelLayout), a.SampleRate, playbackFlag(a.Atmos)
					track.BitDepth = a.BitsPerRawSample
					if track.BitDepth == nil {
						track.BitDepth = a.BitsPerSample
					}
				}
				mergeAudioDetail(&track, streamDetail(meta.Matroska, stream.Index))
				s.Audio = append(s.Audio, track)
			case "subtitle":
				codec := playbackText(stream.Codec)
				_, text := ExtractableSubtitleCodecs[codec]
				_, bitmap := ExtractableBitmapSubtitleCodecs[codec]
				charset := ""
				if embeddedTextSubtitles[codec] {
					charset = EmbeddedTextCharset
				}
				s.Subtitles = append(s.Subtitles, PlaybackSubtitleTrack{Index: stream.Index, Codec: codec, Format: playbackSubtitleCodecs[codec],
					Language: playbackText(stream.Language), Default: playbackFlag(stream.Default), Forced: playbackFlag(stream.Forced),
					SDH: playbackFlag(stream.HearingImpaired) || playbackFlag(stream.Captions), Charset: charset, Title: streamLabel(stream, meta.Matroska), Extractable: (text || bitmap) && IsMatroskaMetadata(meta),
					OCRSource: OCRSubtitleCodecs[codec] && IsMatroskaMetadata(meta)})
			}
		}
		s.Attachments = playbackAttachments(meta)
		s.Chapters = playbackChapters(meta)
	}
	s.External = playbackExternalTracks(r.Sidecars)
	return s
}

// playbackExternalTracks lists the sidecar rows as external tracks. The
// ".sub" half of an ".idx" pair is delivered through its ".idx" track and is
// left out; an unpaired ".sub" stays a track of its own.
func playbackExternalTracks(sidecars []SidecarTrackRecord) []PlaybackExternalTrack {
	paired := make(map[string]bool)
	for _, sidecar := range sidecars {
		if sidecar.PairedTrackID != "" && sidecar.Track.Format == "idx" {
			paired[sidecar.PairedTrackID] = true
		}
	}
	tracks := make([]PlaybackExternalTrack, 0, len(sidecars))
	for _, sidecar := range sidecars {
		if paired[sidecar.ID] && sidecar.Track.Format == "sub" {
			continue
		}
		t := sidecar.Track
		track := PlaybackExternalTrack{ID: sidecar.ID, Kind: t.Kind, Format: t.Format, Language: t.Language, Languages: t.Languages,
			Title: t.Title, Forced: t.Forced, SDH: t.SDH, Default: t.Default, Commentary: t.Commentary, Charset: sidecar.Charset, SizeBytes: sidecar.Size,
			ProbeState: sidecar.Probe.State, PairedTrackID: sidecar.PairedTrackID,
			CharsetState: SidecarCharsetState(t.Kind, t.Format, sidecar.SubtitleKind, sidecar.Charset, sidecar.Inspected || sidecar.Fingerprint != nil)}
		if track.ProbeState == "" {
			track.ProbeState = InitialSidecarProbeState(t.Kind, t.Format)
		}
		track.Codec = externalTrackCodec(sidecar)
		track.OCRSource = ExternalOCRSource(t.Kind, t.Format, sidecar.PairedTrackID)
		if sidecar.Probe.State == SidecarProbeReady {
			f := sidecar.Probe.Facts
			track.DurationMicros = f.DurationMicros
			if t.Kind == SidecarKindAudio {
				track.Profile, track.Channels, track.ChannelLayout = f.Profile, f.Channels, f.ChannelLayout
				track.SampleRate, track.BitRate, track.Atmos = f.SampleRate, f.BitRate, SidecarAtmos(f.Codec, f.Profile)
			}
		}
		tracks = append(tracks, track)
	}
	return tracks
}

// ExternalOCRSource reports whether subtitle OCR reads an external track: a
// ".sup" PGS stream, or a VobSub ".idx" whose ".sub" data file is paired
// with it (the decoder needs both halves). An unpaired ".idx" or ".sub",
// text subtitles and audio are not.
func ExternalOCRSource(kind, format, pairedTrackID string) bool {
	return kind == SidecarKindSubtitle && (format == "sup" || format == "idx" && pairedTrackID != "")
}

// externalTrackCodec prefers the probed codec over the extension. A ".sub"
// is named by its content kind; text subtitles keep their extension format.
func externalTrackCodec(sidecar SidecarTrackRecord) string {
	t := sidecar.Track
	probed := ""
	if sidecar.Probe.State == SidecarProbeReady {
		probed = sidecar.Probe.Facts.Codec
	}
	if t.Kind == SidecarKindAudio {
		if probed != "" {
			return probed
		}
		return playbackSidecarAudio[t.Format]
	}
	if t.Format == "sub" {
		switch {
		case sidecar.SubtitleKind != "":
			return sidecar.SubtitleKind
		case probed != "":
			return playbackSubtitleCodecs[probed]
		}
		return ""
	}
	if probed != "" && playbackSubtitleCodecs[probed] != "" {
		return playbackSubtitleCodecs[probed]
	}
	return playbackSidecarSubtitles[t.Format]
}

func streamDetail(m *MediaMatroska, index int) *MediaStreamDetail {
	if m == nil {
		return nil
	}
	for i := range m.StreamDetails {
		if m.StreamDetails[i].Index == index {
			return &m.StreamDetails[i]
		}
	}
	return nil
}

// mergeVideoDetail applies the merge rule: ffprobe is the primary source and
// MediaInfo only fills what ffprobe did not state.
func mergeVideoDetail(track *PlaybackVideoTrack, v MediaVideo, d *MediaStreamDetail) {
	if hdr, known, dv := probeHDR(v); known {
		for _, h := range hdr {
			track.HDR = append(track.HDR, string(h))
		}
		track.DolbyVisionProfile = dv
	}
	if v.DolbyVision != nil {
		track.DolbyVisionLevel = v.DolbyVision.Level
		if track.DolbyVisionProfile == nil {
			track.DolbyVisionProfile = v.DolbyVision.Profile
		}
	}
	if d == nil {
		return
	}
	for _, h := range d.HDR {
		if !slices.Contains(track.HDR, h) {
			track.HDR = append(track.HDR, h)
		}
	}
	if track.DolbyVisionProfile == nil {
		track.DolbyVisionProfile = d.DolbyVisionProfile
	}
	if track.DolbyVisionLevel == nil {
		track.DolbyVisionLevel = d.DolbyVisionLevel
	}
	if track.Profile == "" {
		track.Profile = d.FormatProfile
	}
}

func mergeAudioDetail(track *PlaybackAudioTrack, d *MediaStreamDetail) {
	add := func(name string) {
		if !slices.Contains(track.Features, name) {
			track.Features = append(track.Features, name)
		}
	}
	if track.Atmos || track.Profile == "Dolby TrueHD + Dolby Atmos" || track.Profile == "Dolby Digital Plus + Dolby Atmos" {
		add(AudioFeatureAtmos)
	}
	if track.Codec == "truehd" {
		add(AudioFeatureTrueHD)
	}
	if track.Codec == "dts" {
		switch {
		case strings.HasSuffix(track.Profile, "DTS:X"):
			add(AudioFeatureDTSX)
			add(AudioFeatureDTSHD)
		case track.Profile == "DTS-HD MA":
			add(AudioFeatureDTSHD)
		}
	}
	if d != nil {
		for _, f := range d.AudioFeatures {
			add(f)
		}
		if track.Profile == "" {
			track.Profile = d.FormatProfile
		}
	}
	if slices.Contains(track.Features, AudioFeatureAtmos) {
		track.Atmos = true
	}
}

// playbackChapters lists the chapters ffprobe found, which fix the start
// times. Titles come from the MediaInfo supplement when it lists as many
// chapters at the same positions; a file whose chapters only MediaInfo
// listed uses the supplement's list. Chapters with an unknown start are
// skipped, and the indices are 0-based list positions.
func playbackChapters(meta MediaMetadata) []PlaybackChapter {
	var named []MediaNamedChapter
	if meta.Matroska != nil {
		named = meta.Matroska.Chapters
	}
	var out []PlaybackChapter
	for _, c := range meta.Chapters {
		if c.StartMicros != nil {
			out = append(out, PlaybackChapter{StartMicros: *c.StartMicros})
		}
	}
	if len(out) == 0 {
		for _, c := range named {
			out = append(out, PlaybackChapter{StartMicros: c.StartMicros, Title: c.Title})
		}
	} else if len(named) == len(out) {
		for i := range out {
			// MediaInfo prints milliseconds; ffprobe keeps finer ticks.
			if d := out[i].StartMicros - named[i].StartMicros; d < -1000 || d > 1000 {
				for j := range out {
					out[j].Title = ""
				}
				break
			}
			out[i].Title = named[i].Title
		}
	}
	for i := range out {
		out[i].Index = i
	}
	return out
}

// streamLabel is the display title of a stream. Precedence: the title tag
// ffprobe read from the stream itself (any container), then the Matroska
// track name from the MediaInfo supplement, which only fills a missing one.
func streamLabel(stream MediaStream, m *MediaMatroska) string {
	if stream.Title != nil && *stream.Title != "" {
		return *stream.Title
	}
	return streamTitle(m, stream.Index)
}

func streamTitle(m *MediaMatroska, index int) string {
	if m == nil {
		return ""
	}
	for _, t := range m.StreamTitles {
		if t.Index == index {
			return t.Title
		}
	}
	return ""
}

// playbackAttachments pairs the supplement's attachments with the probe's
// attachment streams by position when both list the same number.
func playbackAttachments(meta MediaMetadata) []PlaybackAttachment {
	if meta.Matroska == nil || len(meta.Matroska.Attachments) == 0 {
		return nil
	}
	var streams []int
	for _, stream := range meta.Streams {
		if stream.Kind == "attachment" {
			streams = append(streams, stream.Index)
		}
	}
	out := make([]PlaybackAttachment, 0, len(meta.Matroska.Attachments))
	for i, a := range meta.Matroska.Attachments {
		attachment := PlaybackAttachment{ID: a.ID, FileName: a.FileName, Font: a.Font}
		if len(streams) == len(meta.Matroska.Attachments) {
			index := streams[i]
			attachment.StreamIndex = &index
		}
		out = append(out, attachment)
	}
	return out
}

// averageBitRate derives bits per second from size and duration when the
// container did not state a bit rate. Both must be known and positive.
func averageBitRate(size, durationMicros *int64) *int64 {
	if size == nil || durationMicros == nil || *size <= 0 || *durationMicros <= 0 {
		return nil
	}
	rate := new(big.Int).Mul(big.NewInt(*size), big.NewInt(8_000_000))
	rate.Quo(rate, big.NewInt(*durationMicros))
	if !rate.IsInt64() || rate.Int64() < 1 {
		return nil
	}
	value := rate.Int64()
	return &value
}

func playbackText(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func playbackFlag(v *bool) bool { return v != nil && *v }

// DecideDirectPlay reports whether the client can play the source as it is
// and, if not, every reason in a fixed order: container, source_not_probed,
// video codec, audio codec, bit rate. It never proposes a conversion.
//
// An unprobed source is never confirmed: its codecs are unknown, so the
// verdict is false with source_not_probed (plus container_unsupported when
// the stored container already rules it out). The primary video stream must
// be declared; when the source has audio, at least one embedded audio stream
// must be declared. A declared MaxBitrate is exceeded only when the known bit
// rate is strictly greater; an unknown bit rate is not reported.
//
// A multi-part version (G21.1) is direct playable only when every part is;
// its reasons are the union over the parts, in the same order.
func DecideDirectPlay(caps ClientCapabilities, source PlaybackSource) (bool, []string) {
	if len(source.Parts) > 1 {
		seen := map[string]bool{}
		for _, part := range source.Parts {
			single := part.PlaybackSource
			single.Parts = nil
			_, reasons := DecideDirectPlay(caps, single)
			for _, r := range reasons {
				seen[r] = true
			}
		}
		reasons := make([]string, 0, len(seen))
		for _, r := range directPlayReasonOrder {
			if seen[r] {
				reasons = append(reasons, r)
			}
		}
		return len(reasons) == 0, reasons
	}
	caps, err := NormalizeClientCapabilities(caps)
	if err != nil {
		caps = ClientCapabilities{}
	}
	reasons := make([]string, 0, 4)
	if source.Container == "" || !slices.Contains(caps.Containers, source.Container) {
		reasons = append(reasons, PlaybackReasonContainer)
	}
	if !source.Probed {
		return false, append(reasons, PlaybackReasonSourceNotProbe)
	}
	for _, video := range source.Video {
		if video.Primary && !supportedCodec(caps.VideoCodecs, video.Codec) {
			reasons = append(reasons, PlaybackReasonVideoCodec)
		}
	}
	if len(source.Audio) > 0 && !slices.ContainsFunc(source.Audio, func(a PlaybackAudioTrack) bool { return supportedCodec(caps.AudioCodecs, a.Codec) }) {
		reasons = append(reasons, PlaybackReasonAudioCodec)
	}
	if BitrateExceedsClient(caps.MaxBitrate, source) {
		reasons = append(reasons, PlaybackReasonBitrate)
	}
	return len(reasons) == 0, reasons
}

// directPlayReasonOrder is the fixed order DecideDirectPlay reports in.
var directPlayReasonOrder = []string{PlaybackReasonContainer, PlaybackReasonSourceNotProbe, PlaybackReasonVideoCodec, PlaybackReasonAudioCodec, PlaybackReasonBitrate}

// supportedCodec matches a canonical codec. A declared "pcm" covers every
// PCM sample format; an unknown codec is never supported.
func supportedCodec(declared []string, codec string) bool {
	if codec == "" {
		return false
	}
	return slices.Contains(declared, codec) || strings.HasPrefix(codec, "pcm") && slices.Contains(declared, "pcm")
}

// CheckPlayback combines DecideDirectPlay with a per-track report of every
// audio and subtitle track, embedded or external, the client cannot read.
// Unsupported tracks never change the source verdict.
func CheckPlayback(caps ClientCapabilities, source PlaybackSource) PlaybackDecision {
	ok, reasons := DecideDirectPlay(caps, source)
	caps, err := NormalizeClientCapabilities(caps)
	if err != nil {
		caps = ClientCapabilities{}
	}
	d := PlaybackDecision{SourceID: source.ID, DirectPlay: ok, Reasons: reasons, Tracks: []PlaybackTrackDecision{}}
	if !ok {
		d.Code = PlaybackUnsupportedCode
	}
	for _, a := range source.Audio {
		index := a.Index
		d.Tracks = append(d.Tracks, trackDecision(SidecarKindAudio, &index, supportedCodec(caps.AudioCodecs, a.Codec), PlaybackReasonAudioCodec))
	}
	for _, s := range source.Subtitles {
		index := s.Index
		d.Tracks = append(d.Tracks, trackDecision(SidecarKindSubtitle, &index, s.Format != "" && slices.Contains(caps.SubtitleFormats, s.Format), PlaybackReasonSubtitleFormat))
	}
	for _, e := range source.External {
		decision := PlaybackTrackDecision{Kind: e.Kind, ID: e.ID, External: true}
		switch {
		case e.Codec == "":
			decision.Reason = PlaybackReasonTrackNotProbed
		case e.Kind == SidecarKindSubtitle:
			decision.Supported = slices.Contains(caps.SubtitleFormats, e.Codec)
			decision.Reason = PlaybackReasonSubtitleFormat
		default:
			decision.Supported = supportedCodec(caps.AudioCodecs, e.Codec)
			decision.Reason = PlaybackReasonAudioCodec
		}
		if decision.Supported {
			decision.Reason = ""
		} else {
			decision.Code = PlaybackUnsupportedCode
		}
		d.Tracks = append(d.Tracks, decision)
	}
	return d
}

func trackDecision(kind string, index *int, supported bool, reason string) PlaybackTrackDecision {
	d := PlaybackTrackDecision{Kind: kind, Index: index, Supported: supported}
	if !supported {
		d.Code, d.Reason = PlaybackUnsupportedCode, reason
	}
	return d
}
