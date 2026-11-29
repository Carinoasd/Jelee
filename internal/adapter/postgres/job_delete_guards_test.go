package postgres

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
)

// guardedTriggerTables are the tables of the ignore freeze guards (schema 10,
// 12, 15 and 18), in the order guardTriggerDefinitions lists them.
var guardedTriggerTables = []string{"job_directories", "job_ignore_exclusions", "job_ignore_family_decisions", "job_ignore_family_exclusions", "job_inventory"}

// rowGuardTriggers are the definitions of schema 116, with the fixture's
// schema written as S: every guard checked each inserted, updated and
// deleted row.
var rowGuardTriggers = []string{
	"job_directories | CREATE TRIGGER job_ignore_directories_frozen BEFORE INSERT OR DELETE OR UPDATE ON S.job_directories FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen()",
	"job_directories | CREATE TRIGGER job_ignore_family_directories_guard BEFORE INSERT OR DELETE OR UPDATE ON S.job_directories FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard()",
	"job_ignore_exclusions | CREATE TRIGGER job_ignore_exclusions_frozen BEFORE INSERT OR DELETE OR UPDATE ON S.job_ignore_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen()",
	"job_ignore_family_decisions | CREATE TRIGGER job_ignore_family_decisions_guard BEFORE INSERT OR DELETE OR UPDATE ON S.job_ignore_family_decisions FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard()",
	"job_ignore_family_decisions | CREATE TRIGGER job_ignore_family_decisions_immutable BEFORE UPDATE ON S.job_ignore_family_decisions FOR EACH ROW EXECUTE FUNCTION job_ignore_proof_immutable()",
	"job_ignore_family_decisions | CREATE TRIGGER job_ignore_family_decisions_intent BEFORE INSERT ON S.job_ignore_family_decisions FOR EACH ROW EXECUTE FUNCTION job_ignore_legacy_intent_guard()",
	"job_ignore_family_exclusions | CREATE TRIGGER job_ignore_family_exclusions_frozen BEFORE INSERT OR DELETE OR UPDATE ON S.job_ignore_family_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen()",
	"job_ignore_family_exclusions | CREATE TRIGGER job_ignore_family_exclusions_guard BEFORE INSERT OR DELETE OR UPDATE ON S.job_ignore_family_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard()",
	"job_ignore_family_exclusions | CREATE TRIGGER job_ignore_family_exclusions_intent BEFORE INSERT ON S.job_ignore_family_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_legacy_intent_guard()",
	"job_inventory | CREATE TRIGGER job_ignore_family_inventory_guard BEFORE INSERT OR DELETE OR UPDATE ON S.job_inventory FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard()",
	"job_inventory | CREATE TRIGGER job_ignore_inventory_frozen BEFORE INSERT OR DELETE OR UPDATE ON S.job_inventory FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen()",
}

