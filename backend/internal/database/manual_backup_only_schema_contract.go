package database

import (
	"database/sql"
	"fmt"
	"strings"
)

func validateManualBackupOnlySchema(db *sql.DB, engine string) error {
	column, err := migrationColumnContractOf(db, engine, "task_runs", "manual_backup_only")
	def := "0"
	if engine == "postgres" {
		def = "false"
	}
	if err != nil || column.dataType != "boolean" || !column.notNull || normalizeMigrationSQLToken(column.defaultSQL) != def {
		return fmt.Errorf("invalid_manual_backup_only_column")
	}
	var source []byte
	switch engine {
	case "sqlite":
		source, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000102_manual_backup_only.up.sql")
	case "postgres":
		source, err = postgresMigrationsFS.ReadFile("migrations/postgres/000102_manual_backup_only.up.sql")
	default:
		return fmt.Errorf("invalid_manual_backup_only_engine")
	}
	if err != nil {
		return fmt.Errorf("invalid_manual_backup_only_source")
	}
	text := string(source)
	if engine == "sqlite" {
		checks, err := migrationTableCheckDefinitions(db, engine, "task_runs")
		if err != nil {
			return fmt.Errorf("invalid_manual_backup_only_check")
		}
		found := false
		for _, check := range checks {
			if check.validated && normalizeMigrationCheckExpression(engine, check.expression) == "manual_backup_onlyin0,1" {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("invalid_manual_backup_only_check")
		}
		for _, item := range []struct{ table, name string }{
			{"task_runs", "trg_task_runs_manual_backup_only_immutable"},
			{"schema_migrations", "trg_manual_backup_only_downgrade_insert"},
			{"schema_migrations", "trg_manual_backup_only_downgrade_update"},
		} {
			start := strings.Index(text, "CREATE TRIGGER "+item.name+" ")
			if start < 0 {
				return fmt.Errorf("invalid_manual_backup_only_source")
			}
			end := strings.Index(text[start:], "\nEND;")
			if end < 0 {
				return fmt.Errorf("invalid_manual_backup_only_source")
			}
			actual, err := migrationTriggerDefinition(db, engine, item.table, item.name)
			if err != nil || normalizeMigrationGuardBody(actual) != normalizeMigrationGuardBody(text[start:start+end+len("\nEND")]) {
				return fmt.Errorf("invalid_manual_backup_only_trigger")
			}
		}
		start := strings.Index(text, "CREATE VIEW manual_backup_only_downgrade_blocked AS")
		if start < 0 {
			return fmt.Errorf("invalid_manual_backup_only_source")
		}
		end := strings.Index(text[start:], ";")
		if end < 0 {
			return fmt.Errorf("invalid_manual_backup_only_source")
		}
		var actual string
		if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'view' AND name = 'manual_backup_only_downgrade_blocked'`).Scan(&actual); err != nil || normalizeMigrationGuardBody(actual) != normalizeMigrationGuardBody(text[start:start+end]) {
			return fmt.Errorf("invalid_manual_backup_only_view")
		}
		return nil
	}
	for _, item := range []struct {
		table, name, function string
		kind                  int
	}{
		{"task_runs", "trg_task_runs_manual_backup_only_immutable", "task_runs_manual_backup_only_immutable", 19},
		{"schema_migrations", "trg_manual_backup_only_downgrade_admission", "manual_backup_only_downgrade_admission", 23},
	} {
		enabled, err := migrationTriggerEnabled(db, engine, item.table, item.name)
		if err != nil || !enabled {
			return fmt.Errorf("invalid_manual_backup_only_trigger")
		}
		var valid bool
		err = db.QueryRow(`SELECT t.tgtype = $3 AND t.tgqual IS NULL AND (CASE WHEN $1 = 'task_runs' THEN t.tgattr::text = (SELECT a.attnum::text FROM pg_attribute a WHERE a.attrelid = t.tgrelid AND a.attname = 'manual_backup_only' AND NOT a.attisdropped) ELSE t.tgattr = ''::int2vector END) AND p.proname = $4 AND p.pronargs = 0 AND p.prorettype = 'trigger'::regtype AND NOT p.prosecdef AND p.proconfig IS NULL AND l.lanname = 'plpgsql' FROM pg_trigger t JOIN pg_proc p ON p.oid = t.tgfoid JOIN pg_language l ON l.oid = p.prolang WHERE t.tgrelid = to_regclass($1) AND t.tgname = $2 AND NOT t.tgisinternal`, item.table, item.name, item.kind, item.function).Scan(&valid)
		if err != nil || !valid {
			return fmt.Errorf("invalid_manual_backup_only_trigger")
		}
	}
	for _, name := range []string{"task_runs_manual_backup_only_immutable", "manual_backup_only_downgrade_admission", "manual_backup_only_downgrade_blocked"} {
		start := strings.Index(text, "CREATE FUNCTION "+name+"()")
		if start < 0 {
			return fmt.Errorf("invalid_manual_backup_only_source")
		}
		bodyStart := strings.Index(text[start:], "$$")
		if bodyStart < 0 {
			return fmt.Errorf("invalid_manual_backup_only_source")
		}
		bodyStart += start + 2
		end := strings.Index(text[bodyStart:], "$$;")
		if end < 0 {
			return fmt.Errorf("invalid_manual_backup_only_source")
		}
		var actual string
		var valid bool
		err := db.QueryRow(`SELECT p.prosrc, NOT p.prosecdef AND p.proconfig IS NULL AND p.pronargs = 0 AND ((p.proname = 'manual_backup_only_downgrade_blocked' AND p.prorettype = 'boolean'::regtype AND l.lanname = 'sql') OR (p.proname <> 'manual_backup_only_downgrade_blocked' AND p.prorettype = 'trigger'::regtype AND l.lanname = 'plpgsql')) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace JOIN pg_language l ON l.oid = p.prolang WHERE n.nspname = current_schema() AND p.proname = $1 AND p.pronargs = 0`, name).Scan(&actual, &valid)
		if err != nil || !valid || normalizeMigrationGuardBody(actual) != normalizeMigrationGuardBody(text[bodyStart:bodyStart+end]) {
			return fmt.Errorf("invalid_manual_backup_only_function")
		}
	}
	return nil
}
