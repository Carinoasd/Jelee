package httpapi

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/domain"
)

// scopeFixture is two granted libraries with one film each, for the
// library and user group scopes of client control (G47.4).
type scopeFixture struct {
	viewer, viewerID string
	libA, libB       string
	itemA, itemB     string
}

func newScopeFixture(t *testing.T, e *clientControlEnv) scopeFixture {
	t.Helper()
	var f scopeFixture
	f.viewer = e.viewer(t)
	insert := func(query string, args ...any) string {
		t.Helper()
		var id string
		if err := e.store.Pool.QueryRow(e.ctx, query, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	f.viewerID = insert(`SELECT user_id::text FROM sessions ORDER BY created_at DESC LIMIT 1`)
	f.libA = insert(`INSERT INTO libraries(name) VALUES('Scope Films A') RETURNING id::text`)
	f.libB = insert(`INSERT INTO libraries(name) VALUES('Scope Films B') RETURNING id::text`)
	f.itemA = insert(`INSERT INTO items(library_id,title,kind) VALUES($1::uuid,'Scoped Film A Qx7','Movie') RETURNING id::text`, f.libA)
	f.itemB = insert(`INSERT INTO items(library_id,title,kind) VALUES($1::uuid,'Scoped Film B','Movie') RETURNING id::text`, f.libB)
	for _, lib := range []string{f.libA, f.libB} {
		insert(`INSERT INTO library_acl(user_id,library_id) VALUES($1::uuid,$2::uuid) RETURNING user_id::text`, f.viewerID, lib)
	}
	return f
}

func (f scopeFixture) item(id, agent string) ccRequest {
	return ccRequest{method: http.MethodGet, path: "/api/v1/items/" + id, token: f.viewer, userAgent: agent}
}

func (f scopeFixture) compatItem(id, app string) ccRequest {
	return ccRequest{method: http.MethodGet, path: "/compat/Items/" + strings.ReplaceAll(id, "-", ""), token: f.viewer, compat: true, app: app, deviceID: "dev-" + app, userAgent: app + "/1"}
}

func listed(t *testing.T, r ccResponse, ids ...string) []bool {
	t.Helper()
	if r.status != http.StatusOK {
		t.Fatalf("list: %d %s", r.status, r.body)
	}
	out := make([]bool, len(ids))
	for i, id := range ids {
		out[i] = strings.Contains(string(r.body), id) || strings.Contains(string(r.body), strings.ReplaceAll(id, "-", ""))
	}
	return out
}

// G47.4: a library-scoped deny hides its library from matching clients on
// the native API and the compatibility layer, leaves the other library and
// other clients alone, records its hits as restrict_libraries and does not
// count as a blocked request.
func TestClientControlLibraryScopePostgres(t *testing.T) {
	e := newClientControlEnv(t)
	f := newScopeFixture(t, e)
	rule := e.rule(t, map[string]any{"dimension": "user_agent", "match": "prefix", "pattern": "Kiosk", "scopeKind": "library", "scopeValues": []string{f.libA}})
	expect(t, "item in the scoped library", e.do(t, f.item(f.itemA, "Kiosk/1")), http.StatusNotFound, "not_found")
	expect(t, "item in another library", e.do(t, f.item(f.itemB, "Kiosk/1")), http.StatusOK, "")
	expect(t, "other client", e.do(t, f.item(f.itemA, "Player/1")), http.StatusOK, "")
	expect(t, "not refused", e.do(t, ccRequest{method: http.MethodGet, path: "/api/v1/users/me", token: f.viewer, userAgent: "Kiosk/1"}), http.StatusOK, "")
	list := ccRequest{method: http.MethodGet, path: "/api/v1/items?limit=100", token: f.viewer, userAgent: "Kiosk/1"}
	if got := listed(t, e.do(t, list), f.itemA, f.itemB); !slices.Equal(got, []bool{false, true}) {
		t.Fatalf("native list under the rule: %v", got)
	}
	list.userAgent = "Player/1"
	if got := listed(t, e.do(t, list), f.itemA, f.itemB); !slices.Equal(got, []bool{true, true}) {
		t.Fatalf("native list of another client: %v", got)
	}
	// The compatibility layer reads the same filter.
	if r := e.do(t, f.compatItem(f.itemA, "Kiosk")); r.status != http.StatusNotFound || strings.Contains(string(r.body), "Qx7") {
		t.Fatalf("compat item in the scoped library: %d %s", r.status, r.body)
	}
	if r := e.do(t, f.compatItem(f.itemB, "Kiosk")); r.status != http.StatusOK {
		t.Fatalf("compat item in another library: %d %s", r.status, r.body)
	}
	if r := e.do(t, f.compatItem(f.itemA, "Player")); r.status != http.StatusOK {
		t.Fatalf("compat item of another client: %d %s", r.status, r.body)
	}
	compatList := ccRequest{method: http.MethodGet, path: "/compat/Items?Recursive=true", token: f.viewer, compat: true, app: "Kiosk", deviceID: "dev-Kiosk", userAgent: "Kiosk/1"}
	if got := listed(t, e.do(t, compatList), f.itemA, f.itemB); !slices.Equal(got, []bool{false, true}) {
		t.Fatalf("compat list under the rule: %v", got)
	}
	// Hits are restrictions, not blocked requests.
	var hits struct {
		Hits []domain.ClientHitRecord `json:"hits"`
	}
	e.do(t, ccRequest{method: http.MethodGet, path: "/api/v1/client-control/hits?ruleId=" + rule.ID, token: e.admin}).data(t, &hits)
	if len(hits.Hits) == 0 {
		t.Fatal("library-scoped deny recorded no hits")
	}
	for _, h := range hits.Hits {
		if h.Action != "restrict_libraries" || h.Mode != "enforced" {
			t.Fatalf("hit: %+v", h)
		}
	}
	var stats domain.ClientHitStats
	e.do(t, ccRequest{method: http.MethodGet, path: "/api/v1/client-control/stats", token: e.admin}).data(t, &stats)
	if stats.Blocked != 0 {
		t.Fatalf("library-scoped deny counted as blocked: %+v", stats)
	}
	// A higher allow for the client lifts it; administrators are exempt.
	allow := e.rule(t, map[string]any{"dimension": "user_agent", "match": "exact", "pattern": "Kiosk/2", "action": "allow", "priority": 10})
	expect(t, "allowed client", e.do(t, f.item(f.itemA, "Kiosk/2")), http.StatusOK, "")
	e.deleteRule(t, allow.ID)
	admin := f.item(f.itemA, "Kiosk/1")
	admin.token = e.admin
	expect(t, "exempt administrator", e.do(t, admin), http.StatusOK, "")
	// Only deny can be library-scoped.
	expect(t, "library-scoped read_only", e.do(t, ccRequest{method: http.MethodPost, path: "/api/v1/client-control/rules", token: e.admin,
		body: map[string]any{"dimension": "user_agent", "match": "exact", "pattern": "x", "action": "read_only", "scopeKind": "library", "scopeValues": []string{f.libA}, "enabled": true}}), http.StatusBadRequest, "invalid_request")
	e.deleteRule(t, rule.ID)
	expect(t, "rule deleted", e.do(t, f.item(f.itemA, "Kiosk/1")), http.StatusOK, "")
}

// G47.4: a user_group rule applies to the group's members on the native
// API and the compatibility layer, not to other users, and stops applying
// on the next request once the member is removed. Groups are managed
// through their administrator API.
func TestClientControlUserGroupScopePostgres(t *testing.T) {
	e := newClientControlEnv(t)
	f := newScopeFixture(t, e)
	outsider := e.viewer(t)
	expect(t, "viewer manages groups", e.do(t, ccRequest{method: http.MethodPost, path: "/api/v1/user-groups", token: f.viewer, body: map[string]any{"name": "x"}}), http.StatusForbidden, "forbidden")
	created := e.do(t, ccRequest{method: http.MethodPost, path: "/api/v1/user-groups", token: e.admin, body: map[string]any{"name": "  Kids  "}})
	if created.status != http.StatusCreated {
		t.Fatalf("create group: %d %s", created.status, created.body)
	}
	var group domain.UserGroup
	created.data(t, &group)
	if group.Name != "Kids" || group.MemberCount != 0 {
		t.Fatalf("group: %+v", group)
	}
	expect(t, "duplicate name", e.do(t, ccRequest{method: http.MethodPost, path: "/api/v1/user-groups", token: e.admin, body: map[string]any{"name": "KIDS"}}), http.StatusConflict, "conflict")
	members := "/api/v1/user-groups/" + group.ID + "/members/" + f.viewerID
	if r := e.do(t, ccRequest{method: http.MethodPut, path: members, token: e.admin}); r.status != http.StatusOK {
		t.Fatalf("add member: %d %s", r.status, r.body)
	}
	rule := e.rule(t, map[string]any{"dimension": "user_agent", "match": "exact", "pattern": "Kiosk/1", "scopeKind": "user_group", "scopeValues": []string{group.ID}})
	me := func(token string) ccRequest {
		return ccRequest{method: http.MethodGet, path: "/api/v1/users/me", token: token, userAgent: "Kiosk/1"}
	}
	expect(t, "member", e.do(t, me(f.viewer)), http.StatusForbidden, "client_blocked")
	expect(t, "non-member", e.do(t, me(outsider)), http.StatusOK, "")
	if r := e.do(t, ccRequest{method: http.MethodGet, path: "/compat/Users/Me", token: f.viewer, compat: true, app: "Kiosk", deviceID: "dev-Kiosk", userAgent: "Kiosk/1"}); r.status != http.StatusForbidden {
		t.Fatalf("compat member: %d %s", r.status, r.body)
	}
	if r := e.do(t, ccRequest{method: http.MethodGet, path: "/compat/Users/Me", token: outsider, compat: true, app: "Kiosk", deviceID: "dev-Kiosk", userAgent: "Kiosk/1"}); r.status != http.StatusOK {
		t.Fatalf("compat non-member: %d %s", r.status, r.body)
	}
	// A group in use cannot be deleted.
	expect(t, "delete group in use", e.do(t, ccRequest{method: http.MethodDelete, path: "/api/v1/user-groups/" + group.ID, token: e.admin}), http.StatusConflict, "user_group_in_use")
	// A rule naming a group that does not exist is refused.
	expect(t, "rule scoped to a missing group", e.do(t, ccRequest{method: http.MethodPost, path: "/api/v1/client-control/rules", token: e.admin,
		body: map[string]any{"dimension": "user_agent", "match": "exact", "pattern": "x", "action": "deny", "scopeKind": "user_group", "scopeValues": []string{"00000000-0000-4000-8000-000000000009"}, "enabled": true}}), http.StatusBadRequest, "invalid_request")
	// Removing the member takes effect on the next request.
	if r := e.do(t, ccRequest{method: http.MethodDelete, path: members, token: e.admin}); r.status != http.StatusOK {
		t.Fatalf("remove member: %d %s", r.status, r.body)
	}
	expect(t, "removed member", e.do(t, me(f.viewer)), http.StatusOK, "")
	// Rename, read and list.
	renamed := e.do(t, ccRequest{method: http.MethodPatch, path: "/api/v1/user-groups/" + group.ID, token: e.admin, body: map[string]any{"name": "Children"}})
	if renamed.status != http.StatusOK {
		t.Fatalf("rename: %d %s", renamed.status, renamed.body)
	}
	listResp := e.do(t, ccRequest{method: http.MethodGet, path: "/api/v1/user-groups", token: e.admin})
	var list []domain.UserGroup
	listResp.data(t, &list)
	if len(list) != 1 || list[0].Name != "Children" {
		t.Fatalf("list: %s", listResp.body)
	}
	expect(t, "add a missing account", e.do(t, ccRequest{method: http.MethodPut, path: "/api/v1/user-groups/" + group.ID + "/members/00000000-0000-4000-8000-000000000009", token: e.admin}), http.StatusNotFound, "not_found")
	e.deleteRule(t, rule.ID)
	if r := e.do(t, ccRequest{method: http.MethodDelete, path: "/api/v1/user-groups/" + group.ID, token: e.admin}); r.status != http.StatusNoContent {
		t.Fatalf("delete group: %d %s", r.status, r.body)
	}
	for _, event := range []string{"user_group.created", "user_group.renamed", "user_group.member_added", "user_group.member_removed", "user_group.deleted"} {
		if e.count(t, `SELECT count(*) FROM audit_logs WHERE event=$1`, event) != 1 {
			t.Fatalf("%s not audited once", event)
		}
	}
	var raw json.RawMessage
	e.do(t, ccRequest{method: http.MethodGet, path: "/api/v1/user-groups", token: e.admin}).data(t, &raw)
	if string(raw) != "[]" {
		t.Fatalf("groups after delete: %s", raw)
	}
}
