package images

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/url"
	"sync"

	"github.com/MoYuanCN/Jelee/internal/platform/outbound"
)

// Developer mode debug_mock_external (G45.5) for remote artwork: while
// enabled reports true, every fetch is answered with one built-in 64x96 PNG
// and no connection is opened; otherwise the real transport is used. The
// verified bytes go through the same sink as a real download, so a slot
// filled while the mock was on keeps that placeholder until it is refreshed
// or deleted (docs/developer-mode.md).

// DevMockPNG returns the built-in placeholder image.
var DevMockPNG = sync.OnceValue(func() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 96))
	for y := range 96 {
		for x := range 64 {
			img.Set(x, y, color.NRGBA{R: uint8(160 + x), G: uint8(40 + y), B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
})

// DevMockTransport wraps transport with the developer mode mock.
func DevMockTransport(transport FetchTransport, enabled func() bool) FetchTransport {
	if transport == nil || enabled == nil {
		return transport
	}
	return devMockTransport{real: transport, enabled: enabled}
}

type devMockTransport struct {
	real    FetchTransport
	enabled func() bool
}

func (t devMockTransport) Stream(ctx context.Context, rawURL string, o outbound.StreamOptions) (*outbound.StreamResponse, error) {
	if !t.enabled() {
		return t.real.Stream(ctx, rawURL, o)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, outbound.ErrDenied
	}
	body := DevMockPNG()
	if int64(len(body)) > o.MaxBytes {
		return nil, outbound.ErrTooLarge
	}
	return &outbound.StreamResponse{Status: 200, ContentType: "image/png", ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}, nil
}
