package httpapi

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/adapter/compat"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/config"
)

// ticketSessionStore is implemented by backends that resolve the session a
// compatibility delivery ticket names (ADR 0015): the live native session by
// ID, with the checks of the token lookup, and its last-use record.
type ticketSessionStore interface {
	TicketSession(ctx context.Context, sessionID string) (access.TicketSession, error)
	TouchSession(ctx context.Context, sessionID, ip string)
}

// compatTicketPepperInfo labels the pepper derived from the master key.
const compatTicketPepperInfo = "jelee-compat-ticket-pepper-v1"

// compatTickets enables the compatibility layer's delivery tickets when they
// are switched on (compatDeliveryTickets, default on), the backend can look
// a ticket's session up and the layer delivers media or images; nil
// otherwise, which leaves the layer exactly as it was without tickets.
func (s *Server) compatTickets(cfg config.Config, backend Backend, library *compat.LibraryOptions) *compat.TicketOptions {
	store, ok := backend.(ticketSessionStore)
	if !cfg.CompatTicketsEnabled() || !ok || library == nil || library.Delivery == nil && library.Images == nil {
		return nil
	}
	return &compat.TicketOptions{Pepper: compatTicketPepper(cfg), Now: s.accessNow, Session: s.compatTicketSession(store)}
}

// compatTicketPepper derives the ticket pepper from the master key
// (JELEE_WEBHOOK_MASTER_KEY, shared with webhooks and two-factor secrets)
// when a valid one is configured; nil otherwise, which keys tickets with a
// fixed label (ADR 0015). The key bytes are cleared after use.
func compatTicketPepper(cfg config.Config) []byte {
	key, err := cfg.Webhooks.Key()
	if err != nil {
		return nil
	}
	defer clear(key)
	pepper, err := hkdf.Key(sha256.New, key, nil, compatTicketPepperInfo, sha256.Size)
	if err != nil {
		return nil
	}
	return pepper
}

// compatTicketSession is the session lookup of delivery tickets: the
// store's lookup by session ID, the ticket's MAC checked with the session's
// key, then exactly what the layer's token lookup does for a native
// session: last-use bookkeeping, client control (G47) with the session's
// recorded labels and its token's api_key fingerprint, the request scope of
// the unified filter, the access log identity and the request charge. A
// ticket that does not verify records nothing, not even the session's last
// use, so naming a session ID changes nothing.
func (s *Server) compatTicketSession(store ticketSessionStore) func(context.Context, string, func([32]byte) bool) (access.Principal, error) {
	return func(ctx context.Context, sessionID string, verify func([32]byte) bool) (access.Principal, error) {
		address, _ := ctx.Value(clientAddressKey{}).(string)
		ts, err := store.TicketSession(ctx, sessionID)
		if err != nil {
			return access.Principal{}, err
		}
		p := ts.Principal
		if !verify(ts.TokenDigest) || p.Kind != access.ClientNative || p.ShareID != "" {
			return access.Principal{}, domain.ErrUnauthenticated
		}
		if ts.TouchDue {
			store.TouchSession(ctx, p.SessionID, address)
		}
		var scope clientScope
		if s.clients != nil {
			if req := clientRequestFrom(ctx); req != nil {
				in := gateInput{principal: p, session: ts.Client, version: ts.Version, fingerprint: tokenDigestFingerprint(ts.TokenDigest), authenticated: true}
				if scope, err = s.clients.decide(ctx, req, in); err != nil {
					return access.Principal{}, err
				}
			}
		}
		p.Request = s.requestScope(address, p.Kind, scope)
		requestRecordFrom(ctx).setIdentity(identityFields(p, ts.Client.DeviceID))
		requestRecordFrom(ctx).noteAdministrator(p.Admin)
		// The delivery routes are exempt from the request charge, so this
		// is a no-op there; it keeps the ticket path equal to the token one.
		if limited := s.chargePrincipal(ctx, p, "ticket:"+p.SessionID); limited != nil {
			return access.Principal{}, limited
		}
		return p, nil
	}
}
