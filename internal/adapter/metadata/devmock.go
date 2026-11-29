package metadata

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"

	"github.com/MoYuanCN/Jelee/internal/platform/outbound"
)

// Developer mode debug_mock_external (G45.5). UseDevMock gives the adapter a
// second, mock instance: the same validation, flights and caches, but its
// fetch answers every request from fixed built-in TMDB responses instead of
// the network. While enabled reports true every public method is served by
// the mock instance; otherwise by the real one. The two instances never share
// a cache, so nothing the mock answered is returned after the toggle or the
// session ends. The mock never opens a connection and needs no quota.
//
// The fixed answers: any search returns one movie or series named
// "Jelee Mock …" with the same ID 1; a movie, series, season or episode of any
// ID answers with that ID; a find by external ID returns that movie and
// series; image lists hold one poster and one backdrop (stills for episodes)
// at /jelee-mock-<kind>.png, which the image fetcher's mock serves.

// UseDevMock connects the mock. It must be called before the adapter serves
// its first request; enabled is consulted on every call.
func (t *TMDB) UseDevMock(enabled func() bool) {
	if t == nil || enabled == nil {
		return
	}
	mock := &TMDB{key: t.key, client: t.client, fetch: devMockFetch, wait: waitRetry, now: t.now,
		seasons: seasonCache{capacity: 16}, images: imageCache{capacity: 16}}
	t.mock.Store(&devMock{enabled: enabled, tmdb: mock})
}

type devMock struct {
	enabled func() bool
	tmdb    *TMDB
}

// mocked returns the mock instance while the mock is enabled, else nil.
func (t *TMDB) mocked() *TMDB {
	m := t.mock.Load()
	if m == nil || !m.enabled() {
		return nil
	}
	return m.tmdb
}

var devMockPath = regexp.MustCompile(`^/3/(?:(authentication)|search/(movie|tv)|(movie|tv)/([0-9]{1,10})(/images)?|tv/([0-9]{1,10})/season/([0-9]{1,5})(?:/episode/([0-9]{1,5}))?(/images)?|find/([A-Za-z0-9]{1,64}))$`)

// devMockFetch answers one TMDB request. Anything it does not know is 404,
// as TMDB itself answers.
func devMockFetch(ctx context.Context, target string, maxBytes int64) (outbound.Response, error) {
	if err := ctx.Err(); err != nil {
		return outbound.Response{}, err
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Host != "api.themoviedb.org" {
		return outbound.Response{}, outbound.ErrDenied
	}
	m := devMockPath.FindStringSubmatch(u.Path)
	if m == nil {
		return devMockJSON(404, map[string]any{"success": false, "status_code": 34}, maxBytes)
	}
	language := u.Query().Get("language")
	movie := func(id int64) map[string]any {
		return map[string]any{"id": id, "title": "Jelee Mock Movie " + strconv.FormatInt(id, 10), "original_title": "Jelee Mock Movie",
			"overview": "Built-in developer mode mock (" + language + ").", "release_date": "2020-01-01"}
	}
	series := func(id int64) map[string]any {
		return map[string]any{"id": id, "name": "Jelee Mock Series " + strconv.FormatInt(id, 10), "original_name": "Jelee Mock Series",
			"overview": "Built-in developer mode mock (" + language + ").", "first_air_date": "2020-01-01"}
	}
	number := func(s string) int64 { n, _ := strconv.ParseInt(s, 10, 32); return n }
	episode := func(show, season, n int64) map[string]any {
		return map[string]any{"id": show*1000000 + season*1000 + n, "show_id": show, "season_number": season, "episode_number": n,
			"name": "Jelee Mock Episode " + strconv.FormatInt(n, 10), "overview": "Built-in developer mode mock.", "air_date": "2020-01-01"}
	}
	image := func(kind string) []any {
		return []any{map[string]any{"iso_639_1": nil, "file_path": "/jelee-mock-" + kind + ".png", "width": 64, "height": 96, "vote_average": 5.0, "vote_count": 1}}
	}
	switch {
	case m[1] != "":
		return devMockJSON(200, map[string]any{"success": true, "status_code": 1}, maxBytes)
	case m[2] == "movie":
		return devMockJSON(200, map[string]any{"page": 1, "results": []any{movie(1)}}, maxBytes)
	case m[2] == "tv":
		return devMockJSON(200, map[string]any{"page": 1, "results": []any{series(1)}}, maxBytes)
	case m[3] != "" && m[5] != "":
		return devMockJSON(200, map[string]any{"id": number(m[4]), "posters": image("poster"), "backdrops": image("backdrop")}, maxBytes)
	case m[3] == "movie":
		return devMockJSON(200, movie(number(m[4])), maxBytes)
	case m[3] == "tv":
		return devMockJSON(200, series(number(m[4])), maxBytes)
	case m[6] != "":
		show, season := number(m[6]), number(m[7])
		switch {
		case m[9] != "" && m[8] != "":
			return devMockJSON(200, map[string]any{"id": show*1000000 + season*1000 + number(m[8]), "stills": image("still")}, maxBytes)
		case m[9] != "":
			return devMockJSON(200, map[string]any{"id": show*1000 + season, "posters": image("poster")}, maxBytes)
		case m[8] != "":
			if number(m[8]) < 1 {
				break
			}
			return devMockJSON(200, episode(show, season, number(m[8])), maxBytes)
		default:
			return devMockJSON(200, map[string]any{"id": show*1000 + season, "show_id": show, "season_number": season, "name": "Jelee Mock Season " + strconv.FormatInt(season, 10),
				"overview": "Built-in developer mode mock.", "air_date": "2020-01-01", "episodes": []any{episode(show, season, 1), episode(show, season, 2)}}, maxBytes)
		}
	case m[10] != "":
		return devMockJSON(200, map[string]any{"movie_results": []any{movie(1)}, "tv_results": []any{series(1)}}, maxBytes)
	}
	return devMockJSON(404, map[string]any{"success": false, "status_code": 34}, maxBytes)
}

func devMockJSON(status int, body any, maxBytes int64) (outbound.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return outbound.Response{}, ErrUnavailable
	}
	if int64(len(data)) > maxBytes {
		return outbound.Response{}, outbound.ErrTooLarge
	}
	return outbound.Response{Status: status, Body: data}, nil
}
