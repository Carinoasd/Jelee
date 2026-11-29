package access

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestPrincipalMustBeCompleteAndServerAssigned(t *testing.T) {
	for _, principal := range []Principal{{}, {UserID: "user"}, {SessionID: "session"}} {
		if _, ok := PrincipalFromContext(WithPrincipal(context.Background(), principal)); ok {
			t.Fatal("incomplete identity was accepted")
		}
	}
	if _, ok := PrincipalFromContext(context.Background()); ok {
		t.Fatal("anonymous context was accepted")
	}
	want := Principal{UserID: "user", SessionID: "session", Kind: ClientNative, Admin: true}
	ctx := WithPrincipal(context.Background(), want)
	got, ok := PrincipalFromContext(ctx)
	if !ok || got != want {
		t.Fatalf("principal = %#v, %v", got, ok)
	}
	got.Kind = ClientWeb
	if original, _ := PrincipalFromContext(ctx); original != want {
		t.Fatal("value read mutated context principal")
	}
}

// A ticket session's token digest never reaches a formatted value.
func TestTicketSessionNeverPrintsTheDigest(t *testing.T) {
	ts := TicketSession{Principal: Principal{UserID: "u", SessionID: "s", Kind: ClientNative}, TouchDue: true}
	for i := range ts.TokenDigest {
		ts.TokenDigest[i] = 0xab
	}
	for _, text := range []string{fmt.Sprint(ts), fmt.Sprintf("%v %+v %#v %s", ts, ts, ts, ts), fmt.Sprint(&ts), fmt.Sprintf("%+v", []TicketSession{ts})} {
		if strings.Contains(strings.ToLower(text), "abab") || strings.Contains(text, "171") || !strings.Contains(text, "session=s") {
			t.Fatalf("formatted ticket session %q", text)
		}
	}
}
