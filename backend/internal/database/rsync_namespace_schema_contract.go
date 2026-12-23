package database

import (
	"database/sql"
	"errors"
	"strings"
)

func validateRsyncNamespaceSchema(db *sql.DB, engine string) error {
	fail := func() error { return errors.New("invalid_rsync_namespace_schema") }
	if engine != "sqlite" && engine != "postgres" {
		return fail()
	}
	column, err := migrationColumnContractOf(db, engine, "recovery_points", "encrypted_rsync_namespace")
	if err != nil || column.dataType != "text" || column.notNull || column.defaultSQL != "" {
		return fail()
	}
	count, err := migrationColumnCount(db, engine, "rsync_namespace_usage")
	if err != nil || count != 1 {
		return fail()
	}
	column, err = migrationColumnContractOf(db, engine, "rsync_namespace_usage", "id")
	if err != nil || column.dataType != "integer" || column.defaultSQL != "" || (engine == "postgres" && !column.notNull) {
		return fail()
	}
	keys, err := migrationPrimaryKeyColumns(db, engine, "rsync_namespace_usage")
	if err != nil || !sameMigrationIndexColumns(keys, []string{"id"}) {
		return fail()
	}
	checks, err := migrationTableCheckDefinitions(db, engine, "rsync_namespace_usage")
	if err != nil || !migrationCheckMultisetExact(engine, checks, []string{"id = 1"}) {
		return fail()
	}
	var source []byte
	if engine == "sqlite" {
		source, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000106_rsync_namespace.up.sql")
	} else {
		source, err = postgresMigrationsFS.ReadFile("migrations/postgres/000106_rsync_namespace.up.sql")
	}
	if err != nil {
		return fail()
	}
	text := string(source)
	if engine == "sqlite" {
		for _, item := range []struct{ table, name string }{
			{"rsync_namespace_usage", "trg_rsync_namespace_usage_no_delete"},
			{"rsync_namespace_usage", "trg_rsync_namespace_usage_no_update"},
			{"recovery_points", "trg_rsync_namespace_insert"},
			{"recovery_points", "trg_rsync_namespace_used"},
			{"recovery_points", "trg_rsync_namespace_immutable"},
			{"schema_migrations", "trg_rsync_namespace_downgrade_insert"},
			{"schema_migrations", "trg_rsync_namespace_downgrade_update"},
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
		{"rsync_namespace_usage", "trg_rsync_namespace_usage_immutable", "rsync_namespace_usage_immutable", 27},
		{"recovery_points", "trg_rsync_namespace_point_guard", "rsync_namespace_point_guard", 23},
		{"schema_migrations", "trg_rsync_namespace_downgrade_admission", "rsync_namespace_downgrade_admission", 23},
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
