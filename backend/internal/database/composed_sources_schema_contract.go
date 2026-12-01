package database

import (
	"database/sql"
	"fmt"
	"strings"
)

func validateComposedSourcesSchema(db *sql.DB, engine string) error {
	fail := func() error { return fmt.Errorf("invalid_composed_sources_schema") }
	column, err := migrationColumnContractOf(db, engine, "tasks", "backup_sources_json")
	if err != nil || column.dataType != "text" || !column.notNull || (column.defaultSQL != "''" && column.defaultSQL != "''::text") {
		return fail()
	}
	column, err = migrationColumnContractOf(db, engine, "recovery_points", "encrypted_source_namespace")
	if err != nil || column.dataType != "text" || !column.notNull || (column.defaultSQL != "''" && column.defaultSQL != "''::text") {
		return fail()
	}
	column, err = migrationColumnContractOf(db, engine, "recovery_points", "composed_source")
	if err != nil || !column.notNull {
		return fail()
	}
	switch engine {
	case "sqlite":
		checks, err := migrationTableCheckDefinitions(db, engine, "recovery_points")
		if err != nil {
			return fail()
		}
		found := false
		for _, check := range checks {
			if check.validated && normalizeMigrationCheckExpression(engine, check.expression) == "composed_sourcein0,1" {
				found = true
			}
		}
		if !found {
			return fail()
		}
		if column.dataType != "integer" || normalizeMigrationSQLToken(column.defaultSQL) != "0" {
			return fail()
		}
	case "postgres":
		if column.dataType != "boolean" || normalizeMigrationSQLToken(column.defaultSQL) != "false" {
			return fail()
		}
	default:
		return fail()
	}
	for _, table := range []string{"task_backup_source_credentials", "composed_sources_usage"} {
		exists, err := migrationRelationExists(db, engine, table, "table")
		if err != nil || !exists {
			return fail()
		}
	}
	count, err := migrationForeignKeyCount(db, engine, "task_backup_source_credentials")
	if err != nil || count != 2 {
		return fail()
	}
	var validKeys bool
	if engine == "sqlite" {
		err = db.QueryRow(`SELECT (SELECT count(*) FROM pragma_foreign_key_list('task_backup_source_credentials') WHERE "from" = 'task_id' AND "table" = 'tasks' AND "to" = 'id' AND on_update = 'NO ACTION' AND on_delete = 'CASCADE' AND "match" = 'NONE') = 1 AND (SELECT count(*) FROM pragma_foreign_key_list('task_backup_source_credentials') WHERE "from" = 'credential_id' AND "table" = 'app_credentials' AND "to" = 'id' AND on_update = 'NO ACTION' AND on_delete = 'RESTRICT' AND "match" = 'NONE') = 1 AND (SELECT count(*) FROM pragma_table_info('task_backup_source_credentials') WHERE (name = 'task_id' AND pk = 1) OR (name = 'credential_id' AND pk = 2)) = 2`).Scan(&validKeys)
	} else {
		err = db.QueryRow(`SELECT (SELECT count(*) FROM pg_constraint WHERE conrelid = 'task_backup_source_credentials'::regclass AND convalidated AND contype = 'f' AND confupdtype = 'a' AND confmatchtype = 's' AND NOT condeferrable AND NOT condeferred AND ((confrelid = 'tasks'::regclass AND confdeltype = 'c' AND pg_get_constraintdef(oid) = 'FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE') OR (confrelid = 'app_credentials'::regclass AND confdeltype = 'r' AND pg_get_constraintdef(oid) = 'FOREIGN KEY (credential_id) REFERENCES app_credentials(id) ON DELETE RESTRICT'))) = 2 AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'task_backup_source_credentials'::regclass AND contype = 'p' AND pg_get_constraintdef(oid) = 'PRIMARY KEY (task_id, credential_id)')`).Scan(&validKeys)
	}
	if err != nil || !validKeys {
		return fail()
	}
	index, err := migrationIndexContractOf(db, engine, "task_backup_source_credentials", "idx_task_backup_source_credentials_credential")
	if err != nil || !index.valid || !index.ready || !index.live || index.unique || index.predicate != "" || !sameMigrationIndexColumns(index.columns, []string{"credential_id"}) {
		return fail()
	}
	var source []byte
	if engine == "sqlite" {
		source, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000103_composed_sources.up.sql")
	} else {
		source, err = postgresMigrationsFS.ReadFile("migrations/postgres/000103_composed_sources.up.sql")
	}
	if err != nil {
		return fail()
	}
	text := string(source)
	if engine == "sqlite" {
		for _, item := range []struct{ table, name string }{
			{"tasks", "trg_composed_task_used_insert"}, {"tasks", "trg_composed_task_used_update"},
			{"recovery_points", "trg_composed_point_used_insert"}, {"recovery_points", "trg_composed_point_immutable"},
			{"recovery_points", "trg_composed_namespace_immutable"},
			{"schema_migrations", "trg_composed_sources_downgrade_insert"}, {"schema_migrations", "trg_composed_sources_downgrade_update"},
			{"composed_sources_usage", "trg_composed_sources_usage_no_delete"}, {"composed_sources_usage", "trg_composed_sources_usage_no_update"},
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
		table, name, function, column string
		kind                          int
	}{
		{"tasks", "trg_composed_task_used", "composed_sources_task_used", "executor_type", 21},
		{"recovery_points", "trg_composed_point_used", "composed_sources_point_used", "composed_source", 23},
		{"recovery_points", "trg_composed_namespace_immutable", "composed_namespace_immutable", "encrypted_source_namespace", 19},
		{"schema_migrations", "trg_composed_sources_downgrade_admission", "composed_sources_downgrade_admission", "", 23},
		{"composed_sources_usage", "trg_composed_sources_usage_immutable", "composed_sources_usage_immutable", "", 27},
	} {
		enabled, err := migrationTriggerEnabled(db, engine, item.table, item.name)
		if err != nil || !enabled {
			return fail()
		}
		var function, body string
		var valid bool
		err = db.QueryRow(`SELECT p.proname, p.prosrc, t.tgtype = $3 AND t.tgqual IS NULL AND (CASE WHEN $4 = '' THEN t.tgattr = ''::int2vector ELSE t.tgattr::text = (SELECT a.attnum::text FROM pg_attribute a WHERE a.attrelid = t.tgrelid AND a.attname = $4 AND NOT a.attisdropped) END) AND NOT p.prosecdef AND p.proconfig IS NULL AND p.pronargs = 0 AND p.prorettype = 'trigger'::regtype AND l.lanname = 'plpgsql' FROM pg_trigger t JOIN pg_proc p ON p.oid = t.tgfoid JOIN pg_language l ON l.oid = p.prolang WHERE t.tgrelid = to_regclass($1) AND t.tgname = $2 AND NOT t.tgisinternal`, item.table, item.name, item.kind, item.column).Scan(&function, &body, &valid)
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
