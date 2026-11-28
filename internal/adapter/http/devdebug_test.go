package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/config"
	"github.com/MoYuanCN/Jelee/internal/platform/devmode"
)

// devAllController is a controller on the fixture's store and clock that
// wires every catalogued toggle, so a test can switch on the ones the
// fixture's own controller does not list.
func devAllController(t *testing.T, f devFixture) *devmode.Controller {
	t.Helper()
	ctrl, err := devmode.NewController(devmode.ControllerOptions{Store: f.store, Clock: f.clock, Local: devmode.Inputs{EnvFlag: true, ConfigEnabled: true}, Available: devmode.Toggles()})
	if err != nil {
		t.Fatal(err)
	}
	return ctrl
}

type devErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Details struct {
			Developer *struct {
				Error      string   `json:"error"`
				ErrorTypes []string `json:"errorTypes"`
				Stack      string   `json:"stack"`
			} `json:"developer"`
		} `json:"details"`
	} `json:"error"`
}

func decodeDevError(t *testing.T, w *httptest.ResponseRecorder) devErrorEnvelope {
	t.Helper()
	var e devErrorEnvelope
	if w.Code != http.StatusInternalServerError || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Error.Code != "internal_error" {
		t.Fatalf("not an internal_error envelope: %d %s", w.Code, w.Body)
	}
	return e
}

// TestDevModeErrorStacks is G45.5 debug_error_stacks: an internal error
// carries the masked error, its types and a masked stack only while the
// toggle is effective and only for a loopback caller (or an administrator);
// the envelope returns to production at the deadline.
func TestDevModeErrorStacks(t *testing.T) {
	cfg := devConfig(true, true, "")
	f := newDevFixture(t, cfg)
	ctrl := devAllController(t, f)
	// Token "e" makes the session lookup fail with an unclassified error
	// whose text holds a path and a credential.
	failing := devBackend()
	auth := failing.auth
	failing.auth = func(ctx context.Context, token string) (access.Principal, error) {
		if token == strings.Repeat("e", 43) {
			return access.Principal{}, errors.Join(errors.New("open /srv/jelee/secret/db.conf: denied"), errors.New("connect postgres://jelee:hunter2@db.internal/jelee"))
		}
		return auth(ctx, token)
	}
	h := contractRouterWith(t, cfg, failing, slog.New(slog.DiscardHandler), WithDevMode(ctrl))
	send := func(remote string, headers ...string) devErrorEnvelope {
		return decodeDevError(t, devRequest(h, "GET", "/api/v1/users/me", "", "e", remote, headers...))
	}
	if e := send("127.0.0.1:40000"); e.Error.Details.Developer != nil {
		t.Fatal("developer details without a session")
	}
	f.enable(t)
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e := send("127.0.0.1:40000"); e.Error.Details.Developer != nil {
		t.Fatal("developer details without the toggle")
	}
	if _, err := ctrl.SetToggle(context.Background(), devmode.Actor{}, devmode.DebugErrorStacks, true, devmode.Confirmation{}, "test"); !errors.Is(err, devmode.ErrConfirmationNeeded) {
		t.Fatalf("dangerous toggle without confirmation: %v", err)
	}
	if _, err := ctrl.SetToggle(context.Background(), devmode.Actor{}, devmode.DebugErrorStacks, true, devmode.Confirmation{IUnderstand: true}, "test"); err != nil {
		t.Fatal(err)
	}
	e := send("127.0.0.1:40000")
	d := e.Error.Details.Developer
	if d == nil {
		t.Fatal("no developer details for a loopback caller")
	}
	if !strings.Contains(d.Stack, "internal/adapter/http/") || strings.Contains(d.Stack, "/home/") || !strings.Contains(strings.Join(d.ErrorTypes, ","), "*errors.joinError") {
		t.Fatalf("stack or types: %+v", d)
	}
	if strings.Contains(d.Error, "/srv/jelee") || strings.Contains(d.Error, "hunter2") || !strings.Contains(d.Error, "[path]") || !strings.Contains(d.Error, "denied") {
		t.Fatalf("error text not masked: %q", d.Error)
	}
	// A remote caller, and a loopback caller behind a proxy, get the
	// production envelope.
	if e := send("192.0.2.10:40000"); e.Error.Details.Developer != nil {
		t.Fatal("developer details for a remote caller")
	}
	if e := send("127.0.0.1:40000", "X-Forwarded-For", "198.51.100.4"); e.Error.Details.Developer != nil {
		t.Fatal("developer details through a proxy")
	}
	f.clock.Advance(time.Hour)
	if e := send("127.0.0.1:40000"); e.Error.Details.Developer != nil {
		t.Fatal("developer details after expiry")
	}
}

