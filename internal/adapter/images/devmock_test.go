package images

import (
	"bytes"
	"context"
	"image/png"
	"sync/atomic"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/platform/outbound"
)

// TestDevMockTransport is G45.5 debug_mock_external for remote artwork:
// while on, a fetch stores the built-in PNG without calling the upstream
// transport; once off, the upstream transport answers again.
func TestDevMockTransport(t *testing.T) {
	upstream := newFakeFetchTransport(func(context.Context, int, string) (*outbound.StreamResponse, error) {
		return okResponse("image/jpeg", fetchJPEG), nil
	})
	var on atomic.Bool
	f := newTestFetcher(t, DevMockTransport(upstream, on.Load), fastFetchOptions())
	sink := &memorySink{}
	on.Store(true)
	for _, request := range []FetchRequest{{Source: FetchSourceTMDB, URL: fetchTMDBURL}, {Source: FetchSourceNFO, URL: fetchNFOURL}} {
		r, err := f.Fetch(context.Background(), request, sink)
		if err != nil || r.Format != "png" || !bytes.Equal(sink.stored[r.Digest], DevMockPNG()) {
			t.Fatalf("mock fetch: %+v %v", r, err)
		}
	}
	if upstream.count() != 0 {
		t.Fatalf("mock reached the upstream transport %d times", upstream.count())
	}
	if img, err := png.Decode(bytes.NewReader(DevMockPNG())); err != nil || img.Bounds().Dx() != 64 || img.Bounds().Dy() != 96 {
		t.Fatalf("placeholder: %v", err)
	}
	on.Store(false)
	if r, err := f.Fetch(context.Background(), FetchRequest{Source: FetchSourceTMDB, URL: fetchTMDBURL}, sink); err != nil || r.Format != "jpeg" || upstream.count() != 1 {
		t.Fatalf("upstream fetch after the mock: %+v %v calls=%d", r, err, upstream.count())
	}
	if _, err := DevMockTransport(upstream, func() bool { return true }).Stream(context.Background(), "https://image.tmdb.org/a.png", outbound.StreamOptions{MaxBytes: 16}); err != outbound.ErrTooLarge {
		t.Fatalf("size bound: %v", err)
	}
	if _, err := DevMockTransport(upstream, func() bool { return true }).Stream(context.Background(), "http://image.tmdb.org/a.png", outbound.StreamOptions{MaxBytes: 1 << 20}); err != outbound.ErrDenied {
		t.Fatalf("plain http: %v", err)
	}
}