// statementGuardTriggers are the definitions from schema job_delete_guards
// on: the guards still check each inserted and updated row, and check a
// deletion once per top-level statement against all the rows it removed.
var statementGuardTriggers = []string{
	"job_directories | CREATE TRIGGER job_ignore_directories_frozen BEFORE INSERT OR UPDATE ON S.job_directories FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen()",
	"job_directories | CREATE TRIGGER job_ignore_directories_frozen_delete AFTER DELETE ON S.job_directories REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN ((pg_trigger_depth() = 0)) EXECUTE FUNCTION job_ignore_inventory_frozen_deleted()",
	"job_directories | CREATE TRIGGER job_ignore_family_directories_guard BEFORE INSERT OR UPDATE ON S.job_directories FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard()",
	"job_directories | CREATE TRIGGER job_ignore_family_directories_guard_delete AFTER DELETE ON S.job_directories REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN ((pg_trigger_depth() = 0)) EXECUTE FUNCTION job_ignore_family_inventory_guard_deleted()",
	"job_ignore_exclusions | CREATE TRIGGER job_ignore_exclusions_frozen BEFORE INSERT OR UPDATE ON S.job_ignore_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen()",
	"job_ignore_exclusions | CREATE TRIGGER job_ignore_exclusions_frozen_delete AFTER DELETE ON S.job_ignore_exclusions REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN ((pg_trigger_depth() = 0)) EXECUTE FUNCTION job_ignore_inventory_frozen_deleted()",
	"job_ignore_family_decisions | CREATE TRIGGER job_ignore_family_decisions_guard BEFORE INSERT OR UPDATE ON S.job_ignore_family_decisions FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard()",
	"job_ignore_family_decisions | CREATE TRIGGER job_ignore_family_decisions_guard_delete AFTER DELETE ON S.job_ignore_family_decisions REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN ((pg_trigger_depth() = 0)) EXECUTE FUNCTION job_ignore_family_inventory_guard_deleted()",
	"job_ignore_family_decisions | CREATE TRIGGER job_ignore_family_decisions_immutable BEFORE UPDATE ON S.job_ignore_family_decisions FOR EACH ROW EXECUTE FUNCTION job_ignore_proof_immutable()",
	"job_ignore_family_decisions | CREATE TRIGGER job_ignore_family_decisions_intent BEFORE INSERT ON S.job_ignore_family_decisions FOR EACH ROW EXECUTE FUNCTION job_ignore_legacy_intent_guard()",
	"job_ignore_family_exclusions | CREATE TRIGGER job_ignore_family_exclusions_frozen BEFORE INSERT OR UPDATE ON S.job_ignore_family_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen()",
	"job_ignore_family_exclusions | CREATE TRIGGER job_ignore_family_exclusions_frozen_delete AFTER DELETE ON S.job_ignore_family_exclusions REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN ((pg_trigger_depth() = 0)) EXECUTE FUNCTION job_ignore_inventory_frozen_deleted()",
	"job_ignore_family_exclusions | CREATE TRIGGER job_ignore_family_exclusions_guard BEFORE INSERT OR UPDATE ON S.job_ignore_family_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard()",
	"job_ignore_family_exclusions | CREATE TRIGGER job_ignore_family_exclusions_guard_delete AFTER DELETE ON S.job_ignore_family_exclusions REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN ((pg_trigger_depth() = 0)) EXECUTE FUNCTION job_ignore_family_inventory_guard_deleted()",
	"job_ignore_family_exclusions | CREATE TRIGGER job_ignore_family_exclusions_intent BEFORE INSERT ON S.job_ignore_family_exclusions FOR EACH ROW EXECUTE FUNCTION job_ignore_legacy_intent_guard()",
	"job_inventory | CREATE TRIGGER job_ignore_family_inventory_guard BEFORE INSERT OR UPDATE ON S.job_inventory FOR EACH ROW EXECUTE FUNCTION job_ignore_family_inventory_guard()",
	"job_inventory | CREATE TRIGGER job_ignore_family_inventory_guard_delete AFTER DELETE ON S.job_inventory REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN ((pg_trigger_depth() = 0)) EXECUTE FUNCTION job_ignore_family_inventory_guard_deleted()",
	"job_inventory | CREATE TRIGGER job_ignore_inventory_frozen BEFORE INSERT OR UPDATE ON S.job_inventory FOR EACH ROW EXECUTE FUNCTION job_ignore_inventory_frozen()",
	"job_inventory | CREATE TRIGGER job_ignore_inventory_frozen_delete AFTER DELETE ON S.job_inventory REFERENCING OLD TABLE AS job_ignore_deleted FOR EACH STATEMENT WHEN ((pg_trigger_depth() = 0)) EXECUTE FUNCTION job_ignore_inventory_frozen_deleted()",
}

// guardTriggerDefinitions reads the user triggers of the guarded tables in
// the fixture's schema, sorted, with the schema name written as S.
func guardTriggerDefinitions(t *testing.T, f jobFixture) []string {
	t.Helper()
	rows, err := f.s.Pool.Query(f.ctx, `SELECT c.relname||' | '||replace(pg_get_triggerdef(t.oid),quote_ident(current_schema())||'.','S.') FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid WHERE c.relnamespace=current_schema()::regnamespace AND c.relname=ANY($1::text[]) AND NOT t.tgisinternal ORDER BY 1`, guardedTriggerTables)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var line string
		if err = rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		result = append(result, line)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

// bulkInventory adds count observed files below the root directory of job.
func bulkInventory(t *testing.T, f jobFixture, job string, count int) {
	t.Helper()
	if _, err := f.s.Pool.Exec(f.ctx, `INSERT INTO job_inventory(job_id,root_id,parent_path,path,kind,size,modified_unix_nano) SELECT $1::uuid,$2::uuid,'.','bulk-'||lpad(n::text,6,'0')||'.mkv','video',7,1 FROM generate_series(1,$3::int) n`, job, f.registration.RootID, count); err != nil {
		t.Fatal("seed bulk inventory", err)
	}
}

// requireFreeze expects the guard's SQLSTATE and message, unchanged since
// the row checks of schema 10 and 15.
func requireFreeze(t *testing.T, what string, err error, message string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55000" || pgErr.Message != message {
		t.Fatalf("%s: want 55000 %q, got %v", what, message, err)
	}
}

