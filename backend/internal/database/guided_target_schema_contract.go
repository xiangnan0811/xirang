package database

import (
	"database/sql"
	"errors"
	"strings"
)

func validateGuidedTargetSchema(db *sql.DB, engine string) error {
	fail := func() error { return errors.New("invalid_guided_target_schema") }
	const table = "backup_asset_guided_targets"
	if engine != "sqlite" && engine != "postgres" {
		return fail()
	}
	count, err := migrationColumnCount(db, engine, table)
	if err != nil || count != 8 {
		return fail()
	}
	for _, want := range []struct {
		name, sqlite, postgres string
		length                 int64
	}{
		{"plan_id", "text", "character varying", 32},
		{"target_node_id", "integer", "bigint", 0},
		{"target_root_id", "text", "character varying", 32},
		{"encrypted_leaf", "text", "text", 0},
		{"parent_device", "text", "text", 0},
		{"parent_inode", "text", "text", 0},
		{"parent_mount_id", "text", "text", 0},
		{"created_at", "datetime", "timestamp with time zone", 0},
	} {
		col, err := migrationColumnContractOf(db, engine, table, want.name)
		typ := want.sqlite
		if engine == "postgres" {
			typ = want.postgres
		}
		if err != nil || col.dataType != typ || !col.notNull || col.defaultSQL != "" || (engine == "postgres" && col.maxLength != want.length) {
			return fail()
		}
	}
	keys, err := migrationPrimaryKeyColumns(db, engine, table)
	if err != nil || !sameMigrationIndexColumns(keys, []string{"plan_id"}) {
		return fail()
	}
	count, err = migrationForeignKeyCount(db, engine, table)
	if err != nil || count != 1 {
		return fail()
	}
	var fk bool
	if engine == "sqlite" {
		err = db.QueryRow(`SELECT count(*) = 1 FROM pragma_foreign_key_list('backup_asset_guided_targets') WHERE "from" = 'plan_id' AND "table" = 'backup_asset_recovery_plans' AND "to" = 'id' AND on_update = 'NO ACTION' AND on_delete = 'RESTRICT' AND "match" = 'NONE'`).Scan(&fk)
	} else {
		err = db.QueryRow(`SELECT count(*) = 1 FROM pg_constraint WHERE conrelid = 'backup_asset_guided_targets'::regclass AND contype = 'f' AND convalidated AND confupdtype = 'a' AND confdeltype = 'r' AND confmatchtype = 's' AND NOT condeferrable AND NOT condeferred AND confrelid = 'backup_asset_recovery_plans'::regclass AND pg_get_constraintdef(oid) = 'FOREIGN KEY (plan_id) REFERENCES backup_asset_recovery_plans(id) ON DELETE RESTRICT'`).Scan(&fk)
	}
	if err != nil || !fk {
		return fail()
	}
	index, err := migrationIndexContractOf(db, engine, table, "idx_guided_target_root")
	if err != nil || !migrationIndexUsable(index) || !index.unique || index.predicate != "" || !sameMigrationIndexColumns(index.columns, []string{"target_root_id"}) {
		return fail()
	}
	var source []byte
	if engine == "sqlite" {
		source, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000105_guided_targets.up.sql")
	} else {
		source, err = postgresMigrationsFS.ReadFile("migrations/postgres/000105_guided_targets.up.sql")
	}
	if err != nil {
		return fail()
	}
	text := string(source)
	checks, err := migrationTableCheckDefinitions(db, engine, table)
	if err != nil {
		return fail()
	}
	if engine == "sqlite" {
		start := strings.Index(text, "CREATE TABLE "+table+" (")
		end := strings.Index(text, "\n);\n")
		if start < 0 || end < start || !migrationCheckMultisetExact(engine, checks, migrationExtractCheckExpressions(text[start:end])) {
			return fail()
		}
		for _, item := range []struct{ table, name string }{
			{table, "trg_guided_target_plan"}, {table, "trg_guided_target_no_replace"},
			{"backup_asset_recovery_plans", "trg_guided_target_plan_immutable"},
			{table, "trg_guided_target_no_update"}, {table, "trg_guided_target_no_delete"},
			{"schema_migrations", "trg_guided_target_downgrade_insert"}, {"schema_migrations", "trg_guided_target_downgrade_update"},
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
	expected := []string{
		"target_node_id > 0",
		"length(target_root_id) >= 1 AND length(target_root_id) <= 32",
		"length(encrypted_leaf) > 0",
		"parent_device ~ '^(0|[1-9][0-9]{0,19})$' AND (length(parent_device) < 20 OR parent_device <= '18446744073709551615')",
		"parent_inode ~ '^(0|[1-9][0-9]{0,19})$' AND (length(parent_inode) < 20 OR parent_inode <= '18446744073709551615')",
		"parent_mount_id ~ '^(0|[1-9][0-9]{0,19})$' AND (length(parent_mount_id) < 20 OR parent_mount_id <= '18446744073709551615')",
	}
	if !migrationCheckMultisetExact(engine, checks, expected) {
		return fail()
	}
	for _, item := range []struct {
		table, name, function string
		kind                  int
	}{
		{table, "trg_guided_target_plan", "guided_target_plan", 7},
		{"backup_asset_recovery_plans", "trg_guided_target_plan_immutable", "guided_target_plan_immutable", 19},
		{table, "trg_guided_target_no_update", "guided_target_immutable", 19},
		{table, "trg_guided_target_no_delete", "guided_target_immutable", 11},
		{"schema_migrations", "trg_guided_target_downgrade_admission", "guided_target_downgrade_admission", 23},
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
