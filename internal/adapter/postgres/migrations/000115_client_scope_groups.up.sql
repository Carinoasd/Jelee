BEGIN;
-- Client control scopes by library and by user group (G47.4).
-- docs/client-control.md describes both.

-- User groups: named sets of users. Only administrators manage them; the
-- request gate reads the groups of the session's user with the session
-- lookup, so a membership change takes effect on the next request. Names
-- are unique regardless of case.
CREATE TABLE user_groups (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 name text NOT NULL CONSTRAINT user_groups_name_check CHECK(octet_length(name) BETWEEN 1 AND 128 AND name=btrim(name) AND name !~ '[[:cntrl:]]'),
 created_by uuid REFERENCES users(id) ON DELETE SET NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX user_groups_name_key ON user_groups(lower(name));

-- Memberships. Deleting a group or purging a user removes them; soft
-- deleting a user removes them in the same transaction (they do not come
-- back on restore). The primary key serves the per-request lookup by user.
CREATE TABLE user_group_members (
 user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 group_id uuid NOT NULL REFERENCES user_groups(id) ON DELETE CASCADE,
 added_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(user_id,group_id)
);
CREATE INDEX user_group_members_group_idx ON user_group_members(group_id,user_id);

-- A library-scoped rule can only deny (or observe/shadow a deny): the gate
-- runs before routing, so it hides the rule's libraries from the request
-- through the unified filter instead of refusing it. Scope values of the
-- user, user_group and library scopes are IDs.
ALTER TABLE client_rules
 DROP CONSTRAINT client_rules_scope_check,
 ADD CONSTRAINT client_rules_scope_check CHECK(scope_kind IN ('global','user','user_group','library','client_kind')),
 ADD CONSTRAINT client_rules_scope_library_check CHECK(scope_kind<>'library' OR COALESCE(intent,action)='deny'),
 ADD CONSTRAINT client_rules_scope_ids_check CHECK(scope_kind NOT IN ('user_group','library') OR array_to_string(scope_values,',') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(,[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})*$');
COMMIT;
