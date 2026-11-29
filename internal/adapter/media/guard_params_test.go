package media

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode"
)

// keyVariants returns the upstream spelling plus case and separator variants
// that must all be treated as the same parameter.
func keyVariants(name string) []string {
	var snake strings.Builder
	for i, r := range name {
		if i > 0 && unicode.IsUpper(r) {
			snake.WriteByte('_')
		}
		snake.WriteRune(unicode.ToLower(r))
	}
	pascal := strings.ToUpper(name[:1]) + name[1:]
	return []string{name, pascal, strings.ToLower(name), strings.ToUpper(name), snake.String(), strings.ToUpper(snake.String())}
}

func guardQuery(t *testing.T, key, value string) error {
	t.Helper()
	target := "/Videos/id/stream?" + url.QueryEscape(key) + "=" + url.QueryEscape(value)
	return GuardProduction(httptest.NewRequest("GET", target, nil))
}

func guardBody(t *testing.T, contentType, body string) error {
	t.Helper()
	r := httptest.NewRequest("POST", "/Items/id/PlaybackInfo", strings.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	return GuardProduction(r)
}

func TestGuardRejectsEveryTransformParameter(t *testing.T) {
	if len(transformParams) < 40 {
		t.Fatalf("transform parameter list shrank to %d entries", len(transformParams))
	}
	for _, name := range transformParams {
		for _, key := range keyVariants(name) {
			for _, value := range []string{"1", "true", "false", "copy", ""} {
				if err := guardQuery(t, key, value); !errors.Is(err, ErrTranscodeDisabled) {
					t.Errorf("query %s=%q: error=%v", key, value, err)
				}
			}
			if err := guardBody(t, "application/json", `{"`+key+`":1}`); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("json %s: error=%v", key, err)
			}
			if err := guardBody(t, "application/json", `{"Options":[{"`+key+`":null}]}`); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("nested json %s: error=%v", key, err)
			}
			if err := guardBody(t, "application/x-www-form-urlencoded", url.QueryEscape(key)+"=1"); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("form %s: error=%v", key, err)
			}
		}
	}
}

func TestGuardRejectsDisabledDirectSwitches(t *testing.T) {
	for _, name := range directDefaultTrue {
		for _, key := range keyVariants(name) {
			for _, value := range []string{"false", "FALSE", "False", "0", "no"} {
				if err := guardQuery(t, key, value); !errors.Is(err, ErrTranscodeDisabled) {
					t.Errorf("query %s=%s: error=%v", key, value, err)
				}
			}
			if err := guardBody(t, "application/json", `{"`+key+`":false}`); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("json %s=false: error=%v", key, err)
			}
			for _, value := range []string{"true", "TRUE", "True", "1", ""} {
				if err := guardQuery(t, key, value); err != nil {
					t.Errorf("query %s=%q blocked: %v", key, value, err)
				}
			}
			for _, value := range []string{"true", "null"} {
				if err := guardBody(t, "application/json", `{"`+key+`":`+value+`}`); err != nil {
					t.Errorf("json %s=%s blocked: %v", key, value, err)
				}
			}
		}
	}
	for _, key := range keyVariants("static") {
		for _, value := range []string{"false", "FALSE", "0", ""} {
			if err := guardQuery(t, key, value); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("query %s=%q: error=%v", key, value, err)
			}
		}
		for _, body := range []string{`{"` + key + `":false}`, `{"` + key + `":null}`} {
			if err := guardBody(t, "application/json", body); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("json %s: error=%v", body, err)
			}
		}
		for _, value := range []string{"true", "TRUE", "True"} {
			if err := guardQuery(t, key, value); err != nil {
				t.Errorf("query %s=%s blocked: %v", key, value, err)
			}
		}
	}
	for _, key := range keyVariants("enableTranscoding") {
		for _, value := range []string{"true", "TRUE", "1", ""} {
			if err := guardQuery(t, key, value); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("query %s=%q: error=%v", key, value, err)
			}
		}
		if err := guardQuery(t, key, "FALSE"); err != nil {
			t.Errorf("query %s=FALSE blocked: %v", key, err)
		}
	}
}