// TestJobDeleteGuardsCheckStatementsNotRows covers schema job_delete_guards
// (P0-5): a directory restart and a job leaving history delete 100000
// inventory rows within the job transaction bound, while frozen evidence
// still refuses every direct deletion with the original error.
func TestJobDeleteGuardsCheckStatementsNotRows(t *testing.T) {
	t.Run("large_deletions_fit_the_job_transaction", func(t *testing.T) {
		f := newJobFixtureWithin(t, 3*time.Minute)
		f.submit(t, "large-directory")
		l := f.claim(t, "guard-worker")
		d := f.directory(t, l)
		bulkInventory(t, f, l.Job.ID, 100000)
		// A restarted directory removes its earlier observation at the top
		// level, in a job transaction (2 s statement bound).
		tx, err := f.s.jobTransaction(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		tag, err := tx.Exec(f.ctx, `DELETE FROM job_inventory WHERE job_id=$1::uuid AND root_id=$2::uuid AND parent_path=$3`, l.Job.ID, d.RootID, d.Path)
		elapsed := time.Since(start)
		_ = tx.Rollback(f.ctx)
		if err != nil || tag.RowsAffected() != 100000 {
			t.Errorf("top-level delete of 100000 rows: rows=%d after %s: %v", tag.RowsAffected(), elapsed, err)
		}
		t.Logf("top-level delete of 100000 rows: %s", elapsed)
		if err = f.s.FinishJob(f.ctx, l, domain.JobFailed, "scan_unavailable"); err != nil {
			t.Fatal(err)
		}
		// A job leaving history removes them by cascade.
		tx, err = f.s.jobTransaction(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		start = time.Now()
		if _, err = tx.Exec(f.ctx, `DELETE FROM jobs WHERE id=$1::uuid`, l.Job.ID); err != nil {
			t.Fatalf("cascade of 100000 rows after %s: %v", time.Since(start), err)
		}
		t.Logf("cascade of 100000 rows: %s", time.Since(start))
		var left int
		if err = tx.QueryRow(f.ctx, `SELECT count(*) FROM job_inventory WHERE job_id=$1::uuid`, l.Job.ID).Scan(&left); err != nil || left != 0 {
			t.Fatal("cascade left inventory", left, err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("trigger_definitions", func(t *testing.T) {
		f := newJobFixture(t)
		if got := guardTriggerDefinitions(t, f); !slices.Equal(got, statementGuardTriggers) {
			t.Fatalf("guard triggers:\n%s", strings.Join(got, "\n"))
		}
	})
	t.Run("comparison_freeze_refuses_direct_deletes", func(t *testing.T) {
		f, l, _ := baselineComparisonFixture(t, 1, 1)
		if err := f.s.BeginIgnoreBaselineComparison(f.ctx, l); err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{
			`DELETE FROM job_inventory WHERE job_id=$1::uuid`,
			`DELETE FROM job_directories WHERE job_id=$1::uuid`,
			`WITH gone AS (DELETE FROM job_inventory WHERE job_id=$1::uuid RETURNING 1) SELECT count(*) FROM gone`,
			`DO $$ BEGIN DELETE FROM job_inventory; END $$`,
		} {
			args := []any{l.Job.ID}
			if strings.HasPrefix(query, "DO") {
				args = nil
			}
			_, err := f.s.Pool.Exec(f.ctx, query, args...)
			requireFreeze(t, query, err, "ignore comparison freezes inventory")
		}
		var rows int
		if err := f.s.Pool.QueryRow(f.ctx, `SELECT count(*) FROM job_inventory WHERE job_id=$1::uuid`, l.Job.ID).Scan(&rows); err != nil || rows != 1 {
			t.Fatal("a refused delete removed frozen inventory", rows, err)
		}
		if err := f.s.FinishJob(f.ctx, l, domain.JobFailed, "scan_io"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.Pool.Exec(f.ctx, `DELETE FROM jobs WHERE id=$1::uuid`, l.Job.ID); err != nil {
			t.Fatal("history cascade blocked", err)
		}
		if err := f.s.Pool.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM job_inventory)+(SELECT count(*) FROM job_directories)+(SELECT count(*) FROM job_ignore_comparisons)`).Scan(&rows); err != nil || rows != 0 {
			t.Fatal("history cascade left frozen evidence", rows, err)
		}
	})
	t.Run("family_freeze_refuses_direct_deletes", func(t *testing.T) {
		f, l, d, b := familyScanFixture(t)
		if err := f.s.SaveFamilyIgnoreScanBatch(f.ctx, l, d, b); err != nil {
			t.Fatal(err)
		}
		if err := f.s.FreezeLegacyIgnoreManifest(f.ctx, l); err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{
			`DELETE FROM job_ignore_family_exclusions WHERE job_id=$1::uuid`,
			`DELETE FROM job_inventory WHERE job_id=$1::uuid`,
			`DELETE FROM job_directories WHERE job_id=$1::uuid`,
		} {
			_, err := f.s.Pool.Exec(f.ctx, query, l.Job.ID)
			requireFreeze(t, query, err, "family evidence freezes inventory")
		}
		if _, err := f.s.Pool.Exec(f.ctx, `DELETE FROM jobs WHERE id=$1::uuid`, l.Job.ID); err != nil {
			t.Fatal("frozen cascade", err)
		}
		var rows int
		if err := f.s.Pool.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM job_inventory)+(SELECT count(*) FROM job_ignore_family_exclusions)`).Scan(&rows); err != nil || rows != 0 {
			t.Fatal("history cascade left family evidence", rows, err)
		}
	})
}

// guardFunctionDigests fingerprints the two row guard functions of schema 10
// and 15 and lists the statement guard functions that exist.
func guardFunctionDigests(t *testing.T, f jobFixture) (rowFunctions string, statementFunctions int) {
	t.Helper()
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT string_agg(p.proname||'='||md5(pg_get_functiondef(p.oid)),',' ORDER BY p.proname) FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace AND p.proname IN ('job_ignore_inventory_frozen','job_ignore_family_inventory_guard')`).Scan(&rowFunctions); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Pool.QueryRow(f.ctx, `SELECT count(*) FROM pg_proc p WHERE p.pronamespace=current_schema()::regnamespace AND p.proname IN ('job_ignore_inventory_frozen_deleted','job_ignore_family_inventory_guard_deleted')`).Scan(&statementFunctions); err != nil {
		t.Fatal(err)
	}
	return rowFunctions, statementFunctions
}

// TestJobDeleteGuardsMigrationRoundTrip downgrades schema job_delete_guards
// with frozen evidence present: the row triggers of schema 10, 12, 15 and 18
// come back exactly, the statement functions go, and upgrading again
// restores the statement checks. The schema keeps no data of its own, so the
// downgrade is never refused.
func TestJobDeleteGuardsMigrationRoundTrip(t *testing.T) {
	f, l, _ := baselineComparisonFixture(t, 1, 1)
	if err := f.s.BeginIgnoreBaselineComparison(f.ctx, l); err != nil {
		t.Fatal(err)
	}
	current := guardTriggerDefinitions(t, f)
	if !slices.Equal(current, statementGuardTriggers) {
		t.Fatalf("guard triggers at %d:\n%s", SchemaVersion, strings.Join(current, "\n"))
	}
	rowFunctions, statementFunctions := guardFunctionDigests(t, f)
	if statementFunctions != 2 || strings.Count(rowFunctions, "=") != 2 {
		t.Fatal("guard functions", rowFunctions, statementFunctions)
	}
	frozen := func(stage string) {
		t.Helper()
		_, err := f.s.Pool.Exec(f.ctx, `DELETE FROM job_inventory WHERE job_id=$1::uuid`, l.Job.ID)
		requireFreeze(t, stage, err, "ignore comparison freezes inventory")
	}
	frozen("statement guard")
	version := downgradeAboveMigration(t, f, "job_delete_guards")
	jobMetricMigration(t, f, "down", previousMigration(t, version))
	if got := guardTriggerDefinitions(t, f); !slices.Equal(got, rowGuardTriggers) {
		t.Fatalf("downgrade left guard triggers:\n%s", strings.Join(got, "\n"))
	}
	if gotRow, gotStatement := guardFunctionDigests(t, f); gotRow != rowFunctions || gotStatement != 0 {
		t.Fatal("downgrade changed the row functions or kept the statement functions", gotRow, gotStatement)
	}
	frozen("restored row guard")
	jobMetricMigration(t, f, "up", SchemaVersion)
	if got := guardTriggerDefinitions(t, f); !slices.Equal(got, current) {
		t.Fatalf("upgrade guard triggers:\n%s", strings.Join(got, "\n"))
	}
	if gotRow, gotStatement := guardFunctionDigests(t, f); gotRow != rowFunctions || gotStatement != 2 {
		t.Fatal("upgrade guard functions", gotRow, gotStatement)
	}
	frozen("upgraded statement guard")
}
