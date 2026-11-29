package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/config"
)

// fakeTicketStore answers the ticket session lookup with one session and
// records the lookups and the last-use bookkeeping.
type fakeTicketStore struct {
	ts      access.TicketSession
	err     error
	lookups []string
	touches []string
}

func (f *fakeTicketStore) TicketSession(_ context.Context, sessionID string) (access.TicketSession, error) {
	f.lookups = append(f.lookups, sessionID)
	if f.err != nil {
		return access.TicketSession{}, f.err
	}
	return f.ts, nil
}

func (f *fakeTicketStore) TouchSession(_ context.Context, sessionID, ip string) {
	f.touches = append(f.touches, sessionID+"@"+ip)
}

// The ticket session lookup hands verify the stored digest and records the
// use, the request scope and the access log identity only for a ticket
// that verified, of a native session of a user that is no share guest.
func TestCompatTicketSessionRecordsOnlyVerifiedTickets(t *testing.T) {
	digest := sha256.Sum256([]byte(strings.Repeat("t", 43)))
	live := access.TicketSession{Principal: access.Principal{UserID: userID, SessionID: sessionID, Kind: access.ClientNative},
		Client: access.SessionClient{DeviceID: "atv-1"}, TokenDigest: digest, TouchDue: true}
	store := &fakeTicketStore{ts: live}
	s := &Server{cfg: validConfig()}
	lookup := s.compatTicketSession(store)
	record := &requestRecord{}
	ctx := context.WithValue(context.WithValue(context.Background(), clientAddressKey{}, "198.51.100.9"), requestRecordKey{}, record)

	if _, err := lookup(ctx, sessionID, func([32]byte) bool { return false }); !errors.Is(err, domain.ErrUnauthenticated) {
		t.Fatalf("forged ticket: %v", err)
	}
	if user, _, _, _ := record.snapshot(); len(store.touches) != 0 || user != "" {
		t.Fatalf("a forged ticket recorded use %v or identity %q", store.touches, user)
	}
	var seen [32]byte
	p, err := lookup(ctx, sessionID, func(d [32]byte) bool { seen = d; return true })
	if err != nil || seen != digest || p.UserID != userID || p.SessionID != sessionID || p.Request == nil || p.Request.IP.String() != "198.51.100.9" || p.Request.Kind != access.ClientNative {
		t.Fatalf("verified ticket: %+v %v", p, err)
	}
	if user, client, device, _ := record.snapshot(); len(store.touches) != 1 || store.touches[0] != sessionID+"@198.51.100.9" || user != userID || client != sessionID || device != "atv-1" {
		t.Fatalf("verified ticket recorded %v, identity %q %q %q", store.touches, user, client, device)
	}
	store.ts.TouchDue = false
	if _, err := lookup(ctx, sessionID, func([32]byte) bool { return true }); err != nil || len(store.touches) != 1 {
		t.Fatalf("touch not due: %v %v", store.touches, err)
	}
	for name, principal := range map[string]access.Principal{
		"web session": {UserID: userID, SessionID: sessionID, Kind: access.ClientWeb},
		"share guest": {UserID: userID, SessionID: sessionID, Kind: access.ClientNative, ShareID: "33333333-3333-4333-8333-333333333333"},
	} {
		store.ts = live
		store.ts.Principal = principal
		if _, err := lookup(ctx, sessionID, func([32]byte) bool { return true }); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	store.err = domain.ErrDatabase
	if _, err := lookup(ctx, sessionID, func([32]byte) bool { t.Fatal("verify called without a session"); return true }); !errors.Is(err, domain.ErrDatabase) {
		t.Fatalf("storage failure: %v", err)
	}
	if len(store.touches) != 1 || len(store.lookups) != 6 {
		t.Fatalf("touches %v lookups %v", store.touches, store.lookups)
	}
}

// The ticket lookup reaches the client control gate exactly like the token
// lookup (ADR 0015, G47): with the session's recorded labels and its
// token's api_key fingerprint, and a restrict_libraries or library-scoped
// deny decision becomes the request scope of the unified filter.
func TestCompatTicketSessionAppliesClientControl(t *testing.T) {
	token := strings.Repeat("t", 43)
	live := access.TicketSession{Principal: access.Principal{UserID: userID, SessionID: sessionID, Kind: access.ClientNative},
		Client: access.SessionClient{Name: "Android TV", DeviceID: "atv-1"}, TokenDigest: sha256.Sum256([]byte(token)), Version: 1}
	lib, other := "55555555-5555-4555-8555-555555555555", "56565656-5656-4656-8656-565656565656"
	device := func(id, action string) domain.ClientRule {
		return domain.ClientRule{ID: id, ClientRuleInput: domain.ClientRuleInput{Dimension: "device_id", Match: "exact", Pattern: "atv-1", Action: action, ScopeKind: "global", Enabled: true}}
	}
	restrict := device("61616161-6161-4161-8161-616161616161", "restrict_libraries")
	restrict.Libraries = []string{other}
	hide := device("62626262-6262-4262-8262-626262626262", "deny")
	hide.ScopeKind, hide.ScopeValues = "library", []string{lib}
	blocked := device("63636363-6363-4363-8363-636363636363", "deny")
	fingerprint := domain.ClientRule{ID: "64646464-6464-4464-8464-646464646464", ClientRuleInput: domain.ClientRuleInput{Dimension: "api_key_fingerprint", Match: "exact",
		Pattern: APIKeyFingerprint(token), Action: "deny", ScopeKind: "global", Enabled: true}}
	otherKey := fingerprint
	otherKey.Pattern = APIKeyFingerprint(strings.Repeat("u", 43))
	for name, c := range map[string]struct {
		rule              *domain.ClientRule
		err               error
		libraries, hidden []string
	}{
		"no rule":              {},
		"token fingerprint":    {rule: &fingerprint, err: domain.ErrClientBlocked},
		"another fingerprint":  {rule: &otherKey},
		"recorded device":      {rule: &blocked, err: domain.ErrClientBlocked},
		"restricted libraries": {rule: &restrict, libraries: []string{other}},
		"library-scoped deny":  {rule: &hide, hidden: []string{lib}},
	} {
		store := &gateStore{}
		if c.rule != nil {
			store.set(1, "allow", *c.rule)
		} else {
			store.set(1, "allow")
		}
		s := &Server{cfg: validConfig(), clients: newGate(t, store, nil, ClientControlOptions{})}
		// The player's request: no credential, its own user agent only.
		r := httptest.NewRequest(http.MethodGet, "http://localhost/compat/Videos/x/stream?static=true", nil)
		r.Header.Set("User-Agent", "ExoPlayerLib/1.11.1")
		ctx := context.WithValue(context.WithValue(context.Background(), clientRequestKey{}, newClientRequest(r)), clientAddressKey{}, "198.51.100.9")
		p, err := s.compatTicketSession(&fakeTicketStore{ts: live})(ctx, sessionID, func([32]byte) bool { return true })
		if !errors.Is(err, c.err) || c.err == nil && err != nil {
			t.Errorf("%s: %v, want %v", name, err, c.err)
			continue
		}
		if c.err != nil {
			continue
		}
		if p.Request == nil || !slices.Equal(p.Request.Libraries, c.libraries) || !slices.Equal(p.Request.HiddenLibraries, c.hidden) || p.Request.IP.String() != "198.51.100.9" {
			t.Errorf("%s: request scope %+v, want libraries %v hidden %v", name, p.Request, c.libraries, c.hidden)
		}
	}
}

// The ticket pepper derives from a valid master key only.
func TestCompatTicketPepper(t *testing.T) {
	cfg := validConfig()
	if compatTicketPepper(cfg) != nil {
		t.Fatal("pepper without a master key")
	}
	cfg.Webhooks.MasterKey = testWebhookMasterKey
	pepper := compatTicketPepper(cfg)
	key, err := cfg.Webhooks.Key()
	if err != nil || len(pepper) != 32 || !bytes.Equal(pepper, compatTicketPepper(cfg)) || bytes.Equal(pepper, key) {
		t.Fatalf("pepper of %d bytes (key error %v)", len(pepper), err)
	}
	cfg.Webhooks.MasterKey = config.MasterKey(strings.Repeat("ab", 32))
	if other := compatTicketPepper(cfg); len(other) != 32 || bytes.Equal(other, pepper) {
		t.Fatal("another master key derived the same pepper")
	}
	cfg.Webhooks.MasterKey = "not a key"
	if compatTicketPepper(cfg) != nil {
		t.Fatal("pepper from an invalid master key")
	}
}