// TestGuardAcceptsUpstreamDefaultAudioVbrEncoding pins the upstream default
// of the encoder switch enableAudioVbrEncoding: the upstream Kotlin SDK
// 1.8.12 (VideosApi.getVideoStreamUrl) writes it as true into every stream
// URL it builds, and true asks the encoder for nothing. It, an empty value
// and JSON null pass; any other value still asks for the encoder.
func TestGuardAcceptsUpstreamDefaultAudioVbrEncoding(t *testing.T) {
	for _, key := range keyVariants("enableAudioVbrEncoding") {
		for _, value := range []string{"true", "TRUE", "True", "1", ""} {
			if err := guardQuery(t, key, value); err != nil {
				t.Errorf("query %s=%q blocked: %v", key, value, err)
			}
		}
		for _, value := range []string{"true", "null", `"true"`} {
			if err := guardBody(t, "application/json", `{"`+key+`":`+value+`}`); err != nil {
				t.Errorf("json %s=%s blocked: %v", key, value, err)
			}
		}
		if err := guardBody(t, "application/x-www-form-urlencoded", url.QueryEscape(key)+"=true"); err != nil {
			t.Errorf("form %s=true blocked: %v", key, err)
		}
		for _, value := range []string{"false", "FALSE", "0", "no", "x"} {
			if err := guardQuery(t, key, value); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("query %s=%q: error=%v", key, value, err)
			}
		}
		for _, value := range []string{"false", "0", "1", `"no"`, "{}", "[]"} {
			if err := guardBody(t, "application/json", `{"`+key+`":`+value+`}`); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("json %s=%s: error=%v", key, value, err)
			}
		}
		if err := guardBody(t, "application/x-www-form-urlencoded", url.QueryEscape(key)+"=false"); !errors.Is(err, ErrTranscodeDisabled) {
			t.Errorf("form %s=false: error=%v", key, err)
		}
	}
	// The direct play URL the SDK builds for the upstream Android TV client,
	// verbatim: its defaults streamOptions={} and enableAudioVbrEncoding=true
	// follow the caller's members.
	sdk := "/Videos/c000000000004000800000000000000c/stream?container=mkv&static=true&tag=x&mediaSourceId=e000000000004000800000000000000e&streamOptions=%7B%7D&enableAudioVbrEncoding=true"
	for name, guard := range map[string]func(*http.Request) error{"production": GuardProduction, "image": GuardImage, "playback info": GuardPlaybackInfo, "report": GuardPlaybackReport} {
		if err := guard(httptest.NewRequest(http.MethodGet, sdk, nil)); err != nil {
			t.Errorf("%s guard blocks the SDK stream URL: %v", name, err)
		}
	}
	if err := GuardProduction(httptest.NewRequest(http.MethodGet, strings.Replace(sdk, "enableAudioVbrEncoding=true", "enableAudioVbrEncoding=false", 1), nil)); !errors.Is(err, ErrTranscodeDisabled) {
		t.Errorf("SDK stream URL with enableAudioVbrEncoding=false: %v", err)
	}
}

func TestGuardRejectsCodecQualifiedStreamOptions(t *testing.T) {
	for _, name := range streamOptionNames {
		for _, option := range keyVariants(name) {
			for _, codec := range []string{"h264", "HEVC", "aac"} {
				key := codec + "-" + option
				if err := guardQuery(t, key, "x"); !errors.Is(err, ErrTranscodeDisabled) {
					t.Errorf("query %s: error=%v", key, err)
				}
			}
		}
	}
}

func TestGuardRejectsPrefixedFamilies(t *testing.T) {
	for _, name := range []string{"segmentLength", "segmentContainer", "hlsSegmentLength", "dashProfile", "transcodingProtocol", "transcodingContainer", "transcodeSeekInfo", "transcodingMaxAudioChannels"} {
		for _, key := range keyVariants(name) {
			if err := guardQuery(t, key, "x"); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("query %s: error=%v", key, err)
			}
		}
	}
}

