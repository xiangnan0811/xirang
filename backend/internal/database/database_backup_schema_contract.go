package database

import (
	"database/sql"
	"errors"
	"strings"
)

func validateDatabaseBackupSchema(db *sql.DB, engine string) error {
	fail := func() error { return errors.New("invalid_database_backup_schema") }
	if engine != "sqlite" && engine != "postgres" {
		return fail()
	}
	columns := []struct {
		table, name, sqlite, postgres, def string
		length                             int64
	}{
		{"policies", "backup_scope", "text", "text", "''", 0},
		{"task_runs", "diagnostic_json", "text", "text", "''", 0},
		{"database_backup_repairs", "task_id", "integer", "bigint", "", 0},
		{"database_backup_repairs", "node_id", "integer", "bigint", "", 0},
		{"database_backup_repairs", "policy_id", "integer", "bigint", "", 0},
		{"database_backup_repairs", "run_id", "integer", "bigint", "0", 0},
		{"database_backup_repairs", "old_target", "text", "text", "''", 0},
		{"database_backup_repairs", "original_profile", "text", "text", "''", 0},
		{"database_backup_repairs", "new_target", "text", "text", "", 0},
		{"database_backup_repairs", "state", "text", "text", "", 0},
		{"database_backup_repairs", "directory_identity", "text", "text", "''", 0},
		{"database_backup_repairs", "was_enabled", "boolean", "boolean", "", 0},
		{"database_backup_repairs", "created_at", "datetime", "timestamp with time zone", "", 0},
		{"database_backup_repairs", "updated_at", "datetime", "timestamp with time zone", "", 0},
		{"database_backup_artifacts", "id", "text", "character varying", "", 32},
		{"database_backup_artifacts", "task_id", "integer", "bigint", "", 0},
		{"database_backup_artifacts", "run_id", "integer", "bigint", "", 0},
		{"database_backup_artifacts", "node_id", "integer", "bigint", "", 0},
		{"database_backup_artifacts", "repository_id", "text", "character varying", "", 32},
		{"database_backup_artifacts", "point_id", "text", "character varying", "", 32},
		{"database_backup_artifacts", "created_at", "datetime", "timestamp with time zone", "", 0},
		{"database_backup_usage", "id", "integer", "integer", "", 0},
	}
	for _, want := range columns {
		col, err := migrationColumnContractOf(db, engine, want.table, want.name)
		typ := want.sqlite
		if engine == "postgres" {
			typ = want.postgres
		}
		def := normalizeMigrationSQLToken(col.defaultSQL)
		if engine == "postgres" {
			def = strings.TrimSuffix(def, "::text")
		}
		if err != nil || col.dataType != typ || !col.notNull || def != want.def || (engine == "postgres" && col.maxLength != want.length) {
			return fail()
		}
	}
	for _, item := range []struct {
		table, key string
		count      int
	}{{"database_backup_repairs", "task_id", 12}, {"database_backup_artifacts", "id", 7}, {"database_backup_usage", "id", 1}} {
		count, err := migrationColumnCount(db, engine, item.table)
		if err != nil || count != item.count {
			return fail()
		}
		keys, err := migrationPrimaryKeyColumns(db, engine, item.table)
		if err != nil || !sameMigrationIndexColumns(keys, []string{item.key}) {
			return fail()
		}
	}
	for _, item := range []struct {
		table, name string
		columns     []string
		predicate   string
	}{
		{"database_backup_repairs", "idx_database_backup_repairs_new_target", []string{"new_target"}, ""},
		{"database_backup_repairs", "idx_database_backup_repairs_old_target", []string{"old_target"}, "old_target<>''"},
		{"database_backup_artifacts", "idx_database_backup_artifacts_run", []string{"run_id"}, ""},
		{"database_backup_artifacts", "idx_database_backup_artifacts_task_run", []string{"task_id", "run_id"}, ""},
		{"database_backup_artifacts", "idx_database_backup_artifacts_repository", []string{"repository_id"}, ""},
		{"database_backup_artifacts", "idx_database_backup_artifacts_point", []string{"point_id"}, ""},
	} {
		index, err := migrationIndexContractOf(db, engine, item.table, item.name)
		if err != nil || !migrationIndexUsable(index) || !index.unique || !sameMigrationIndexColumns(index.columns, item.columns) || normalizeMigrationPredicate(index.predicate) != item.predicate {
			return fail()
		}
	}
	for _, item := range []struct{ table, expression string }{
		{"policies", "backup_scope IN ('', 'database_only', 'database_and_files')"},
		{"database_backup_repairs", "state IN ('reserved', 'connecting', 'ready')"},
		{"database_backup_usage", "id = 1"},
	} {
		checks, err := migrationTableCheckDefinitions(db, engine, item.table)
		if err != nil {
			return fail()
		}
		expected := item.expression
		if engine == "postgres" && item.table == "policies" {
			expected = "backup_scope = ANY (ARRAY['', 'database_only', 'database_and_files'])"
		}
		if engine == "postgres" && item.table == "database_backup_repairs" {
			expected = "state = ANY (ARRAY['reserved', 'connecting', 'ready'])"
		}
		found := false
		for _, check := range checks {
			if check.validated && normalizeMigrationCheckExpression(engine, check.expression) == normalizeMigrationCheckExpression(engine, expected) {
				found = true
			}
		}
		if !found || (item.table != "policies" && !migrationCheckMultisetExact(engine, checks, []string{expected})) {
			return fail()
		}
	}
	for _, item := range []struct {
		table string
		count int
	}{{"database_backup_repairs", 0}, {"database_backup_artifacts", 5}, {"database_backup_usage", 0}} {
		count, err := migrationForeignKeyCount(db, engine, item.table)
		if err != nil || count != item.count {
			return fail()
		}
	}
	for _, item := range []struct{ column, target string }{{"task_id", "tasks"}, {"run_id", "task_runs"}, {"node_id", "nodes"}, {"repository_id", "backup_repositories"}, {"point_id", "recovery_points"}} {
		var valid bool
		var err error
		if engine == "sqlite" {
			err = db.QueryRow(`SELECT count(*) = 1 FROM pragma_foreign_key_list('database_backup_artifacts') WHERE "from" = ? AND "table" = ? AND "to" = 'id' AND on_update = 'NO ACTION' AND on_delete = 'RESTRICT' AND "match" = 'NONE'`, item.column, item.target).Scan(&valid)
		} else {
			err = db.QueryRow(`SELECT count(*) = 1 FROM pg_constraint WHERE conrelid = 'database_backup_artifacts'::regclass AND contype = 'f' AND convalidated AND confupdtype = 'a' AND confdeltype = 'r' AND confmatchtype = 's' AND NOT condeferrable AND NOT condeferred AND confrelid = to_regclass($2) AND pg_get_constraintdef(oid) = 'FOREIGN KEY (' || $1 || ') REFERENCES ' || $2 || '(id) ON DELETE RESTRICT'`, item.column, item.target).Scan(&valid)
		}
		if err != nil || !valid {
			return fail()
		}
	}
	var source []byte
	var err error
	if engine == "sqlite" {
		source, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000107_database_backup.up.sql")
	} else {
		source, err = postgresMigrationsFS.ReadFile("migrations/postgres/000107_database_backup.up.sql")
	}
	if err != nil {
		return fail()
	}
	text := string(source)
	if engine == "sqlite" {
		for _, item := range []struct{ table, name string }{
			{"database_backup_usage", "trg_database_backup_usage_no_delete"}, {"database_backup_usage", "trg_database_backup_usage_no_update"},
			{"policies", "trg_database_backup_policy_insert"}, {"policies", "trg_database_backup_policy_update"},
			{"task_runs", "trg_database_backup_diagnostic_insert"}, {"task_runs", "trg_database_backup_diagnostic_update"},
			{"database_backup_repairs", "trg_database_backup_repair_insert"}, {"database_backup_artifacts", "trg_database_backup_artifact_insert"},
			{"schema_migrations", "trg_database_backup_downgrade_insert"}, {"schema_migrations", "trg_database_backup_downgrade_update"},
		} {
			start := strings.Index(text, "CREATE TRIGGER "+item.name+" ")
			if start < 0 {
				return fail()
			}
			end := strings.Index(text[start:], "\nEND;")
			if end < 0 {
				return fail()
			}
			actual, err := migrationTriggerDefinition(db, engine, item.table, item.name)
			if err != nil || normalizeMigrationGuardBody(actual) != normalizeMigrationGuardBody(text[start:start+end+len("\nEND")]) {
				return fail()
			}
		}
		return nil
	}
	for _, item := range []struct {
		table, name, function string
		kind                  int
	}{
		{"database_backup_usage", "trg_database_backup_usage_immutable", "database_backup_usage_immutable", 27},
		{"policies", "trg_database_backup_policy_used", "database_backup_mark_used", 21},
		{"task_runs", "trg_database_backup_diagnostic_used", "database_backup_mark_used", 21},
		{"database_backup_repairs", "trg_database_backup_repair_used", "database_backup_mark_used", 5},
		{"database_backup_artifacts", "trg_database_backup_artifact_used", "database_backup_mark_used", 5},
		{"schema_migrations", "trg_database_backup_downgrade_admission", "database_backup_downgrade_admission", 23},
	} {
		enabled, err := migrationTriggerEnabled(db, engine, item.table, item.name)
		if err != nil || !enabled {
			return fail()
		}
		var function, body string
		var valid bool
		err = db.QueryRow(`SELECT p.proname, p.prosrc, t.tgtype = $3 AND t.tgqual IS NULL AND t.tgattr = ''::int2vector AND NOT p.prosecdef AND p.proconfig IS NULL AND p.pronargs = 0 AND p.prorettype = 'trigger'::regtype AND l.lanname = 'plpgsql' FROM pg_trigger t JOIN pg_proc p ON p.oid = t.tgfoid JOIN pg_language l ON l.oid = p.prolang WHERE t.tgrelid = to_regclass($1) AND t.tgname = $2 AND NOT t.tgisinternal`, item.table, item.name, item.kind).Scan(&function, &body, &valid)
		start := strings.Index(text, "CREATE FUNCTION "+item.function+"()")
		if err != nil || !valid || function != item.function || start < 0 {
			return fail()
		}
		begin := strings.Index(text[start:], "$$")
		if begin < 0 {
			return fail()
		}
		begin += start + 2
		end := strings.Index(text[begin:], "$$;")
		if end < 0 || normalizeMigrationGuardBody(body) != normalizeMigrationGuardBody(text[begin:begin+end]) {
			return fail()
		}
	}
	return nil
}
