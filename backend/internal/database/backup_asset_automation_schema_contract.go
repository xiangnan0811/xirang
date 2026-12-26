package database

import (
	"database/sql"
	"errors"
	"strings"
)

func validateBackupAssetAutomationSchema(db *sql.DB, engine string) error {
	fail := func() error { return errors.New("invalid_backup_asset_automation_schema") }
	if engine != "sqlite" && engine != "postgres" {
		return fail()
	}
	for _, want := range []struct {
		table, name, sqliteType, postgresType, defaultSQL string
		length                                            int64
	}{
		{"backup_asset_automation", "slot", "integer", "integer", "", 0},
		{"backup_asset_automation", "used", "integer", "integer", "0", 0},
		{"backup_asset_auto_links", "task_id", "bigint", "bigint", "", 0},
		{"backup_asset_auto_links", "fingerprint", "varchar(64)", "character varying", "", 64},
		{"backup_asset_auto_links", "actor_id", "bigint", "bigint", "", 0},
		{"backup_asset_auto_links", "target_identity", "text", "text", "''", 0},
	} {
		column, err := migrationColumnContractOf(db, engine, want.table, want.name)
		typ := want.sqliteType
		if engine == "postgres" {
			typ = want.postgresType
		}
		def := normalizeMigrationSQLToken(column.defaultSQL)
		if engine == "postgres" {
			def = strings.TrimSuffix(def, "::text")
		}
		if err != nil || column.dataType != typ || !column.notNull || def != want.defaultSQL || (engine == "postgres" && column.maxLength != want.length) {
			return fail()
		}
	}
	for _, want := range []struct {
		table, key string
		count      int
	}{
		{"backup_asset_automation", "slot", 2}, {"backup_asset_auto_links", "task_id", 4},
	} {
		count, err := migrationColumnCount(db, engine, want.table)
		if err != nil || count != want.count {
			return fail()
		}
		keys, err := migrationPrimaryKeyColumns(db, engine, want.table)
		if err != nil || !sameMigrationIndexColumns(keys, []string{want.key}) {
			return fail()
		}
		foreignKeys, err := migrationForeignKeyCount(db, engine, want.table)
		if err != nil || foreignKeys != 0 {
			return fail()
		}
	}
	checks, err := migrationTableCheckDefinitions(db, engine, "backup_asset_automation")
	usedCheck := "used IN (0, 1)"
	if engine == "postgres" {
		usedCheck = "used = ANY (ARRAY[0, 1])"
	}
	if err != nil || !migrationCheckMultisetExact(engine, checks, []string{"slot = 1", usedCheck}) {
		return fail()
	}
	checks, err = migrationTableCheckDefinitions(db, engine, "backup_asset_auto_links")
	if err != nil || len(checks) != 0 {
		return fail()
	}
	var rows, used int
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(used), -1) FROM backup_asset_automation WHERE slot = 1`).Scan(&rows, &used); err != nil || rows != 1 || (used != 0 && used != 1) {
		return fail()
	}
	var source []byte
	if engine == "sqlite" {
		source, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000108_backup_asset_automation.up.sql")
	} else {
		source, err = postgresMigrationsFS.ReadFile("migrations/postgres/000108_backup_asset_automation.up.sql")
	}
	if err != nil {
		return fail()
	}
	text := string(source)
	if engine == "sqlite" {
		for _, item := range []struct{ table, name string }{
			{"backup_asset_automation", "trg_backup_asset_automation_no_insert"},
			{"backup_asset_automation", "trg_backup_asset_automation_no_delete"},
			{"backup_asset_automation", "trg_backup_asset_automation_monotonic"},
			{"backup_asset_auto_links", "trg_backup_asset_auto_links_used"},
			{"schema_migrations", "trg_backup_asset_automation_downgrade_insert"},
			{"schema_migrations", "trg_backup_asset_automation_downgrade_update"},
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
		{"backup_asset_automation", "trg_backup_asset_automation_immutable", "backup_asset_automation_immutable", 27},
		{"backup_asset_auto_links", "trg_backup_asset_auto_links_used", "backup_asset_auto_links_mark_used", 5},
		{"schema_migrations", "trg_backup_asset_automation_downgrade_admission", "backup_asset_automation_downgrade_admission", 23},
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
