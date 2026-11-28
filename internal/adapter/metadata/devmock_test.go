package metadata

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/outbound"
)

// TestDevMockServesEveryMethodWithoutNetwork is G45.5 debug_mock_external:
// while the mock is on, every provider method is answered by the built-in
// responses through the adapter's own validation, and the upstream fetch is never
// called; once off, the upstream fetch is used again and nothing the mock
// answered is served from the upstream cache.
func TestDevMockServesEveryMethodWithoutNetwork(t *testing.T) {
	c := testMovieClient(t)
	var upstream atomic.Int64
	c.fetch = func(context.Context, string, int64) (outbound.Response, error) {
		upstream.Add(1)
		return outbound.Response{}, outbound.ErrUnavailable
	}
	var on atomic.Bool
	c.UseDevMock(on.Load)
	ctx := context.Background()
	if _, err := c.Movie(ctx, 7, "en-US"); !errors.Is(err, ErrUnavailable) || upstream.Load() != 1 {
		t.Fatalf("mock off must use the upstream fetch: %v calls=%d", err, upstream.Load())
	}
	on.Store(true)
	// The startup key check never trusts the mock: a bad key must still
	// fail it while the mock is on.
	if err := c.ValidateCredentials(ctx); err == nil || upstream.Load() != 2 {
		t.Fatalf("credentials check used the mock: %v calls=%d", err, upstream.Load())
	}
	movie, err := c.Movie(ctx, 7, "en-US")
	if err != nil || movie.ProviderID != 7 || !strings.HasPrefix(movie.Title, "Jelee Mock Movie") {
		t.Fatalf("movie: %+v %v", movie, err)
	}
	movies, err := c.SearchMovies(ctx, domain.MovieSearchInput{Query: "anything", Language: "en-US"})
	if err != nil || len(movies) != 1 {
		t.Fatalf("movie search: %+v %v", movies, err)
	}
	series, err := c.Series(ctx, 9, "ja-JP")
	if err != nil || series.ProviderID != 9 {
		t.Fatalf("series: %+v %v", series, err)
	}
	if found, err := c.SearchSeries(ctx, domain.SeriesSearchInput{Query: "anything", Language: "en-US"}); err != nil || len(found) != 1 {
		t.Fatalf("series search: %+v %v", found, err)
	}
	season, err := c.Season(ctx, 9, 1, "en-US")
	if err != nil || len(season.Episodes) != 2 || season.SeasonNumber != 1 {
		t.Fatalf("season: %+v %v", season, err)
	}
	if episode, err := c.Episode(ctx, 9, 1, 2, "en-US"); err != nil || episode.EpisodeNumber != 2 {
		t.Fatalf("episode: %+v %v", episode, err)
	}
	if matches, err := c.FindByExternalID(ctx, domain.ExternalSourceIMDb, "tt0000001", "en-US"); err != nil || len(matches.Movies) != 1 || len(matches.Series) != 1 {
		t.Fatalf("find: %+v %v", matches, err)
	}
	images, err := c.Images(ctx, "movie", 7, []string{"en"})
	if err != nil || len(images.Candidates) != 2 || images.Candidates[0].URL != "https://image.tmdb.org/t/p/original/jelee-mock-poster.png" {
		t.Fatalf("images: %+v %v", images, err)
	}
	for _, episode := range []int32{0, 3} {
		if value, err := c.EpisodeImages(ctx, 9, 1, episode, []string{"en"}); err != nil || len(value.Candidates) != 1 {
			t.Fatalf("episode images %d: %+v %v", episode, value, err)
		}
	}
	if _, err := c.Episode(ctx, 9, 1, 0, "en-US"); err == nil {
		t.Fatal("invalid episode accepted by the mock")
	}
	if upstream.Load() != 2 {
		t.Fatalf("mock reached the upstream fetch: %d", upstream.Load())
	}
	// Off again: the upstream adapter answers, and its cache never saw the
	// mock's movie.
	on.Store(false)
	if _, err := c.Movie(ctx, 7, "en-US"); !errors.Is(err, ErrUnavailable) || upstream.Load() != 3 {
		t.Fatalf("mock answer outlived the toggle: %v calls=%d", err, upstream.Load())
	}
}

func TestDevMockFetchRefusesOtherHosts(t *testing.T) {
	if _, err := devMockFetch(context.Background(), "https://example.com/3/movie/1", 1<<20); !errors.Is(err, outbound.ErrDenied) {
		t.Fatalf("other host: %v", err)
	}
	r, err := devMockFetch(context.Background(), "https://api.themoviedb.org/3/collection/1", 1<<20)
	if err != nil || r.Status != 404 {
		t.Fatalf("unknown path: %+v %v", r, err)
	}
	if _, err := devMockFetch(context.Background(), "https://api.themoviedb.org/3/movie/1", 8); !errors.Is(err, outbound.ErrTooLarge) {
		t.Fatalf("size bound: %v", err)
	}
}