// Administrators receive the details from any address; the record decides.
func TestDevModeErrorStacksAdministrator(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		marked, loopback, admin bool
		want                    bool
	}{
		{"not marked", false, true, true, false},
		{"remote viewer", true, false, false, false},
		{"remote administrator", true, false, true, true},
		{"loopback", true, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &requestRecord{}
			if tc.marked {
				rec.markDevStacks(tc.loopback)
			}
			rec.noteAdministrator(tc.admin)
			r := httptest.NewRequest("GET", "/", nil)
			r = r.WithContext(context.WithValue(r.Context(), requestRecordKey{}, rec))
			if got := developerErrorDetails(r, errors.New("x"), nil) != nil; got != tc.want {
				t.Fatalf("details=%v want %v", got, tc.want)
			}
		})
	}
	if developerErrorDetails(httptest.NewRequest("GET", "/", nil), errors.New("x"), nil) != nil {
		t.Fatal("details without a request record")
	}
}

func TestDeveloperTextMasksPathsAndSecrets(t *testing.T) {
	got := maskDeveloperText(`open C:\Users\dev\media\a.mkv; read /var/lib/jelee/x.db failed password=hunter2 dsn postgres://u:p@h/db`)
	for _, leaked := range []string{`C:\Users`, "/var/lib", "hunter2", "u:p@"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("%q leaks %q", got, leaked)
		}
	}
	if long := maskDeveloperText(strings.Repeat("x", 3000)); len(long) > devErrorMax+3 {
		t.Fatalf("unbounded: %d", len(long))
	}
	if got := errorTypes(panicError{value: 42}); len(got) != 1 || got[0] != "panic(int)" {
		t.Fatalf("panic types: %v", got)
	}
}

// simulateBackend authenticates "n" tokens as a viewer and "a" tokens as an
// administrator, both native.
type simulateBackend struct {
	fakeBackend
	store *gateStore
}

func (b *simulateBackend) AuthenticateClient(ctx context.Context, token, _ string) (access.Principal, access.SessionClient, int64, error) {
	v, _ := b.store.ClientControlVersion(ctx)
	p := access.Principal{UserID: userID, SessionID: sessionID, Kind: access.ClientNative}
	switch token {
	case strings.Repeat("n", 43):
	case strings.Repeat("a", 43):
		p.Admin = true
	default:
		return access.Principal{}, access.SessionClient{}, 0, domain.ErrUnauthenticated
	}
	// The session recorded its own labels at login; they normally win.
	return p, access.SessionClient{Name: "RealApp", DeviceID: "real-device", IssuedAt: time.Unix(0, 0)}, v, nil
}