func TestGuardSubtitleMethods(t *testing.T) {
	for _, value := range []string{"Encode", "ENCODE", "burnin", "Burn-In", "Hls", "HLS", "Drop", "drop", "0", "3", "4", "Unknown"} {
		if err := guardQuery(t, "SubtitleMethod", value); !errors.Is(err, ErrTranscodeDisabled) {
			t.Errorf("subtitle method %s: error=%v", value, err)
		}
	}
	for _, body := range []string{`{"SubtitleMethod":0}`, `{"SubtitleMethod":3}`, `{"SubtitleMethod":{}}`} {
		if err := guardBody(t, "application/json", body); !errors.Is(err, ErrTranscodeDisabled) {
			t.Errorf("json %s: error=%v", body, err)
		}
	}
	for _, value := range []string{"External", "EXTERNAL", "external", "Embed", "embed", "1", "2"} {
		if err := guardQuery(t, "subtitleMethod", value); err != nil {
			t.Errorf("direct subtitle method %s blocked: %v", value, err)
		}
	}
	for _, body := range []string{`{"SubtitleMethod":1}`, `{"SubtitleMethod":2}`, `{"SubtitleMethod":null}`} {
		if err := guardBody(t, "application/json", body); err != nil {
			t.Errorf("json %s blocked: %v", body, err)
		}
	}
}

func TestGuardAllowsDirectOnlyParameters(t *testing.T) {
	targets := []string{
		"/Videos/id/stream.mkv?Static=true&MediaSourceId=abc&DeviceId=d&PlaySessionId=p&Tag=etag&api_key=k",
		"/Audio/id/stream.flac?static=TRUE&startTimeTicks=0&mediaSourceId=abc",
		"/Videos/id/stream?static=true&AudioStreamIndex=1&SubtitleStreamIndex=2&VideoStreamIndex=0&LiveStreamId=l",
		"/Items/id/PlaybackInfo?UserId=u&StartTimeTicks=0&EnableDirectPlay=true&EnableDirectStream=true&EnableTranscoding=false&AutoOpenLiveStream=false",
		"/Items/id/PlaybackInfo?AllowVideoStreamCopy=true&AllowAudioStreamCopy=true&EnableAutoStreamCopy=true&SubtitleMethod=External",
		"/Audio/id/universal?UserId=u&DeviceId=d&EnableRedirection=true&EnableRemoteMedia=false&Container=flac",
		"/Videos/id/stream?static=true&Context=Static",
	}
	for _, target := range targets {
		if err := GuardProduction(httptest.NewRequest("GET", target, nil)); err != nil {
			t.Errorf("direct request %s blocked: %v", target, err)
		}
	}
	body := `{"UserId":"u","StartTimeTicks":0,"AudioStreamIndex":1,"SubtitleStreamIndex":-1,"MediaSourceId":"m","LiveStreamId":null,` +
		`"EnableDirectPlay":true,"EnableDirectStream":true,"EnableTranscoding":false,"AllowVideoStreamCopy":true,"AllowAudioStreamCopy":true,` +
		`"AutoOpenLiveStream":false,"DeviceProfile":{"Name":"native","TranscodingProfiles":[]}}`
	if err := guardBody(t, "application/json", body); err != nil {
		t.Errorf("direct PlaybackInfo body blocked: %v", err)
	}
}

