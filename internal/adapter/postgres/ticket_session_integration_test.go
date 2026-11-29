package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/domain"
)

// TestTicketSessionIntegration covers the session lookup of compatibility
// delivery tickets (ADR 0015): by session ID, with exactly the checks of
// the token lookup (revocation, expiry, disabled and deleted users, a live
// share), only for native sessions of users that are no share guests; it
// returns the stored token digest the ticket key derives from, never writes,
// and TouchSession records the use only when it is due.
func TestTicketSessionIntegration(t *testing.T) {
	f := newJobFixture(t)
	viewer := createAccount(t, f.ctx, f.s, f.a, "ticket-viewer")
	if _, err := f.s.SetNativeAccess(f.ctx, f.a, viewer.ID, true); err != nil {
		t.Fatal(err)
	}
	group, err := f.s.CreateUserGroup(f.ctx, f.a, "ticket-group")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.AddUserGroupMember(f.ctx, f.a, group.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}
	login := func(name string) domain.SessionGrant {
		t.Helper()
		creds, err := f.s.Credentials(f.ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		grant, err := f.s.CommitLogin(f.ctx, nativeLoginInput(creds, nativeTestClient))
		if err != nil {
			t.Fatal(err)
		}
		return grant
	}
	native := login("ticket-viewer")
	read := func(sessionID string) (*time.Time, string) {
		t.Helper()
		var seen *time.Time
		var ip *string
		if err := f.s.Pool.QueryRow(f.ctx, `SELECT last_seen_at,last_ip FROM sessions WHERE id=$1::uuid`, sessionID).Scan(&seen, &ip); err != nil {
			t.Fatal(err)
		}
		if ip == nil {
			return seen, ""
		}
		return seen, *ip
	}

	ts, err := f.s.TicketSession(f.ctx, native.Session.ID)
	if err != nil {
		t.Fatalf("live native session: %v", err)
	}
	version, err := f.s.ClientControlVersion(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := access.Principal{UserID: viewer.ID, SessionID: native.Session.ID, Kind: access.ClientNative, Locale: viewer.Locale}
	if ts.Principal != want || ts.TokenDigest != sha256.Sum256([]byte(native.Token)) || ts.Version != version || !ts.TouchDue {
		t.Fatalf("ticket session %+v (touch due %v, version %d)", ts.Principal, ts.TouchDue, ts.Version)
	}
	if c := ts.Client; c.DeviceID != nativeTestClient.DeviceID || c.Name != nativeTestClient.Name || c.Version != nativeTestClient.Version ||
		c.DeviceName != nativeTestClient.Device || c.IssuedAt.IsZero() || len(c.Groups) != 1 || c.Groups[0] != group.ID {
		t.Fatalf("client labels %+v", c)
	}
	// The lookup never writes; the token lookup of the same session agrees.
	if seen, _ := read(native.Session.ID); seen != nil {
		t.Fatal("TicketSession recorded use")
	}
	p, client, _, err := f.s.AuthenticateClient(f.ctx, native.Token, "")
	if err != nil || p != ts.Principal || client.DeviceID != ts.Client.DeviceID || !client.IssuedAt.Equal(ts.Client.IssuedAt) {
		t.Fatalf("token lookup %+v %+v %v", p, client, err)
	}
	if _, err := f.s.Pool.Exec(f.ctx, `UPDATE sessions SET last_seen_at=NULL,last_ip=NULL WHERE id=$1::uuid`, native.Session.ID); err != nil {
		t.Fatal(err)
	}

	// TouchSession records the use and address, at most once per interval.
	f.s.TouchSession(f.ctx, native.Session.ID, "::ffff:192.0.2.7")
	first, ip := read(native.Session.ID)
	if first == nil || ip != "192.0.2.7" {
		t.Fatalf("touch not recorded: %v %q", first, ip)
	}
	if ts, err = f.s.TicketSession(f.ctx, native.Session.ID); err != nil || ts.TouchDue {
		t.Fatalf("fresh touch still due: %v %v", ts.TouchDue, err)
	}
	f.s.TouchSession(f.ctx, native.Session.ID, "2001:db8::1")
	if again, ip := read(native.Session.ID); !again.Equal(*first) || ip != "192.0.2.7" {
		t.Fatalf("throttled touch was written: %v %q", again, ip)
	}
	if _, err := f.s.Pool.Exec(f.ctx, `UPDATE sessions SET last_seen_at=last_seen_at-interval '61 seconds' WHERE id=$1::uuid`, native.Session.ID); err != nil {
		t.Fatal(err)
	}
	if ts, err = f.s.TicketSession(f.ctx, native.Session.ID); err != nil || !ts.TouchDue {
		t.Fatalf("stale touch not due: %v %v", ts.TouchDue, err)
	}
	f.s.TouchSession(f.ctx, native.Session.ID, "2001:db8::1")
	if later, ip := read(native.Session.ID); !later.After(*first) || ip != "2001:db8::1" {
		t.Fatalf("due touch not recorded: %v %q", later, ip)
	}
	// Malformed identifiers are no session and write nothing.
	f.s.TouchSession(f.ctx, "x", "192.0.2.9")

	// Every session the token lookup refuses, and every session that is not
	// a native one of an ordinary user, is unauthenticated.
	refused := func(name, sessionID string) {
		t.Helper()
		if ts, err := f.s.TicketSession(f.ctx, sessionID); !errors.Is(err, domain.ErrUnauthenticated) || ts.Principal.UserID != "" || ts.TokenDigest != ([32]byte{}) {
			t.Fatalf("%s: %+v %v", name, ts.Principal, err)
		}
	}
	web := accountLogin(t, f.ctx, f.s, "ticket-viewer")
	refused("web session", web.Session.ID)
	for name, statement := range map[string]string{
		"revoked": `UPDATE sessions SET revoked_at=now() WHERE id=$1::uuid`,
		"expired": `UPDATE sessions SET expires_at=now()-interval '1 second' WHERE id=$1::uuid`,
	} {
		grant := login("ticket-viewer")
		if _, err := f.s.TicketSession(f.ctx, grant.Session.ID); err != nil {
			t.Fatalf("%s control: %v", name, err)
		}
		if _, err := f.s.Pool.Exec(f.ctx, statement, grant.Session.ID); err != nil {
			t.Fatal(err)
		}
		refused(name, grant.Session.ID)
	}
	for name, statement := range map[string]string{
		"disabled user": `UPDATE users SET disabled=true WHERE id=$1::uuid`,
		"deleted user":  `UPDATE users SET deleted_at=now() WHERE id=$1::uuid`,
	} {
		user := createAccount(t, f.ctx, f.s, f.a, "ticket-"+name[:7])
		if _, err := f.s.SetNativeAccess(f.ctx, f.a, user.ID, true); err != nil {
			t.Fatal(err)
		}
		grant := login(user.Name)
		if _, err := f.s.TicketSession(f.ctx, grant.Session.ID); err != nil {
			t.Fatalf("%s control: %v", name, err)
		}
		if _, err := f.s.Pool.Exec(f.ctx, statement, user.ID); err != nil {
			t.Fatal(err)
		}
		refused(name, grant.Session.ID)
	}
	share, err := f.s.CreateShare(f.ctx, f.a, domain.ShareInput{LibraryID: f.registration.Library.ID, ExpiresAt: time.Now().Add(time.Hour), MaxStreams: 1, AllowPlayback: true})
	if err != nil {
		t.Fatal(err)
	}
	guest, err := f.s.RedeemShare(f.ctx, domain.ShareRedemption{Token: share.Token, Native: true, Client: domain.NativeClient{Name: "Guest Player", DeviceID: "guest-device"}, MaxSessions: 4, SessionTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if p, err := f.s.Authenticate(f.ctx, guest.Token); err != nil || p.ShareID == "" || p.Kind != access.ClientNative {
		t.Fatalf("guest control: %+v %v", p, err)
	}
	refused("share guest", guest.Session.ID)
	refused("unknown session", "00000000-0000-4000-8000-0000000000a1")
	refused("all-zero session", "00000000-0000-0000-0000-000000000000")
	if _, err := f.s.TicketSession(f.ctx, native.Session.ID); err != nil {
		t.Fatalf("live session after the refusals: %v", err)
	}

	// A malformed identifier never reaches the database: a store whose pool
	// is closed still answers it as unauthenticated, not as unavailable.
	closed, err := Open(f.ctx, f.s.Pool.Config().ConnString(), 2)
	if err != nil {
		t.Fatal(err)
	}
	closed.Pool.Close()
	for _, id := range []string{"", "x", "AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE", "aaaaaaaabbbb4ccc8dddeeeeeeeeeeee", native.Session.ID + " "} {
		if _, err := closed.TicketSession(f.ctx, id); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("malformed id %q: %v", id, err)
		}
	}
	if _, err := closed.TicketSession(f.ctx, native.Session.ID); !errors.Is(err, domain.ErrDatabase) {
		t.Fatalf("closed pool: %v", err)
	}
	// Touching is best effort: a due touch that fails is not reported.
	if _, err := f.s.Pool.Exec(f.ctx, `UPDATE sessions SET last_seen_at=last_seen_at-interval '61 seconds' WHERE id=$1::uuid`, native.Session.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	f.s.TouchSession(ctx, native.Session.ID, "192.0.2.10")
	if _, ip := read(native.Session.ID); ip != "2001:db8::1" {
		t.Fatalf("a canceled touch was written: %q", ip)
	}
}
