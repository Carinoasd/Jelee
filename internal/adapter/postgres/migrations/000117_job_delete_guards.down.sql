BEGIN;
LOCK TABLE job_inventory,job_directories,job_ignore_exclusions,job_ignore_family_exclusions,job_ignore_family_decisions IN ACCESS EXCLUSIVE MODE;
DROP TRIGGER job_ignore_inventory_frozen_delete ON job_inventory;
DROP TRIGGER job_ignore_family_inventory_guard_delete ON job_inventory;
DROP TRIGGER job_ignore_directories_frozen_delete ON job_directories;
DROP TRIGGER job_ignore_family_directories_guard_delete ON job_directories;
DROP TRIGGER job_ignore_exclusions_frozen_delete ON job_ignore_exclusions;
DROP TRIGGER job_ignore_family_exclusions_frozen_delete ON job_ignore_family_exclusions;
DROP TRIGGER job_ignore_family_exclusions_guard_delete ON job_ignore_family_exclusions;
DROP TRIGGER job_ignore_family_decisions_guard_delete ON job_ignore_family_decisions;
DROP TRIGGER job_ignore_inventory_frozen ON job_inventory;
DROP TRIGGER job_ignore_family_inventory_guard ON job_inventory;
DROP TRIGGER job_ignore_directories_frozen ON job_directories;
DROP TRIGGER job_ignore_family_directories_guard ON job_directories;
DROP TRIGGER job_ignore_exclusions_frozen ON job_ignore_exclusions;
DROP TRIGGER job_ignore_family_exclusions_frozen ON job_ignore_family_exclusions;
DROP TRIGGER job_ignore_family_exclusions_guard ON job_ignore_family_exclusions;
DROP TRIGGER job_ignore_family_decisions_guard ON job_ignore_family_decisions;
DROP FUNCTION job_ignore_inventory_frozen_deleted();
DROP FUNCTION job_ignore_family_inventory_guard_deleted();
CREATE TRIGGER job_ignore_inventory_frozen BEFORE INSERT OR UPDATE OR DELETE ON job_inventory FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen();
CREATE TRIGGER job_ignore_family_inventory_guard BEFORE INSERT OR UPDATE OR DELETE ON job_inventory
 FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard();
CREATE TRIGGER job_ignore_directories_frozen BEFORE INSERT OR UPDATE OR DELETE ON job_directories FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen();
CREATE TRIGGER job_ignore_family_directories_guard BEFORE INSERT OR UPDATE OR DELETE ON job_directories
 FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard();
CREATE TRIGGER job_ignore_exclusions_frozen BEFORE INSERT OR UPDATE OR DELETE ON job_ignore_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen();
CREATE TRIGGER job_ignore_family_exclusions_frozen BEFORE INSERT OR UPDATE OR DELETE ON job_ignore_family_exclusions
 FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen();
CREATE TRIGGER job_ignore_family_exclusions_guard BEFORE INSERT OR UPDATE OR DELETE ON job_ignore_family_exclusions
 FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard();
CREATE TRIGGER job_ignore_family_decisions_guard BEFORE INSERT OR UPDATE OR DELETE ON job_ignore_family_decisions
 FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard();
COMMIT;