// TestGuardCoversUpstreamControllerParameters pins, independently of the
// guard's own tables, every transformation parameter accepted by the upstream
// video, audio, dynamic HLS, media info and universal audio controllers, with
// a value that would make upstream transcode, remux or segment.
func TestGuardCoversUpstreamControllerParameters(t *testing.T) {
	for _, query := range []string{
		"static=false", "params=h264%3Baac", "segmentContainer=ts", "segmentLength=6", "minSegments=1",
		"audioCodec=aac", "videoCodec=copy", "subtitleCodec=srt", "enableAutoStreamCopy=false",
		"allowVideoStreamCopy=false", "allowAudioStreamCopy=false", "audioSampleRate=48000", "maxAudioBitDepth=16",
		"audioBitRate=128000", "audioChannels=2", "maxAudioChannels=2", "profile=high", "level=41",
		"framerate=24", "maxFramerate=30", "copyTimestamps=true", "width=1280", "height=720", "maxWidth=1920",
		"maxHeight=1080", "videoBitRate=1000", "subtitleMethod=Encode", "maxRefFrames=4", "maxVideoBitDepth=8",
		"requireAvc=true", "deInterlace=true", "requireNonAnamorphic=true", "transcodingMaxAudioChannels=2",
		"cpuCoreLimit=2", "enableMpegtsM2TsMode=true", "transcodeReasons=ContainerNotSupported",
		"enableAudioVbrEncoding=false", "h264-profile=main", "hevc-level=120", "h264-deinterlace=true",
		"actualSegmentLengthTicks=1", "enableAdaptiveBitrateStreaming=true", "enableSubtitlesInManifest=true",
		"alwaysBurnInSubtitleWhenTranscoding=true", "maxStreamingBitrate=1", "enableDirectPlay=false",
		"enableDirectStream=false", "enableTranscoding=true", "transcodingAudioChannels=2",
		"transcodingContainer=ts", "transcodingProtocol=hls", "maxAudioSampleRate=44100", "breakOnNonKeyFrames=true",
	} {
		for _, form := range []string{query, strings.ToUpper(query), strings.ToLower(query)} {
			if err := GuardProduction(httptest.NewRequest("GET", "/Videos/id/stream?"+form, nil)); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("%s: error=%v", form, err)
			}
		}
	}
}

// GuardImage reads exactly the documented image members as declarations:
// each of them passes there in every spelling, while GuardProduction keeps
// refusing the size members, and every other transformation parameter is
// still refused by GuardImage itself.
func TestImageGuardReadsOnlyImageMembers(t *testing.T) {
	image := func(key, value string) error {
		return GuardImage(httptest.NewRequest("GET", "/Items/id/Images/Primary?"+url.QueryEscape(key)+"="+url.QueryEscape(value), nil))
	}
	sizes := []string{"width", "height", "maxWidth", "maxHeight"}
	for _, name := range []string{"maxWidth", "maxHeight", "width", "height", "fillWidth", "fillHeight", "quality", "format", "tag", "imageIndex", "percentPlayed", "unplayedCount", "blur", "backgroundColor", "foregroundLayer"} {
		for _, key := range keyVariants(name) {
			if err := image(key, "320"); err != nil {
				t.Errorf("image %s: %v", key, err)
			}
		}
	}
	for _, name := range sizes {
		for _, key := range keyVariants(name) {
			if err := guardQuery(t, key, "320"); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("stream %s: %v", key, err)
			}
		}
	}
	for _, name := range transformParams {
		if normalizedSet(sizes)[normalizeKey(name)] {
			continue
		}
		for _, key := range keyVariants(name) {
			if err := image(key, "1"); !errors.Is(err, ErrTranscodeDisabled) {
				t.Errorf("image %s: %v", key, err)
			}
		}
	}
	for _, query := range []string{"static=false", "segmentContainer=ts", "transcodingProtocol=hls", "h264-level=40", "enableDirectStream=false", "protocol=hls"} {
		if err := GuardImage(httptest.NewRequest("GET", "/Items/id/Images/Primary?maxWidth=1&"+query, nil)); !errors.Is(err, ErrTranscodeDisabled) {
			t.Errorf("image %s: %v", query, err)
		}
	}
	if err := GuardImage(httptest.NewRequest("GET", "/Items/id/Images/hls/0", nil)); !errors.Is(err, ErrTranscodeDisabled) {
		t.Errorf("image path segment: %v", err)
	}
}
