package postgres

import (
	"context"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/jackc/pgx/v5"
)

// User groups (G47.4): named sets of users client control rules can be
// scoped to. Administrators manage them in authorized, audited
// transactions. The request gate reads a user's groups with the session
// lookup (authenticate), so membership changes need no policy version bump
// and take effect on the next request.

const userGroupColumns = `g.id::text,g.name,(SELECT count(*) FROM user_group_members m WHERE m.group_id=g.id)::int,g.created_at,g.updated_at`

func scanUserGroup(row pgx.Row) (domain.UserGroup, error) {
	var g domain.UserGroup
	if err := row.Scan(&g.ID, &g.Name, &g.MemberCount, &g.CreatedAt, &g.UpdatedAt); err != nil {
		return g, storageError(err) // a missing row is ErrNotFound
	}
	g.CreatedAt, g.UpdatedAt = g.CreatedAt.UTC(), g.UpdatedAt.UTC()
	return g, nil
}

func userGroupInTransaction(ctx context.Context, tx pgx.Tx, id string, lock bool) (domain.UserGroup, error) {
	if !domain.ValidID(id) {
		return domain.UserGroup{}, domain.ErrNotFound
	}
	query := `SELECT ` + userGroupColumns + ` FROM user_groups g WHERE g.id=$1::uuid`
	if lock {
		query += ` FOR UPDATE`
	}
	return scanUserGroup(tx.QueryRow(ctx, query, id))
}

func auditUserGroup(ctx context.Context, tx pgx.Tx, actor domain.Actor, event, id string, before, after any) error {
	return appendAudit(ctx, tx, AuditEntry{Event: event, Actor: actor, TargetID: id, Before: before, After: after})
}

// ListUserGroups lists every group by name. Administrators only.
func (s *Store) ListUserGroups(ctx context.Context, actor domain.Actor) ([]domain.UserGroup, error) {
	tx, _, err := s.authorizedTransaction(ctx, actor, true)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT `+userGroupColumns+` FROM user_groups g ORDER BY lower(g.name),g.id LIMIT $1`, domain.UserGroupsMax)
	if err != nil {
		return nil, storageError(err)
	}
	defer rows.Close()
	groups := make([]domain.UserGroup, 0)
	for rows.Next() {
		g, err := scanUserGroup(rows)
		if err != nil {
			return nil, err
		}
		groups = append(groups, g)
	}
	if err = rows.Err(); err != nil {
		return nil, storageError(err)
	}
	return groups, storageError(tx.Commit(ctx))
}

// GetUserGroup reads one group with its members' user IDs.
func (s *Store) GetUserGroup(ctx context.Context, actor domain.Actor, id string) (domain.UserGroup, error) {
	tx, _, err := s.authorizedTransaction(ctx, actor, true)
	if err != nil {
		return domain.UserGroup{}, err
	}
	defer tx.Rollback(ctx)
	g, err := userGroupInTransaction(ctx, tx, id, false)
	if err != nil {
		return g, err
	}
	if err = tx.QueryRow(ctx, `SELECT ARRAY(SELECT user_id::text FROM user_group_members WHERE group_id=$1::uuid ORDER BY user_id)`, id).Scan(&g.Members); err != nil {
		return g, storageError(err)
	}
	if g.Members == nil {
		g.Members = []string{}
	}
	return g, storageError(tx.Commit(ctx))
}

// CreateUserGroup adds a group; a name another group holds (ignoring case)
// is a conflict.
func (s *Store) CreateUserGroup(ctx context.Context, actor domain.Actor, name string) (domain.UserGroup, error) {
	if !domain.ValidUserGroupName(name) {
		return domain.UserGroup{}, domain.ErrInvalid
	}
	tx, _, err := s.authorizedTransaction(ctx, actor, true)
	if err != nil {
		return domain.UserGroup{}, err
	}
	defer tx.Rollback(ctx)
	// The policy row serializes group changes with rule changes, so a rule
	// is never scoped to a group a concurrent transaction deletes.
	if _, err = lockClientPolicy(ctx, tx); err != nil {
		return domain.UserGroup{}, err
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM user_groups`).Scan(&count); err != nil {
		return domain.UserGroup{}, storageError(err)
	}
	if count >= domain.UserGroupsMax {
		return domain.UserGroup{}, domain.ErrConflict
	}
	var id string
	if err = tx.QueryRow(ctx, `INSERT INTO user_groups(name,created_by) VALUES($1,$2::uuid) RETURNING id::text`, name, nullableID(actor.UserID)).Scan(&id); err != nil {
		return domain.UserGroup{}, storageError(err)
	}
	g, err := userGroupInTransaction(ctx, tx, id, false)
	if err != nil {
		return g, err
	}
	if err = auditUserGroup(ctx, tx, actor, "user_group.created", g.ID, nil, map[string]any{"name": g.Name}); err != nil {
		return domain.UserGroup{}, err
	}
	return g, storageError(tx.Commit(ctx))
}

// RenameUserGroup changes a group's name; the same name is a no-op.
func (s *Store) RenameUserGroup(ctx context.Context, actor domain.Actor, id, name string) (domain.UserGroup, error) {
	if !domain.ValidUserGroupName(name) {
		return domain.UserGroup{}, domain.ErrInvalid
	}
	tx, _, err := s.authorizedTransaction(ctx, actor, true)
	if err != nil {
		return domain.UserGroup{}, err
	}
	defer tx.Rollback(ctx)
	old, err := userGroupInTransaction(ctx, tx, id, true)
	if err != nil {
		return old, err
	}
	if old.Name == name {
		return old, storageError(tx.Commit(ctx))
	}
	if _, err = tx.Exec(ctx, `UPDATE user_groups SET name=$2,updated_at=now() WHERE id=$1::uuid`, id, name); err != nil {
		return domain.UserGroup{}, storageError(err)
	}
	g, err := userGroupInTransaction(ctx, tx, id, false)
	if err != nil {
		return g, err
	}
	if err = auditUserGroup(ctx, tx, actor, "user_group.renamed", id, map[string]any{"name": old.Name}, map[string]any{"name": g.Name}); err != nil {
		return domain.UserGroup{}, err
	}
	return g, storageError(tx.Commit(ctx))
}

