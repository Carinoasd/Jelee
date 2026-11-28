package postgres

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/access"
	"github.com/MoYuanCN/Jelee/internal/domain"
)

// G47.4: user groups, their memberships and the library and user_group
// scopes of client rules in storage.
func TestUserGroupsStorage(t *testing.T) {
	f := newJobFixture(t)
	viewer := contentAccessPrincipal(t, f, "ug-viewer", false)
	member := contentAccessPrincipal(t, f, "ug-member", false)
	audits := func(event string) int {
		return syncCount(t, f, `SELECT count(*) FROM audit_logs WHERE event=$1`, event)
	}

	t.Run("administrators only", func(t *testing.T) {
		if _, err := f.s.ListUserGroups(f.ctx, viewer.actor); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("viewer listed groups: %v", err)
		}
		if _, err := f.s.CreateUserGroup(f.ctx, viewer.actor, "x"); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("viewer created a group: %v", err)
		}
	})

	g, err := f.s.CreateUserGroup(f.ctx, f.a, "Kids")
	if err != nil || g.Name != "Kids" || g.MemberCount != 0 || !domain.ValidID(g.ID) {
		t.Fatalf("create: %+v %v", g, err)
	}
	t.Run("names", func(t *testing.T) {
		if _, err := f.s.CreateUserGroup(f.ctx, f.a, "kids"); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("case-insensitive duplicate: %v", err)
		}
		for _, bad := range []string{"", " padded ", "tab\there", strings.Repeat("a", 129)} {
			if _, err := f.s.CreateUserGroup(f.ctx, f.a, bad); !errors.Is(err, domain.ErrInvalid) {
				t.Errorf("name %q: %v", bad, err)
			}
		}
		other, err := f.s.CreateUserGroup(f.ctx, f.a, "Teens")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.s.RenameUserGroup(f.ctx, f.a, other.ID, "KIDS"); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("rename onto another name: %v", err)
		}
		before := audits("user_group.renamed")
		if r, err := f.s.RenameUserGroup(f.ctx, f.a, other.ID, "Teens"); err != nil || r.Name != "Teens" || audits("user_group.renamed") != before {
			t.Fatalf("unchanged rename: %+v %v", r, err)
		}
		if r, err := f.s.RenameUserGroup(f.ctx, f.a, other.ID, "Teenagers"); err != nil || r.Name != "Teenagers" || audits("user_group.renamed") != before+1 {
			t.Fatalf("rename: %+v %v", r, err)
		}
		list, err := f.s.ListUserGroups(f.ctx, f.a)
		if err != nil || len(list) != 2 || list[0].Name != "Kids" || list[1].Name != "Teenagers" {
			t.Fatalf("list: %+v %v", list, err)
		}
		if err = f.s.DeleteUserGroup(f.ctx, f.a, other.ID); err != nil || audits("user_group.deleted") != 1 {
			t.Fatalf("delete: %v", err)
		}
		if _, err = f.s.GetUserGroup(f.ctx, f.a, other.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("deleted group read: %v", err)
		}
	})

	t.Run("members", func(t *testing.T) {
		v0 := clientVersion(t, f)
		r, err := f.s.AddUserGroupMember(f.ctx, f.a, g.ID, member.principal.UserID)
		if err != nil || r.MemberCount != 1 || audits("user_group.member_added") != 1 {
			t.Fatalf("add: %+v %v", r, err)
		}
		if r, err = f.s.AddUserGroupMember(f.ctx, f.a, g.ID, member.principal.UserID); err != nil || r.MemberCount != 1 || audits("user_group.member_added") != 1 {
			t.Fatalf("add twice: %+v %v", r, err)
		}
		if _, err = f.s.AddUserGroupMember(f.ctx, f.a, g.ID, "00000000-0000-4000-8000-000000000009"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing user: %v", err)
		}
		if _, err = f.s.AddUserGroupMember(f.ctx, f.a, "00000000-0000-4000-8000-000000000009", member.principal.UserID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing group: %v", err)
		}
		read, err := f.s.GetUserGroup(f.ctx, f.a, g.ID)
		if err != nil || !slices.Equal(read.Members, []string{member.principal.UserID}) {
			t.Fatalf("members: %+v %v", read, err)
		}
		// The session lookup reports the groups; no version bump is needed.
		token, err := f.s.Provision(f.ctx, "ug-session", access.ClientNative, false)
		if err != nil {
			t.Fatal(err)
		}
		p, client, _, err := f.s.AuthenticateClient(f.ctx, token, "")
		if err != nil || len(client.Groups) != 0 {
			t.Fatalf("groups of a non-member: %+v %v", client, err)
		}
		if _, err = f.s.AddUserGroupMember(f.ctx, f.a, g.ID, p.UserID); err != nil {
			t.Fatal(err)
		}
		if _, client, _, err = f.s.AuthenticateClient(f.ctx, token, ""); err != nil || !slices.Equal(client.Groups, []string{g.ID}) {
			t.Fatalf("groups of a member: %+v %v", client, err)
		}
		if r, err = f.s.RemoveUserGroupMember(f.ctx, f.a, g.ID, p.UserID); err != nil || r.MemberCount != 1 || audits("user_group.member_removed") != 1 {
			t.Fatalf("remove: %+v %v", r, err)
		}
		if _, err = f.s.RemoveUserGroupMember(f.ctx, f.a, g.ID, p.UserID); err != nil || audits("user_group.member_removed") != 1 {
			t.Fatalf("remove twice: %v", err)
		}
		if clientVersion(t, f) != v0 {
			t.Fatal("membership changes bumped the policy version")
		}
		// Deleting an account drops its memberships for good.
		if _, err = f.s.AddUserGroupMember(f.ctx, f.a, g.ID, p.UserID); err != nil {
			t.Fatal(err)
		}
		if err = f.s.DeleteUser(f.ctx, f.a, p.UserID); err != nil {
			t.Fatal(err)
		}
		if syncCount(t, f, `SELECT count(*) FROM user_group_members WHERE user_id=$1::uuid`, p.UserID) != 0 {
			t.Fatal("deleted account kept its memberships")
		}
		if _, err = f.s.AddUserGroupMember(f.ctx, f.a, g.ID, p.UserID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("deleted account added: %v", err)
		}
		if _, err = f.s.RestoreUser(f.ctx, f.a, p.UserID); err != nil {
			t.Fatal(err)
		}
		if syncCount(t, f, `SELECT count(*) FROM user_group_members WHERE user_id=$1::uuid`, p.UserID) != 0 {
			t.Fatal("restore brought memberships back")
		}
	})

	t.Run("scoped rules", func(t *testing.T) {
		lib := f.registration.Library.ID
		v0 := clientVersion(t, f)
		libRule := clientDenyRule("Kiosk/1")
		libRule.ScopeKind, libRule.ScopeValues = "library", []string{lib}
		r, err := f.s.CreateClientRule(f.ctx, f.a, libRule)
		if err != nil || r.ScopeKind != "library" || !slices.Equal(r.ScopeValues, []string{lib}) || clientVersion(t, f) != v0+1 {
			t.Fatalf("library rule: %+v %v", r, err)
		}
		bad := libRule
		bad.Action = "read_only"
		if _, err = f.s.CreateClientRule(f.ctx, f.a, bad); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("library-scoped read_only stored: %v", err)
		}
		// The storage backstop refuses what the domain check refuses.
		if _, err = f.s.Pool.Exec(f.ctx, `UPDATE client_rules SET action='read_only' WHERE id=$1::uuid`, r.ID); err == nil {
			t.Fatal("library-scoped read_only accepted by the table")
		}
		if _, err = f.s.Pool.Exec(f.ctx, `UPDATE client_rules SET scope_values='{not-an-id}' WHERE id=$1::uuid`, r.ID); err == nil {
			t.Fatal("library scope with a non-ID accepted by the table")
		}
		// Observing keeps the intent deny the scope allows.
		if o, err := f.s.SetClientRuleEnforcing(f.ctx, f.a, r.ID, false); err != nil || o.Action != "observe" || o.Intent != "deny" {
			t.Fatalf("observe library rule: %+v %v", o, err)
		}

		groupRule := clientDenyRule("Kiosk/2")
		groupRule.ScopeKind, groupRule.ScopeValues = "user_group", []string{"00000000-0000-4000-8000-000000000009"}
		if _, err = f.s.CreateClientRule(f.ctx, f.a, groupRule); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("rule scoped to a missing group: %v", err)
		}
		groupRule.ScopeValues = []string{g.ID}
		gr, err := f.s.CreateClientRule(f.ctx, f.a, groupRule)
		if err != nil {
			t.Fatal(err)
		}
		disabled := groupRule
		disabled.Enabled = false
		if _, err = f.s.UpdateClientRule(f.ctx, f.a, gr.ID, disabled); err != nil {
			t.Fatal(err)
		}
		if err = f.s.DeleteUserGroup(f.ctx, f.a, g.ID); !errors.Is(err, domain.ErrUserGroupInUse) {
			t.Fatalf("group deleted while a disabled rule is scoped to it: %v", err)
		}
		if err = f.s.DeleteClientRule(f.ctx, f.a, gr.ID); err != nil {
			t.Fatal(err)
		}
		if err = f.s.DeleteUserGroup(f.ctx, f.a, g.ID); err != nil {
			t.Fatalf("delete unused group: %v", err)
		}
		if syncCount(t, f, `SELECT count(*) FROM user_group_members WHERE group_id=$1::uuid`, g.ID) != 0 {
			t.Fatal("group deletion kept memberships")
		}
		if err = f.s.DeleteClientRule(f.ctx, f.a, r.ID); err != nil {
			t.Fatal(err)
		}
	})
}

