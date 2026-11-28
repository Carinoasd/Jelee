BEGIN;
LOCK TABLE client_rules, user_groups, user_group_members IN ACCESS EXCLUSIVE MODE;
-- Schema 114 has neither library nor user group scopes. Dropping a rule
-- with such a scope would silently stop what it hides or refuses, so any
-- such rule (enabled or not) blocks the downgrade; deleting it first is an
-- explicit operator decision. The groups and their memberships have no
-- meaning without those rules and are dropped; their audit records stay.
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM client_rules WHERE scope_kind IN ('user_group','library')) THEN
  RAISE EXCEPTION 'client rules scoped to libraries or user groups prevent downgrade' USING ERRCODE='55000';
 END IF;
END $$;
ALTER TABLE client_rules
 DROP CONSTRAINT client_rules_scope_ids_check,
 DROP CONSTRAINT client_rules_scope_library_check,
 DROP CONSTRAINT client_rules_scope_check,
 ADD CONSTRAINT client_rules_scope_check CHECK(scope_kind IN ('global','user','client_kind'));
DROP TABLE user_group_members;
DROP TABLE user_groups;
COMMIT;
