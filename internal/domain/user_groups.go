package domain

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// User groups (G47.4): named sets of users that client control rules can
// be scoped to (scopeKind user_group). Only administrators manage them.
// docs/client-control.md describes the model and what deleting a group or a
// user does to its rules and memberships.

// ErrUserGroupInUse refuses deleting a group a client control rule is
// scoped to (409 user_group_in_use): dropping it from the rule would
// silently change who the rule applies to.
var ErrUserGroupInUse = errors.New("user group in use")

const (
	// UserGroupNameMax bounds a group name in bytes.
	UserGroupNameMax = 128
	// UserGroupsMax bounds the number of groups.
	UserGroupsMax = 1000
	// UserGroupMembersMax bounds the members of one group.
	UserGroupMembersMax = 10000
)

// UserGroup is one group. Members is filled only when one group is read,
// sorted by user ID.
type UserGroup struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	MemberCount int       `json:"memberCount"`
	Members     []string  `json:"members,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// NormalizeUserGroupName trims surrounding white space.
func NormalizeUserGroupName(name string) string { return strings.TrimSpace(name) }

// ValidUserGroupName accepts a trimmed, non-empty name of at most
// UserGroupNameMax bytes without control characters.
func ValidUserGroupName(name string) bool {
	return name != "" && len(name) <= UserGroupNameMax && utf8.ValidString(name) && name == strings.TrimSpace(name) &&
		strings.IndexFunc(name, unicode.IsControl) < 0
}