// TestDevModeSimulatedClients is G45.5 debug_simulated_clients: the
// simulation headers replace the labels, user agent and address the client
// control gate evaluates, only while the toggle is effective and only for a
// loopback caller or an administrator; simulated requests are not recorded as
// known clients.
func TestDevModeSimulatedClients(t *testing.T) {
	store := &gateStore{}
	byApp := gateRule("11111111-1111-4111-8111-111111111111", "deny", "SimApp")
	byApp.Dimension = "app_name"
	store.set(1, "allow", byApp, gateRule("22222222-2222-4222-8222-222222222222", "deny", "Bad/1"))
	store.state.Policy.ExemptAdmins = false
	gate := newGate(t, store, nil, ClientControlOptions{})
	f := newDevFixture(t, devConfig(true, true, ""))
	ctrl := devAllController(t, f)
	gate.dev = ctrl
	s := &Server{cfg: validConfig(), backend: &simulateBackend{store: store}, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), clients: gate}
	h := s.boundary(s.authenticate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	send := func(token, remote string, headers ...string) int {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/users/me", nil)
		r.Header.Set("Authorization", "Bearer "+strings.Repeat(token, 43))
		r.Header.Set("User-Agent", "Good/1")
		r.RemoteAddr = remote
		for i := 0; i+1 < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	simulated := []string{devClientUserAgent, "Bad/1", devClientIP, "203.0.113.9"}
	if code := send("n", "127.0.0.1:4000", simulated...); code != http.StatusNoContent {
		t.Fatalf("simulation without a session: %d", code)
	}
	f.enable(t)
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.SetToggle(context.Background(), devmode.Actor{}, devmode.DebugSimulatedClients, true, devmode.Confirmation{}, "test"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		token   string
		remote  string
		headers []string
		want    int
	}{
		// Loopback is exempt by policy; the simulated address removes the
		// exemption and the simulated user agent hits the rule.
		{"loopback simulates agent and address", "n", "127.0.0.1:4000", simulated, http.StatusForbidden},
		{"loopback simulates agent only", "n", "127.0.0.1:4000", []string{devClientUserAgent, "Bad/1"}, http.StatusNoContent},
		// The simulated application wins over the label the session recorded.
		{"loopback simulates application", "n", "127.0.0.1:4000", []string{devClientApp, "SimApp", devClientIP, "203.0.113.9"}, http.StatusForbidden},
		{"remote viewer is ignored", "n", "192.0.2.1:4000", []string{devClientUserAgent, "Bad/1"}, http.StatusNoContent},
		{"proxied loopback is ignored", "n", "127.0.0.1:4000", append([]string{"X-Forwarded-For", "198.51.100.1"}, simulated...), http.StatusNoContent},
		{"remote administrator", "a", "192.0.2.1:4000", []string{devClientUserAgent, "Bad/1"}, http.StatusForbidden},
		{"invalid values are ignored", "a", "192.0.2.1:4000", []string{devClientUserAgent, "Bad/1\x01", devClientIP, "not-an-ip"}, http.StatusNoContent},
	}
	for _, tc := range cases {
		if code := send(tc.token, tc.remote, tc.headers...); code != tc.want {
			t.Errorf("%s: %d want %d", tc.name, code, tc.want)
		}
	}
	if err := gate.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	for _, a := range store.acts {
		if a.UserAgent == "Bad/1" || a.AppName == "SimApp" {
			t.Errorf("simulated client recorded as known: %+v", a)
		}
	}
	hits := len(store.hits)
	store.mu.Unlock()
	if hits == 0 {
		t.Error("simulated rule hits were not recorded")
	}
	// G45.7: at the deadline the headers are ignored again.
	f.clock.Advance(time.Hour)
	if code := send("a", "192.0.2.1:4000", devClientUserAgent, "Bad/1"); code != http.StatusNoContent {
		t.Fatalf("simulation after expiry: %d", code)
	}
}

// TestDevModeDebugTogglesUnreachableInProduction is G45.8 for the debug
// toggles wired here: with a shared session that has every toggle on, a
// production or incomplete configuration never adds developer error details,
// even for a loopback caller.
func TestDevModeDebugTogglesUnreachableInProduction(t *testing.T) {
	capable := newDevFixture(t, devConfig(true, true, "development"))
	capable.enable(t)
	all := devAllController(t, capable)
	if err := all.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, toggle := range []devmode.Toggle{devmode.DebugErrorStacks, devmode.DebugSimulatedClients} {
		if _, err := all.SetToggle(context.Background(), devmode.Actor{}, toggle, true, devmode.Confirmation{IUnderstand: true}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	failing := devBackend()
	failing.auth = func(context.Context, string) (access.Principal, error) { return access.Principal{}, errors.New("boom") }
	for name, cfg := range map[string]config.Config{
		"default":     devConfig(false, false, ""),
		"production":  devConfig(true, true, "production"),
		"flag only":   devConfig(true, false, ""),
		"config only": devConfig(false, true, ""),
	} {
		ctrl := devAllController(t, capable)
		if err := ctrl.Refresh(context.Background()); err != nil || !ctrl.Effective(devmode.DebugErrorStacks) {
			t.Fatal("shared session not loaded", err)
		}
		h := contractRouterWith(t, cfg, failing, slog.New(slog.DiscardHandler), WithDevMode(ctrl))
		if e := decodeDevError(t, devRequest(h, "GET", "/api/v1/users/me", "", "a", "127.0.0.1:40000")); e.Error.Details.Developer != nil {
			t.Fatalf("%s: developer details reachable", name)
		}
	}
}

// TestDevModeSimulatedClientsUnreachableInProduction is G45.8 for
// debug_simulated_clients through the whole server: with a shared session
// that has the toggle on, the simulation headers change the client control
// verdict only on a capable instance; production and incomplete
// configurations evaluate the real client (here exempt as loopback).
func TestDevModeSimulatedClientsUnreachableInProduction(t *testing.T) {
	capable := newDevFixture(t, devConfig(true, true, "development"))
	capable.enable(t)
	owner := devAllController(t, capable)
	if err := owner.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.SetToggle(context.Background(), devmode.Actor{}, devmode.DebugSimulatedClients, true, devmode.Confirmation{}, "test"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		cfg     config.Config
		blocked bool
	}{
		{"capable", devConfig(true, true, "development"), true},
		{"default", devConfig(false, false, ""), false},
		{"production", devConfig(true, true, "production"), false},
		{"flag only", devConfig(true, false, ""), false},
		{"config only", devConfig(false, true, ""), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &gateStore{}
			store.set(1, "allow", gateRule("22222222-2222-4222-8222-222222222222", "deny", "Bad/1"))
			gate := newGate(t, store, nil, ClientControlOptions{})
			ctrl := devAllController(t, capable)
			if err := ctrl.Refresh(context.Background()); err != nil || !ctrl.Effective(devmode.DebugSimulatedClients) {
				t.Fatal("shared session not loaded", err)
			}
			h := contractRouterWith(t, tc.cfg, &simulateBackend{store: store}, slog.New(slog.DiscardHandler), WithClientControl(gate), WithDevMode(ctrl))
			w := devRequest(h, "GET", "/api/v1/users/me", "", "n", "127.0.0.1:40000", devClientUserAgent, "Bad/1", devClientIP, "203.0.113.9")
			if blocked := strings.Contains(w.Body.String(), `"client_blocked"`); blocked != tc.blocked {
				t.Fatalf("blocked=%v want %v: %d %s", blocked, tc.blocked, w.Code, w.Body)
			}
		})
	}
}
