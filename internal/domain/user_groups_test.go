package domain

import (
	"slices"
	"strings"
	"testing"
)

// G47.4: the library and user_group scopes take IDs, a library scope only
// denies, and group names are trimmed and bounded.
func TestClientRuleScopesAndGroupNames(t *testing.T) {
	lib, group := "10000000-0000-4000-8000-00000000000a", "20000000-0000-4000-8000-00000000000b"
	rule := func(action, intent, kind string, values ...string) ClientRuleInput {
		return ClientRuleInput{Dimension: "user_agent", Match: "exact", Pattern: "x", Action: action, Intent: intent, ScopeKind: kind, ScopeValues: values}.Normalize()
	}
	for _, in := range []ClientRuleInput{
		rule("deny", "", "library", lib),
		rule("observe", "deny", "library", lib),
		rule("read_only", "", "user_group", group),
		rule("deny", "", "user_group", strings.ToUpper(group), group),
	} {
		if !in.Valid() {
			t.Errorf("refused %+v", in)
		}
	}
	if got := rule("deny", "", "library", strings.ToUpper(lib), lib).ScopeValues; !slices.Equal(got, []string{lib}) {
		t.Errorf("library scope not normalized: %v", got)
	}
	for _, in := range []ClientRuleInput{
		rule("read_only", "", "library", lib),
		rule("allow", "", "library", lib),
		rule("observe", "read_only", "library", lib),
		rule("deny", "", "library", "movies"),
		rule("deny", "", "user_group", "kids"),
		rule("deny", "", "user_group"),
		rule("deny", "", "group", group),
	} {
		if in.Valid() {
			t.Errorf("accepted %+v", in)
		}
	}
	if NormalizeUserGroupName("  Kids \t") != "Kids" || !ValidUserGroupName("Kids") {
		t.Error("group name not trimmed")
	}
	for _, name := range []string{"", " Kids", "a\nb", strings.Repeat("x", UserGroupNameMax+1), "\xff"} {
		if ValidUserGroupName(name) {
			t.Errorf("accepted group name %q", name)
		}
	}
}
