package database

import (
	"database/sql"
	"errors"
	"strings"
)

// validateRecoveryDeliverySchema checks the real constraints and guard bodies,
// including the metadata admission guard used before golang-migrate marks down dirty.
func validateRecoveryDeliverySchema(db *sql.DB, engine string) error {
	fail := func() error { return errors.New("invalid_recovery_delivery_schema") }
	const table = "backup_asset_recovery_deliveries"
	if engine != "sqlite" && engine != "postgres" {
		return fail()
	}
	count, err := migrationColumnCount(db, engine, table)
	if err != nil || count != 17 {
		return fail()
	}
	for _, want := range []struct {
		name, sqliteType, postgresType, defaultValue string
		maxLength                                    int64
		nullable                                     bool
	}{
		{"job_id", "text", "character varying", "", 32, false},
		{"requester_id", "integer", "bigint", "", 0, false},
		{"start_idempotency_key_digest", "text", "text", "", 0, false},
		{"start_intent_digest", "text", "text", "", 0, false},
		{"start_proof_digest", "text", "text", "", 0, false},
		{"start_session_digest", "text", "text", "", 0, false},
		{"intent_digest", "text", "text", "", 0, false},
		{"encrypted_destination", "text", "text", "", 0, false},
		{"launch_manifest_digest", "text", "text", "''", 0, false},
		{"phase", "text", "text", "", 0, false},
		{"publication_evidence_digest", "text", "text", "''", 0, false},
		{"published_at", "datetime", "timestamp with time zone", "", 0, true},
		{"encrypted_execution_receipts", "text", "text", "''", 0, false},
		{"failure_code", "text", "text", "''", 0, false},
		{"revision", "integer", "bigint", "1", 0, false},
		{"created_at", "datetime", "timestamp with time zone", "", 0, false},
		{"updated_at", "datetime", "timestamp with time zone", "", 0, false},
	} {
		got, err := migrationColumnContractOf(db, engine, table, want.name)
		wantType := want.sqliteType
		if engine == "postgres" {
			wantType = want.postgresType
		}
		if err != nil || got.dataType != wantType || got.notNull == want.nullable ||
			(engine == "postgres" && got.maxLength != want.maxLength) ||
			strings.TrimSuffix(normalizeMigrationSQLToken(got.defaultSQL), "::text") != want.defaultValue {
			return fail()
		}
	}
	keys, err := migrationPrimaryKeyColumns(db, engine, table)
	if err != nil || !sameMigrationIndexColumns(keys, []string{"job_id"}) {
		return fail()
	}
	foreignKeys, err := migrationForeignKeyCount(db, engine, table)
	if err != nil || foreignKeys != 2 {
		return fail()
	}
	var foreignKeyOK bool
	if engine == "sqlite" {
		err = db.QueryRow(`SELECT count(*) = 2 FROM pragma_foreign_key_list('backup_asset_recovery_deliveries') WHERE on_update = 'NO ACTION' AND on_delete = 'RESTRICT' AND "match" = 'NONE' AND (("from" = 'job_id' AND "table" = 'backup_asset_recovery_jobs' AND "to" = 'id') OR ("from" = 'requester_id' AND "table" = 'users' AND "to" = 'id'))`).Scan(&foreignKeyOK)
	} else {
		err = db.QueryRow(`SELECT count(*) = 2 FROM pg_constraint WHERE conrelid = 'backup_asset_recovery_deliveries'::regclass AND contype = 'f' AND convalidated AND confupdtype = 'a' AND confdeltype = 'r' AND confmatchtype = 's' AND NOT condeferrable AND NOT condeferred AND ((confrelid = 'backup_asset_recovery_jobs'::regclass AND pg_get_constraintdef(oid) = 'FOREIGN KEY (job_id) REFERENCES backup_asset_recovery_jobs(id) ON DELETE RESTRICT') OR (confrelid = 'users'::regclass AND pg_get_constraintdef(oid) = 'FOREIGN KEY (requester_id) REFERENCES users(id) ON DELETE RESTRICT'))`).Scan(&foreignKeyOK)
	}
	if err != nil || !foreignKeyOK {
		return fail()
	}
	for _, item := range []struct {
		name    string
		columns []string
	}{
		{"idx_recovery_delivery_requester_start_key", []string{"requester_id", "start_idempotency_key_digest"}},
		{"idx_recovery_delivery_start_proof", []string{"start_proof_digest"}},
	} {
		index, err := migrationIndexContractOf(db, engine, table, item.name)
		if err != nil || !migrationIndexUsable(index) || !index.unique || index.predicate != "" || !sameMigrationIndexColumns(index.columns, item.columns) {
			return fail()
		}
	}

	var source []byte
	if engine == "sqlite" {
		source, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000104_recovery_deliveries.up.sql")
	} else {
		source, err = postgresMigrationsFS.ReadFile("migrations/postgres/000104_recovery_deliveries.up.sql")
	}
	if err != nil {
		return fail()
	}
	text := string(source)
	checks, err := migrationTableCheckDefinitions(db, engine, table)
	if err != nil {
		return fail()
	}
	var expected []string
	if engine == "sqlite" {
		start := strings.Index(text, "CREATE TABLE "+table+" (")
		end := strings.Index(text, "\n);\n")
		if start < 0 || end < start {
			return fail()
		}
		expected = migrationExtractCheckExpressions(text[start:end])
	} else {
		expected = []string{
			"requester_id > 0",
			"start_idempotency_key_digest ~ '^[0-9a-f]{64}$'",
			"start_intent_digest ~ '^[0-9a-f]{64}$'",
			"start_proof_digest ~ '^[0-9a-f]{64}$'",
			"start_session_digest ~ '^[0-9a-f]{64}$'",
			"intent_digest ~ '^[0-9a-f]{64}$'",
			"length(encrypted_destination) > 0",
			"launch_manifest_digest = '' OR launch_manifest_digest ~ '^[0-9a-f]{64}$'",
			"phase = ANY (ARRAY['awaiting_files', 'publishing', 'published', 'starting', 'checking', 'succeeded', 'failed', 'unknown'])",
			"publication_evidence_digest = '' OR publication_evidence_digest ~ '^[0-9a-f]{64}$'",
			"length(failure_code) <= 64",
			"failure_code = '' OR phase = 'failed' OR phase = 'unknown'",
			"revision > 0",
			"publication_evidence_digest <> '' OR published_at IS NULL",
			"publication_evidence_digest = '' OR published_at IS NOT NULL",
			"phase <> 'published' OR publication_evidence_digest <> ''",
			"phase <> 'starting' OR publication_evidence_digest <> ''",
			"phase <> 'checking' OR publication_evidence_digest <> ''",
			"phase <> 'succeeded' OR publication_evidence_digest <> ''",
			"phase <> 'starting' OR launch_manifest_digest <> ''",
			"phase <> 'checking' OR launch_manifest_digest <> ''",
		}
	}
	if !migrationCheckMultisetExact(engine, checks, expected) {
		return fail()
	}

	if engine == "sqlite" {
		for _, item := range []struct{ table, name string }{
			{table, "trg_recovery_delivery_requester_owner"},
			{table, "trg_recovery_delivery_no_replace_binding"},
			{table, "trg_recovery_delivery_immutable"},
			{table, "trg_recovery_delivery_no_delete"},
			{"schema_migrations", "trg_recovery_delivery_downgrade_insert"},
			{"schema_migrations", "trg_recovery_delivery_downgrade_update"},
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
		{table, "trg_recovery_delivery_requester_owner", "recovery_delivery_requester_owner", 7},
		{table, "trg_recovery_delivery_immutable", "recovery_delivery_immutable", 19},
		{table, "trg_recovery_delivery_no_delete", "recovery_delivery_no_delete", 11},
		{"schema_migrations", "trg_recovery_delivery_downgrade_admission", "recovery_delivery_downgrade_admission", 23},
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