// The migration of the library and user group scopes refuses a downgrade
// while a rule uses either scope, drops groups otherwise, and comes back.
func TestUserGroupsMigrationRoundTrip(t *testing.T) {
	f := newJobFixture(t)
	dsn := f.s.Pool.Config().ConnString()
	g, err := f.s.CreateUserGroup(f.ctx, f.a, "Downgrade")
	if err != nil {
		t.Fatal(err)
	}
	in := clientDenyRule("Scoped/1")
	in.ScopeKind, in.ScopeValues = "user_group", []string{g.ID}
	in.Enabled = false
	r, err := f.s.CreateClientRule(f.ctx, f.a, in)
	if err != nil {
		t.Fatal(err)
	}
	want := downgradeAboveMigration(t, f, "client_scope_groups")
	if _, _, err = Migrate(f.ctx, dsn, "down"); err == nil {
		t.Fatal("a group-scoped rule was dropped by a downgrade")
	}
	version, dirty, err := Migrate(f.ctx, dsn, "status")
	if err != nil || version >= want || !dirty {
		t.Fatal("refused downgrade state", version, dirty, err)
	}
	if _, err = f.s.Pool.Exec(f.ctx, `UPDATE schema_migrations SET version=$1,dirty=false`, want); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.Pool.Exec(f.ctx, `DELETE FROM client_rules WHERE id=$1::uuid`, r.ID); err != nil {
		t.Fatal(err)
	}
	if version, dirty, err = Migrate(f.ctx, dsn, "down"); err != nil || dirty || version != want-1 {
		t.Fatalf("downgrade: %d %t %v", version, dirty, err)
	}
	if syncCount(t, f, `SELECT count(*) FROM information_schema.tables WHERE table_schema=current_schema() AND table_name IN ('user_groups','user_group_members')`) != 0 {
		t.Fatal("downgrade left the group tables")
	}
	if _, err = f.s.Pool.Exec(f.ctx, `INSERT INTO client_rules(dimension,match_kind,pattern,action,scope_kind,scope_values) VALUES('user_agent','exact','x','deny','library',ARRAY[$1::text])`, f.registration.Library.ID); err == nil {
		t.Fatal("previous schema accepted a library scope")
	}
	if version, dirty, err = Migrate(f.ctx, dsn, "up"); err != nil || dirty || version != SchemaVersion {
		t.Fatalf("upgrade: %d %t %v", version, dirty, err)
	}
	if err = f.s.Ready(f.ctx); err != nil {
		t.Fatal(err)
	}
	if g, err = f.s.CreateUserGroup(f.ctx, f.a, "Downgrade"); err != nil {
		t.Fatal(err)
	}
	in.ScopeValues = []string{g.ID}
	if _, err = f.s.CreateClientRule(f.ctx, f.a, in); err != nil {
		t.Fatal(err)
	}
}
