package database

import (
	"database/sql"
	"errors"
	"strings"
)

func validateRecoverySplitSchema(db *sql.DB, engine string) error {
	fail := func() error { return errors.New("invalid_recovery_split_schema") }
	if engine != "sqlite" && engine != "postgres" {
		return fail()
	}
	for _, item := range []struct{ table, name string }{
		{"backup_asset_recovery_plans", "database_target_node_id"},
		{"backup_asset_recovery_node_leases", "database_node_id"},
	} {
		col, err := migrationColumnContractOf(db, engine, item.table, item.name)
		if err != nil || col.dataType != "bigint" || !col.notNull || normalizeMigrationSQLToken(col.defaultSQL) != "0" {
			return fail()
		}
	}
	index, err := migrationIndexContractOf(db, engine, "backup_asset_recovery_node_leases", "idx_recovery_node_leases_database_node")
	if err != nil || !migrationIndexUsable(index) || index.unique || index.predicate != "" || !sameMigrationIndexColumns(index.columns, []string{"database_node_id", "state", "lease_expires_at"}) {
		return fail()
	}
	const table = "backup_asset_recovery_split_targets"
	for _, item := range []struct {
		name, sqlite, postgres string
		length                 int64
	}{
		{"plan_id", "text", "character varying", 32}, {"target_node_id", "bigint", "bigint", 0},
		{"binding_digest", "text", "character varying", 64}, {"evidence", "text", "text", 0},
		{"created_at", "datetime", "timestamp with time zone", 0},
	} {
		col, err := migrationColumnContractOf(db, engine, table, item.name)
		typ := item.sqlite
		if engine == "postgres" {
			typ = item.postgres
		}
		if err != nil || col.dataType != typ || !col.notNull || col.defaultSQL != "" || (engine == "postgres" && col.maxLength != item.length) {
			return fail()
		}
	}
	count, err := migrationColumnCount(db, engine, table)
	if err != nil || count != 5 {
		return fail()
	}
	keys, err := migrationPrimaryKeyColumns(db, engine, table)
	if err != nil || !sameMigrationIndexColumns(keys, []string{"plan_id"}) {
		return fail()
	}
	count, err = migrationForeignKeyCount(db, engine, table)
	if err != nil || count != 2 {
		return fail()
	}
	for _, item := range []struct{ column, parent, deletion, code string }{
		{"plan_id", "backup_asset_recovery_plans", "CASCADE", "c"}, {"target_node_id", "nodes", "RESTRICT", "r"},
	} {
		var valid bool
		if engine == "sqlite" {
			err = db.QueryRow(`SELECT count(*) = 1 FROM pragma_foreign_key_list(?) WHERE "from" = ? AND "table" = ? AND "to" = 'id' AND on_update = 'NO ACTION' AND on_delete = ? AND "match" = 'NONE'`, table, item.column, item.parent, item.deletion).Scan(&valid)
		} else {
			err = db.QueryRow(`SELECT count(*) = 1 FROM pg_constraint WHERE conrelid = to_regclass($1) AND contype = 'f' AND convalidated AND confupdtype = 'a' AND confdeltype = $2 AND confmatchtype = 's' AND NOT condeferrable AND NOT condeferred AND confrelid = to_regclass($3) AND pg_get_constraintdef(oid) = $4`, table, item.code, item.parent, "FOREIGN KEY ("+item.column+") REFERENCES "+item.parent+"(id) ON DELETE "+item.deletion).Scan(&valid)
		}
		if err != nil || !valid {
			return fail()
		}
	}
	usage, err := migrationColumnContractOf(db, engine, "recovery_split_usage", "id")
	if err != nil || usage.dataType != "integer" {
		return fail()
	}
	keys, err = migrationPrimaryKeyColumns(db, engine, "recovery_split_usage")
	if err != nil || !sameMigrationIndexColumns(keys, []string{"id"}) {
		return fail()
	}
	var source []byte
	if engine == "sqlite" {
		source, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000111_recovery_split_targets.up.sql")
	} else {
		source, err = postgresMigrationsFS.ReadFile("migrations/postgres/000111_recovery_split_targets.up.sql")
	}
	if err != nil {
		return fail()
	}
	text := string(source)
	const items = "backup_asset_recovery_job_items"
	column, err := migrationColumnContractOf(db, engine, items, "source_only")
	wantType, wantDefault := "integer", "0"
	if engine == "postgres" {
		wantType, wantDefault = "boolean", "false"
	}
	if err != nil || column.dataType != wantType || !column.notNull || normalizeMigrationSQLToken(column.defaultSQL) != wantDefault {
		return fail()
	}
	if engine == "sqlite" {
		start := strings.Index(text, "CREATE TABLE "+items+" (")
		if start < 0 {
			return fail()
		}
		end := strings.Index(text[start:], "\n);")
		checks, checkErr := migrationTableCheckDefinitions(db, engine, items)
		if end < 0 || checkErr != nil || !migrationCheckMultisetExact(engine, checks, migrationExtractCheckExpressions(text[start:start+end])) {
			return fail()
		}
	} else {
		start := strings.Index(text, "ADD CONSTRAINT recovery_job_item_outcome_check CHECK (")
		if start < 0 {
			return fail()
		}
		expected := migrationExtractCheckExpressions(text[start:])
		var definition string
		var valid bool
		err = db.QueryRow(`SELECT pg_get_constraintdef(oid), convalidated FROM pg_constraint WHERE conrelid = to_regclass($1) AND conname = 'recovery_job_item_outcome_check' AND contype = 'c'`, items).Scan(&definition, &valid)
		actual := migrationExtractCheckExpressions(definition)
		if err != nil || !valid || len(expected) != 1 || len(actual) != 1 {
			return fail()
		}
		want := strings.ReplaceAll(expected[0], "IN ('create', 'overwrite')", "= ANY (ARRAY['create', 'overwrite'])")
		if normalizeMigrationCheckExpression(engine, actual[0]) != normalizeMigrationCheckExpression(engine, want) {
			return fail()
		}
	}
	for _, name := range []string{table, "recovery_split_usage"} {
		checks, err := migrationTableCheckDefinitions(db, engine, name)
		if err != nil {
			return fail()
		}
		if engine == "sqlite" {
			start := strings.Index(text, "CREATE TABLE "+name+" (")
			if start < 0 {
				return fail()
			}
			end := strings.Index(text[start:], ");")
			if end < 0 || !migrationCheckMultisetExact(engine, checks, migrationExtractCheckExpressions(text[start:start+end+1])) {
				return fail()
			}
		} else {
			expected := []string{"id = 1"}
			if name == table {
				expected = []string{"target_node_id > 0", "binding_digest ~ '^[0-9a-f]{64}$'", "length(evidence) > 0"}
			}
			if !migrationCheckMultisetExact(engine, checks, expected) {
				return fail()
			}
		}
	}
	var invalid bool
	err = db.QueryRow(`SELECT EXISTS (SELECT 1 FROM backup_asset_recovery_plans p LEFT JOIN backup_asset_recovery_split_targets s ON s.plan_id = p.id WHERE (p.database_target_node_id <> 0 AND (s.plan_id IS NULL OR s.target_node_id <> p.database_target_node_id OR s.binding_digest <> p.binding_digest OR NOT EXISTS (SELECT 1 FROM recovery_split_usage))) OR (p.database_target_node_id = 0 AND s.plan_id IS NOT NULL)) OR EXISTS (SELECT 1 FROM backup_asset_recovery_split_targets s LEFT JOIN backup_asset_recovery_plans p ON p.id = s.plan_id WHERE p.id IS NULL) OR EXISTS (SELECT 1 FROM backup_asset_recovery_node_leases l LEFT JOIN backup_asset_recovery_jobs j ON j.id = l.job_id LEFT JOIN backup_asset_recovery_plans p ON p.id = j.plan_id WHERE p.id IS NULL OR l.database_node_id <> p.database_target_node_id)`).Scan(&invalid)
	if err != nil || invalid {
		return fail()
	}
	err = db.QueryRow(`SELECT EXISTS (SELECT 1 FROM backup_asset_recovery_job_items i LEFT JOIN backup_asset_recovery_jobs j ON j.id = i.job_id AND j.plan_id = i.plan_id LEFT JOIN backup_asset_recovery_plans p ON p.id = j.plan_id LEFT JOIN backup_asset_recovery_split_targets s ON s.plan_id = p.id AND s.target_node_id = p.database_target_node_id AND s.binding_digest = p.binding_digest LEFT JOIN recovery_points r ON r.id = p.recovery_point_id AND r.repository_id = p.repository_id WHERE i.source_only AND (p.id IS NULL OR p.state <> 'executed' OR p.database_target_node_id = 0 OR s.plan_id IS NULL OR r.id IS NULL OR NOT r.composed_source))`).Scan(&invalid)
	if err != nil || invalid {
		return fail()
	}
	if engine == "sqlite" {
		for _, item := range []struct{ table, name string }{
			{"recovery_split_usage", "trg_recovery_split_usage_no_update"}, {"recovery_split_usage", "trg_recovery_split_usage_no_delete"},
			{"backup_asset_recovery_plans", "trg_recovery_split_plan_insert"}, {"backup_asset_recovery_plans", "trg_recovery_split_plan_update"}, {"backup_asset_recovery_plans", "trg_recovery_split_plan_used"},
			{table, "trg_recovery_split_target_insert"}, {table, "trg_recovery_split_target_update"}, {table, "trg_recovery_split_target_delete"},
			{"backup_asset_recovery_node_leases", "trg_recovery_split_lease_insert"}, {"backup_asset_recovery_node_leases", "trg_recovery_split_lease_update"},
			{"schema_migrations", "trg_recovery_split_downgrade_insert"}, {"schema_migrations", "trg_recovery_split_downgrade_update"},
			{items, "trg_recovery_split_source_only_insert"}, {items, "trg_recovery_split_source_only_update"},
			{items, "trg_backup_asset_recovery_job_items_insert_binding"}, {items, "trg_backup_asset_recovery_job_items_binding_immutable"}, {items, "trg_backup_asset_recovery_job_items_projection"},
		} {
			start := strings.Index(text, "CREATE TRIGGER "+item.name)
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
		{"recovery_split_usage", "trg_recovery_split_usage_immutable", "recovery_split_usage_immutable", 27},
		{"backup_asset_recovery_plans", "trg_recovery_split_plan_guard", "recovery_split_plan_guard", 23},
		{table, "trg_recovery_split_target_guard", "recovery_split_target_guard", 31},
		{"backup_asset_recovery_node_leases", "trg_recovery_split_lease_guard", "recovery_split_lease_guard", 23},
		{"schema_migrations", "trg_recovery_split_downgrade_admission", "recovery_split_downgrade_admission", 23},
		{items, "trg_recovery_split_source_only_guard", "recovery_split_source_only_guard", 23},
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
