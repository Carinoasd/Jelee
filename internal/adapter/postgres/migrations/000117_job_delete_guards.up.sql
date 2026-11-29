BEGIN;
LOCK TABLE job_inventory,job_directories,job_ignore_exclusions,job_ignore_family_exclusions,job_ignore_family_decisions IN ACCESS EXCLUSIVE MODE;
-- The ignore guards of schema 10 and 15 ran one query per deleted row. A
-- job leaving history removes up to 500000 inventory rows by cascade, and a
-- restarted directory removes its whole earlier observation; neither fitted
-- the job transaction timeout. A deletion is now checked once per statement,
-- against every row it removed. A deletion cascaded from another table's
-- row (pg_trigger_depth()>0) is not checked again: the statement that
-- removed the parent row was, for the same job, or the job row itself is
-- gone and the guards had nothing to protect. Inserts and updates keep the
-- row checks unchanged.
CREATE FUNCTION job_ignore_inventory_frozen_deleted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS(SELECT 1 FROM job_ignore_deleted d JOIN jobs j ON j.id=d.job_id JOIN job_ignore_comparisons c ON c.job_id=j.id) THEN
  RAISE EXCEPTION 'ignore comparison freezes inventory' USING ERRCODE='55000';
 END IF;
 RETURN NULL;
END $$;
CREATE FUNCTION job_ignore_family_inventory_guard_deleted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS(SELECT 1 FROM job_ignore_deleted d JOIN jobs j ON j.id=d.job_id JOIN job_ignore_requests r ON r.job_id=j.id
   WHERE r.mode='jeleeignore-legacy-v1' AND
   (EXISTS(SELECT 1 FROM job_ignore_manifests m WHERE m.job_id=j.id AND (m.frozen OR m.invalidated)) OR
    EXISTS(SELECT 1 FROM job_ignore_legacy_manifests m WHERE m.job_id=j.id AND (m.frozen OR m.invalidated)))) THEN
  RAISE EXCEPTION 'family evidence freezes inventory' USING ERRCODE='55000';
 END IF;
 RETURN NULL;
END $$;
DROP TRIGGER job_ignore_inventory_frozen ON job_inventory;
DROP TRIGGER job_ignore_family_inventory_guard ON job_inventory;
DROP TRIGGER job_ignore_directories_frozen ON job_directories;
DROP TRIGGER job_ignore_family_directories_guard ON job_directories;
DROP TRIGGER job_ignore_exclusions_frozen ON job_ignore_exclusions;
DROP TRIGGER job_ignore_family_exclusions_frozen ON job_ignore_family_exclusions;
DROP TRIGGER job_ignore_family_exclusions_guard ON job_ignore_family_exclusions;
DROP TRIGGER job_ignore_family_decisions_guard ON job_ignore_family_decisions;
CREATE TRIGGER job_ignore_inventory_frozen BEFORE INSERT OR UPDATE ON job_inventory FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen();
CREATE TRIGGER job_ignore_family_inventory_guard BEFORE INSERT OR UPDATE ON job_inventory FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard();
CREATE TRIGGER job_ignore_directories_frozen BEFORE INSERT OR UPDATE ON job_directories FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen();
CREATE TRIGGER job_ignore_family_directories_guard BEFORE INSERT OR UPDATE ON job_directories FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard();
CREATE TRIGGER job_ignore_exclusions_frozen BEFORE INSERT OR UPDATE ON job_ignore_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen();
CREATE TRIGGER job_ignore_family_exclusions_frozen BEFORE INSERT OR UPDATE ON job_ignore_family_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen();
CREATE TRIGGER job_ignore_family_exclusions_guard BEFORE INSERT OR UPDATE ON job_ignore_family_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard();
CREATE TRIGGER job_ignore_family_decisions_guard BEFORE INSERT OR UPDATE ON job_ignore_family_decisions FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard();
CREATE TRIGGER job_ignore_inventory_frozen_delete AFTER DELETE ON job_inventory REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN (pg_trigger_depth()=0) EXECUTE FUNCTION job_ignore_inventory_frozen_deleted();
CREATE TRIGGER job_ignore_family_inventory_guard_delete AFTER DELETE ON job_inventory REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN (pg_trigger_depth()=0) EXECUTE FUNCTION job_ignore_family_inventory_guard_deleted();
CREATE TRIGGER job_ignore_directories_frozen_delete AFTER DELETE ON job_directories REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN (pg_trigger_depth()=0) EXECUTE FUNCTION job_ignore_inventory_frozen_deleted();
CREATE TRIGGER job_ignore_family_directories_guard_delete AFTER DELETE ON job_directories REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN (pg_trigger_depth()=0) EXECUTE FUNCTION job_ignore_family_inventory_guard_deleted();
CREATE TRIGGER job_ignore_exclusions_frozen_delete AFTER DELETE ON job_ignore_exclusions REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN (pg_trigger_depth()=0) EXECUTE FUNCTION job_ignore_inventory_frozen_deleted();
CREATE TRIGGER job_ignore_family_exclusions_frozen_delete AFTER DELETE ON job_ignore_family_exclusions REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN (pg_trigger_depth()=0) EXECUTE FUNCTION job_ignore_inventory_frozen_deleted();
CREATE TRIGGER job_ignore_family_exclusions_guard_delete AFTER DELETE ON job_ignore_family_exclusions REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN (pg_trigger_depth()=0) EXECUTE FUNCTION job_ignore_family_inventory_guard_deleted();
CREATE TRIGGER job_ignore_family_decisions_guard_delete AFTER DELETE ON job_ignore_family_decisions REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN (pg_trigger_depth()=0) EXECUTE FUNCTION job_ignore_family_inventory_guard_deleted();
COMMIT;
