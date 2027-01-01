package database

import (
	"database/sql"
	"errors"
	"strings"
)

func validateTaskBackupSourceNodesSchema(db *sql.DB, engine string) error {
	fail := func() error { return errors.New("invalid_task_backup_source_nodes_schema") }
	if engine != "sqlite" && engine != "postgres" {
		return fail()
	}
	for _, table := range []string{"task_backup_source_nodes", "task_run_source_nodes", "task_cache_source_nodes", "alert_source_nodes", "traffic_sample_source_nodes", "task_backup_source_nodes_usage", "recovery_followups", "recovery_followup_preparations"} {
		exists, err := migrationRelationExists(db, engine, table, "table")
		if err != nil || !exists {
			return fail()
		}
	}
	for _, name := range []string{"task_id", "node_id"} {
		column, err := migrationColumnContractOf(db, engine, "task_backup_source_nodes", name)
		typ := "integer"
		if engine == "postgres" {
			typ = "bigint"
		}
		if err != nil || column.dataType != typ || !column.notNull || column.defaultSQL != "" {
			return fail()
		}
	}
	for _, name := range []string{"run_id", "node_id"} {
		column, err := migrationColumnContractOf(db, engine, "task_run_source_nodes", name)
		typ := "integer"
		if engine == "postgres" {
			typ = "bigint"
		}
		if err != nil || column.dataType != typ || !column.notNull || column.defaultSQL != "" {
			return fail()
		}
	}
	for _, item := range []struct{ table, id, parent string }{
		{"task_cache_source_nodes", "task_id", "tasks"},
		{"alert_source_nodes", "alert_id", "alerts"},
		{"traffic_sample_source_nodes", "sample_id", "task_traffic_samples"},
	} {
		columns := []string{item.id, "node_id"}
		if item.table == "task_cache_source_nodes" {
			columns = append(columns, "run_id")
			field, err := migrationColumnContractOf(db, engine, item.table, "cache_field")
			if err != nil || field.dataType != "text" || !field.notNull || field.defaultSQL != "" {
				return fail()
			}
		}
		for _, name := range columns {
			column, err := migrationColumnContractOf(db, engine, item.table, name)
			typ := "integer"
			if engine == "postgres" {
				typ = "bigint"
			}
			if err != nil || column.dataType != typ || !column.notNull || column.defaultSQL != "" {
				return fail()
			}
		}
		checks, err := migrationTableCheckDefinitions(db, engine, item.table)
		if err != nil || len(checks) != 0 {
			return fail()
		}
		count, err := migrationForeignKeyCount(db, engine, item.table)
		if err != nil || count != 1 {
			return fail()
		}
		var valid bool
		if engine == "sqlite" {
			err = db.QueryRow(`SELECT count(*) = 1 FROM pragma_foreign_key_list(?) WHERE "from" = ? AND "table" = ? AND "to" = 'id' AND on_update = 'NO ACTION' AND on_delete = 'CASCADE' AND "match" = 'NONE'`, item.table, item.id, item.parent).Scan(&valid)
		} else {
			err = db.QueryRow(`SELECT count(*) = 1 FROM pg_constraint WHERE conrelid = to_regclass($1) AND convalidated AND contype = 'f' AND confupdtype = 'a' AND confmatchtype = 's' AND NOT condeferrable AND NOT condeferred AND confrelid = to_regclass($2) AND confdeltype = 'c' AND pg_get_constraintdef(oid) = $3`, item.table, item.parent, "FOREIGN KEY ("+item.id+") REFERENCES "+item.parent+"(id) ON DELETE CASCADE").Scan(&valid)
		}
		if err != nil || !valid {
			return fail()
		}
	}
	whole, err := migrationColumnContractOf(db, engine, "backup_asset_recovery_plans", "whole_tree")
	if err != nil || whole.dataType != "boolean" || !whole.notNull || normalizeMigrationSQLToken(whole.defaultSQL) != "false" {
		return fail()
	}
	if engine == "sqlite" {
		constraints, err := migrationTableCheckDefinitions(db, engine, "backup_asset_recovery_plans")
		if err != nil {
			return fail()
		}
		found := false
		for _, check := range constraints {
			if migrationCheckMultisetExact(engine, []migrationCheckDefinition{check}, []string{"whole_tree IN (0, 1)"}) {
				found = true
				break
			}
		}
		if !found {
			return fail()
		}
	}
	pauseColumn, err := migrationColumnContractOf(db, engine, "task_run_source_nodes", "pause_writers")
	if err != nil || pauseColumn.dataType != "boolean" || !pauseColumn.notNull || normalizeMigrationSQLToken(pauseColumn.defaultSQL) != "false" {
		return fail()
	}
	for _, item := range []struct {
		table string
		count int
		keys  []string
	}{
		{"task_backup_source_nodes", 2, []string{"task_id", "node_id"}},
		{"task_run_source_nodes", 3, []string{"run_id", "node_id"}},
		{"task_cache_source_nodes", 4, []string{"task_id", "cache_field", "node_id"}},
		{"alert_source_nodes", 2, []string{"alert_id", "node_id"}},
		{"traffic_sample_source_nodes", 2, []string{"sample_id", "node_id"}},
		{"task_backup_source_nodes_usage", 1, []string{"id"}},
		{"recovery_followups", 7, []string{"job_id"}},
		{"recovery_followup_preparations", 6, []string{"job_id"}},
	} {
		count, err := migrationColumnCount(db, engine, item.table)
		if err != nil || count != item.count {
			return fail()
		}
		keys, err := migrationPrimaryKeyColumns(db, engine, item.table)
		if err != nil || !sameMigrationIndexColumns(keys, item.keys) {
			return fail()
		}
	}
	for _, item := range []struct {
		name, sqliteType, postgresType string
		length                         int64
	}{
		{"job_id", "text", "character varying", 32},
		{"requester_id", "bigint", "bigint", 0},
		{"action", "text", "character varying", 16},
		{"source_task_id", "bigint", "bigint", 0},
		{"task_id", "bigint", "bigint", 0},
		{"created_at", "datetime", "timestamp with time zone", 0},
	} {
		column, err := migrationColumnContractOf(db, engine, "recovery_followups", item.name)
		typ := item.sqliteType
		if engine == "postgres" {
			typ = item.postgresType
		}
		if err != nil || column.dataType != typ || !column.notNull || column.defaultSQL != "" || (engine == "postgres" && column.maxLength != item.length) {
			return fail()
		}
	}
	evidenceColumn, err := migrationColumnContractOf(db, engine, "recovery_followups", "encrypted_source_evidence")
	if err != nil || evidenceColumn.dataType != "text" || !evidenceColumn.notNull || (evidenceColumn.defaultSQL != "''" && evidenceColumn.defaultSQL != "''::text") {
		return fail()
	}
	for _, item := range []struct {
		name, sqliteType, postgresType string
		length                         int64
	}{
		{"job_id", "text", "character varying", 32},
		{"requester_id", "bigint", "bigint", 0},
		{"source_task_id", "bigint", "bigint", 0},
		{"task_id", "bigint", "bigint", 0},
		{"source_revision", "text", "text", 0},
		{"task_revision", "text", "text", 0},
	} {
		column, err := migrationColumnContractOf(db, engine, "recovery_followup_preparations", item.name)
		typ := item.sqliteType
		if engine == "postgres" {
			typ = item.postgresType
		}
		if err != nil || column.dataType != typ || !column.notNull || column.defaultSQL != "" || (engine == "postgres" && column.maxLength != item.length) {
			return fail()
		}
	}
	preparationIndex, err := migrationIndexContractOf(db, engine, "recovery_followup_preparations", "idx_recovery_followup_preparations_task")
	if err != nil || !preparationIndex.valid || !preparationIndex.ready || !preparationIndex.live || !preparationIndex.unique || preparationIndex.predicate != "" || !sameMigrationIndexColumns(preparationIndex.columns, []string{"task_id"}) {
		return fail()
	}
	preparationChecks, err := migrationTableCheckDefinitions(db, engine, "recovery_followup_preparations")
	if err != nil || len(preparationChecks) != 0 {
		return fail()
	}
	preparationKeys, err := migrationForeignKeyCount(db, engine, "recovery_followup_preparations")
	if err != nil || preparationKeys != 0 {
		return fail()
	}
	checks, err := migrationTableCheckDefinitions(db, engine, "recovery_followups")
	actionCheck := "action IN ('migrate', 'create')"
	if engine == "postgres" {
		actionCheck = "action = ANY (ARRAY['migrate', 'create'])"
	}
	if err != nil || !migrationCheckMultisetExact(engine, checks, []string{actionCheck}) {
		return fail()
	}
	count, err := migrationForeignKeyCount(db, engine, "recovery_followups")
	if err != nil || count != 0 {
		return fail()
	}
	column, err := migrationColumnContractOf(db, engine, "task_backup_source_nodes_usage", "id")
	if err != nil || column.dataType != "integer" || column.defaultSQL != "" || (engine == "postgres" && !column.notNull) {
		return fail()
	}
	checks, err = migrationTableCheckDefinitions(db, engine, "task_backup_source_nodes_usage")
	if err != nil || !migrationCheckMultisetExact(engine, checks, []string{"id = 1"}) {
		return fail()
	}
	checks, err = migrationTableCheckDefinitions(db, engine, "task_backup_source_nodes")
	if err != nil || len(checks) != 0 {
		return fail()
	}
	var consistent bool
	if err := db.QueryRow(`SELECT NOT (EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE whole_tree) OR EXISTS (SELECT 1 FROM task_backup_source_nodes) OR EXISTS (SELECT 1 FROM task_run_source_nodes) OR EXISTS (SELECT 1 FROM task_cache_source_nodes) OR EXISTS (SELECT 1 FROM alert_source_nodes) OR EXISTS (SELECT 1 FROM traffic_sample_source_nodes) OR EXISTS (SELECT 1 FROM recovery_followups) OR EXISTS (SELECT 1 FROM recovery_followup_preparations)) OR EXISTS (SELECT 1 FROM task_backup_source_nodes_usage WHERE id = 1)`).Scan(&consistent); err != nil || !consistent {
		return fail()
	}
	count, err = migrationForeignKeyCount(db, engine, "task_backup_source_nodes")
	if err != nil || count != 2 {
		return fail()
	}
	count, err = migrationForeignKeyCount(db, engine, "task_backup_source_nodes_usage")
	if err != nil || count != 0 {
		return fail()
	}
	var validKeys bool
	if engine == "sqlite" {
		err = db.QueryRow(`SELECT (SELECT count(*) FROM pragma_foreign_key_list('task_backup_source_nodes') WHERE "from" = 'task_id' AND "table" = 'tasks' AND "to" = 'id' AND on_update = 'NO ACTION' AND on_delete = 'CASCADE' AND "match" = 'NONE') = 1 AND (SELECT count(*) FROM pragma_foreign_key_list('task_backup_source_nodes') WHERE "from" = 'node_id' AND "table" = 'nodes' AND "to" = 'id' AND on_update = 'NO ACTION' AND on_delete = 'RESTRICT' AND "match" = 'NONE') = 1`).Scan(&validKeys)
	} else {
		err = db.QueryRow(`SELECT (SELECT count(*) FROM pg_constraint WHERE conrelid = 'task_backup_source_nodes'::regclass AND convalidated AND contype = 'f' AND confupdtype = 'a' AND confmatchtype = 's' AND NOT condeferrable AND NOT condeferred AND ((confrelid = 'tasks'::regclass AND confdeltype = 'c' AND pg_get_constraintdef(oid) = 'FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE') OR (confrelid = 'nodes'::regclass AND confdeltype = 'r' AND pg_get_constraintdef(oid) = 'FOREIGN KEY (node_id) REFERENCES nodes(id) ON DELETE RESTRICT'))) = 2`).Scan(&validKeys)
	}
	if err != nil || !validKeys {
		return fail()
	}
	checks, err = migrationTableCheckDefinitions(db, engine, "task_run_source_nodes")
	if err != nil || len(checks) != 0 {
		return fail()
	}
	count, err = migrationForeignKeyCount(db, engine, "task_run_source_nodes")
	if err != nil || count != 1 {
		return fail()
	}
	if engine == "sqlite" {
		err = db.QueryRow(`SELECT count(*) = 1 FROM pragma_foreign_key_list('task_run_source_nodes') WHERE "from" = 'run_id' AND "table" = 'task_runs' AND "to" = 'id' AND on_update = 'NO ACTION' AND on_delete = 'CASCADE' AND "match" = 'NONE'`).Scan(&validKeys)
	} else {
		err = db.QueryRow(`SELECT count(*) = 1 FROM pg_constraint WHERE conrelid = 'task_run_source_nodes'::regclass AND convalidated AND contype = 'f' AND confupdtype = 'a' AND confmatchtype = 's' AND NOT condeferrable AND NOT condeferred AND confrelid = 'task_runs'::regclass AND confdeltype = 'c' AND pg_get_constraintdef(oid) = 'FOREIGN KEY (run_id) REFERENCES task_runs(id) ON DELETE CASCADE'`).Scan(&validKeys)
	}
	if err != nil || !validKeys {
		return fail()
	}
	runIndex, err := migrationIndexContractOf(db, engine, "task_run_source_nodes", "idx_task_run_source_nodes_node")
	if err != nil || !runIndex.valid || !runIndex.ready || !runIndex.live || runIndex.unique || runIndex.predicate != "" || !sameMigrationIndexColumns(runIndex.columns, []string{"node_id"}) {
		return fail()
	}
	index, err := migrationIndexContractOf(db, engine, "task_backup_source_nodes", "idx_task_backup_source_nodes_node")
	if err != nil || !index.valid || !index.ready || !index.live || index.unique || index.predicate != "" || !sameMigrationIndexColumns(index.columns, []string{"node_id"}) {
		return fail()
	}
	var source []byte
	if engine == "sqlite" {
		source, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000110_task_backup_source_nodes.up.sql")
	} else {
		source, err = postgresMigrationsFS.ReadFile("migrations/postgres/000110_task_backup_source_nodes.up.sql")
	}
	if err != nil {
		return fail()
	}
	text := string(source)
	if engine == "sqlite" {
		for _, item := range []struct{ table, name string }{
			{"backup_asset_recovery_plans", "trg_recovery_plans_whole_tree_used"},
			{"backup_asset_recovery_plans", "trg_recovery_plans_whole_tree_immutable"},
			{"task_backup_source_nodes_usage", "trg_task_backup_source_nodes_usage_no_delete"},
			{"task_backup_source_nodes_usage", "trg_task_backup_source_nodes_usage_no_update"},
			{"task_backup_source_nodes", "trg_task_backup_source_nodes_used"},
			{"task_run_source_nodes", "trg_task_run_source_nodes_used"},
			{"task_cache_source_nodes", "trg_task_cache_source_nodes_used"},
			{"alert_source_nodes", "trg_alert_source_nodes_used"},
			{"traffic_sample_source_nodes", "trg_traffic_sample_source_nodes_used"},
			{"recovery_followups", "trg_recovery_followups_used"},
			{"recovery_followup_preparations", "trg_recovery_followup_preparations_used"},
			{"schema_migrations", "trg_task_backup_source_nodes_downgrade_insert"},
			{"schema_migrations", "trg_task_backup_source_nodes_downgrade_update"},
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
		{"backup_asset_recovery_plans", "trg_recovery_plans_whole_tree_guard", "recovery_plans_whole_tree_guard", 21},
		{"task_backup_source_nodes_usage", "trg_task_backup_source_nodes_usage_immutable", "task_backup_source_nodes_usage_immutable", 27},
		{"task_backup_source_nodes", "trg_task_backup_source_nodes_used", "task_backup_source_nodes_mark_used", 5},
		{"task_run_source_nodes", "trg_task_run_source_nodes_used", "task_backup_source_nodes_mark_used", 5},
		{"task_cache_source_nodes", "trg_task_cache_source_nodes_used", "task_backup_source_nodes_mark_used", 5},
		{"alert_source_nodes", "trg_alert_source_nodes_used", "task_backup_source_nodes_mark_used", 5},
		{"traffic_sample_source_nodes", "trg_traffic_sample_source_nodes_used", "task_backup_source_nodes_mark_used", 5},
		{"recovery_followups", "trg_recovery_followups_used", "task_backup_source_nodes_mark_used", 5},
		{"recovery_followup_preparations", "trg_recovery_followup_preparations_used", "task_backup_source_nodes_mark_used", 5},
		{"schema_migrations", "trg_task_backup_source_nodes_downgrade_admission", "task_backup_source_nodes_downgrade_admission", 23},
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