// DeleteUserGroup removes a group and its memberships. A group a client
// rule (enabled or not) is scoped to is refused with ErrUserGroupInUse:
// the administrator edits or deletes those rules first.
func (s *Store) DeleteUserGroup(ctx context.Context, actor domain.Actor, id string) error {
	tx, _, err := s.authorizedTransaction(ctx, actor, true)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = lockClientPolicy(ctx, tx); err != nil {
		return err
	}
	old, err := userGroupInTransaction(ctx, tx, id, true)
	if err != nil {
		return err
	}
	var rules []string
	if err = tx.QueryRow(ctx, `SELECT ARRAY(SELECT id::text FROM client_rules WHERE scope_kind='user_group' AND $1=ANY(scope_values) ORDER BY id)`, id).Scan(&rules); err != nil {
		return storageError(err)
	}
	if len(rules) > 0 {
		return domain.ErrUserGroupInUse
	}
	var members []string
	if err = tx.QueryRow(ctx, `SELECT ARRAY(SELECT user_id::text FROM user_group_members WHERE group_id=$1::uuid ORDER BY user_id)`, id).Scan(&members); err != nil {
		return storageError(err)
	}
	if _, err = tx.Exec(ctx, `DELETE FROM user_groups WHERE id=$1::uuid`, id); err != nil {
		return storageError(err)
	}
	if err = auditUserGroup(ctx, tx, actor, "user_group.deleted", id, map[string]any{"name": old.Name, "members": members}, nil); err != nil {
		return err
	}
	return storageError(tx.Commit(ctx))
}

// AddUserGroupMember adds a live (not deleted), non-guest account to a
// group. Adding a member twice is a no-op without audit.
func (s *Store) AddUserGroupMember(ctx context.Context, actor domain.Actor, groupID, userID string) (domain.UserGroup, error) {
	tx, _, err := s.authorizedTransaction(ctx, actor, true)
	if err != nil {
		return domain.UserGroup{}, err
	}
	defer tx.Rollback(ctx)
	g, err := userGroupInTransaction(ctx, tx, groupID, true)
	if err != nil {
		return g, err
	}
	if !domain.ValidID(userID) {
		return domain.UserGroup{}, domain.ErrNotFound
	}
	var live bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1::uuid AND deleted_at IS NULL AND share_id IS NULL FOR SHARE)`, userID).Scan(&live); err != nil {
		return domain.UserGroup{}, storageError(err)
	}
	if !live {
		return domain.UserGroup{}, domain.ErrNotFound
	}
	if g.MemberCount >= domain.UserGroupMembersMax {
		return domain.UserGroup{}, domain.ErrConflict
	}
	tag, err := tx.Exec(ctx, `INSERT INTO user_group_members(user_id,group_id) VALUES($1::uuid,$2::uuid) ON CONFLICT DO NOTHING`, userID, groupID)
	if err != nil {
		return domain.UserGroup{}, storageError(err)
	}
	if tag.RowsAffected() > 0 {
		if err = auditUserGroup(ctx, tx, actor, "user_group.member_added", groupID, nil, map[string]any{"userId": userID}); err != nil {
			return domain.UserGroup{}, err
		}
		if g, err = userGroupInTransaction(ctx, tx, groupID, false); err != nil {
			return g, err
		}
	}
	return g, storageError(tx.Commit(ctx))
}

// RemoveUserGroupMember removes a member; a user who is not a member is a
// no-op without audit. A missing group is ErrNotFound.
func (s *Store) RemoveUserGroupMember(ctx context.Context, actor domain.Actor, groupID, userID string) (domain.UserGroup, error) {
	tx, _, err := s.authorizedTransaction(ctx, actor, true)
	if err != nil {
		return domain.UserGroup{}, err
	}
	defer tx.Rollback(ctx)
	g, err := userGroupInTransaction(ctx, tx, groupID, true)
	if err != nil {
		return g, err
	}
	if !domain.ValidID(userID) {
		return domain.UserGroup{}, domain.ErrNotFound
	}
	tag, err := tx.Exec(ctx, `DELETE FROM user_group_members WHERE user_id=$1::uuid AND group_id=$2::uuid`, userID, groupID)
	if err != nil {
		return domain.UserGroup{}, storageError(err)
	}
	if tag.RowsAffected() > 0 {
		if err = auditUserGroup(ctx, tx, actor, "user_group.member_removed", groupID, map[string]any{"userId": userID}, nil); err != nil {
			return domain.UserGroup{}, err
		}
		if g, err = userGroupInTransaction(ctx, tx, groupID, false); err != nil {
			return g, err
		}
	}
	return g, storageError(tx.Commit(ctx))
}

// checkClientRuleGroups refuses a rule scoped to a group that does not
// exist. Callers hold the policy row lock, which group deletion also takes.
func checkClientRuleGroups(ctx context.Context, tx pgx.Tx, in domain.ClientRuleInput) error {
	if in.ScopeKind != "user_group" {
		return nil
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM user_groups WHERE id=ANY($1::uuid[])`, in.ScopeValues).Scan(&n); err != nil {
		return storageError(err)
	}
	if n != len(in.ScopeValues) {
		return domain.ErrInvalid
	}
	return nil
}
