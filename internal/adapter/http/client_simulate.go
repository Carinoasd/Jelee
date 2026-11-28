package httpapi

import (
	"net/netip"
	"strings"
	"unicode"

	"github.com/MoYuanCN/Jelee/internal/platform/devmode"
)

// Developer mode debug_simulated_clients (G45.5). While the toggle is
// effective, a loopback caller without forwarding headers or an
// authenticated administrator may replace what the client control gate (G47)
// sees with these request headers, to try rules without a real client of
// that kind:
//
//	X-Jelee-Dev-Client-App, X-Jelee-Dev-Client-Version,
//	X-Jelee-Dev-Client-Device-Id, X-Jelee-Dev-Client-Device-Name,
//	X-Jelee-Dev-Client-User-Agent, X-Jelee-Dev-Client-Ip
//
// A simulated value wins over the labels a session recorded at login and over
// the request's own headers and address, for this gate decision only: the
// transport address, the login limiter, audit actors and every other
// subsystem keep the real values. Simulated requests are not recorded as
// known clients, so nothing they claim outlives the session; rule hits are
// recorded as usual (with the simulated values) so the outcome can be read in
// the hit list. Everyone else, and every request outside an effective
// session, is evaluated from the real values; the headers are then ignored.
// Device profiles (codec capabilities) need no simulation: a client declares
// them in each PlaybackInfo request body.
const (
	devClientApp        = "X-Jelee-Dev-Client-App"
	devClientVersion    = "X-Jelee-Dev-Client-Version"
	devClientDeviceID   = "X-Jelee-Dev-Client-Device-Id"
	devClientDeviceName = "X-Jelee-Dev-Client-Device-Name"
	devClientUserAgent  = "X-Jelee-Dev-Client-User-Agent"
	devClientIP         = "X-Jelee-Dev-Client-Ip"
)

// simulatedClient is the outcome of applying the simulation headers.
type simulatedClient struct {
	req       *clientRequest
	labels    clientLabels
	userAgent string
	applied   bool
}

// simulate applies the simulation headers when the toggle is effective and
// the caller may use them; otherwise it returns the inputs unchanged.
func (c *ClientControl) simulate(req *clientRequest, in gateInput, labels clientLabels, userAgent string) simulatedClient {
	out := simulatedClient{req: req, labels: labels, userAgent: userAgent}
	if !c.relaxed(devmode.DebugSimulatedClients) {
		return out
	}
	direct := req.ip.IsLoopback() && !req.proxied
	if !direct && !(in.authenticated && in.principal.Admin) {
		return out
	}
	set := func(name string, target *string) {
		if values := req.header.Values(name); len(values) == 1 {
			if v, ok := simulatedValue(values[0]); ok {
				*target, out.applied = v, true
			}
		}
	}
	set(devClientApp, &out.labels.app)
	set(devClientVersion, &out.labels.version)
	set(devClientDeviceID, &out.labels.deviceID)
	set(devClientDeviceName, &out.labels.deviceName)
	set(devClientUserAgent, &out.userAgent)
	if values := req.header.Values(devClientIP); len(values) == 1 {
		if addr, err := netip.ParseAddr(strings.TrimSpace(values[0])); err == nil {
			copied := *req
			copied.ip = addr.Unmap().WithZone("")
			out.req, out.applied = &copied, true
		}
	}
	return out
}

// simulatedValue accepts at most 256 bytes of printable text.
func simulatedValue(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 256 || strings.ContainsFunc(v, unicode.IsControl) {
		return "", false
	}
	return v, true
}
