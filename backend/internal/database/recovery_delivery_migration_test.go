package database

import (
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestRecoveryDeliveryMigrationSQLite(t *testing.T) {
	testRecoveryDeliveryMigration(t, newSQLiteMigrationFixture(t))
}

func TestRecoveryDeliveryMigrationPostgres(t *testing.T) {
	testRecoveryDeliveryMigration(t, newRequiredPostgresMigrationFixture(t))
}

func testRecoveryDeliveryMigration(t *testing.T, f migrationFixture) {
	t.Helper()
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	t.Run("UnusedDownAndReupgrade", func(t *testing.T) {
		m, db := f.openAt(t, 103)
		f.seedRecoveryMigrationAggregate(t, db, "delivery-old-job", 1, now)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 104)
		if err := validateMinimumRecoverySchema(db, f.engine, 104); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM backup_asset_recovery_deliveries`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("existing job was backfilled: count=%d err=%v", count, err)
		}
		if err := m.Steps(-1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 103)
		if databaseTableExists(t, db, f.engine, "backup_asset_recovery_deliveries") {
			t.Fatal("unused downgrade retained delivery table")
		}
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 104)
		if err := validateMinimumRecoverySchema(db, f.engine, 104); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("DeliveryContract", func(t *testing.T) {
		_, db := f.openStateAt(t, 104)
		aggregate := f.seedRecoveryMigrationAggregate(t, db, "delivery", 2, now)
		filesOnly := f.seedRecoveryMigrationAggregate(t, db, "files-only", 3, now)
		table := "backup_asset_recovery_deliveries"
		want := gormColumnNames(t, model.BackupAssetRecoveryDelivery{})
		var got []string
		if f.engine == "sqlite" {
			got = sqliteColumnNames(t, db, table)
			assertSQLiteTimeColumnsHaveNoDefault(t, db, table)
		} else {
			got = postgresColumnNames(t, db, table)
			assertPostgresTableTimeColumnsHaveNoDefault(t, db, table)
		}
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("model/schema mismatch: got=%v want=%v", got, want)
		}

		insert := `INSERT INTO backup_asset_recovery_deliveries
			(job_id, requester_id, start_idempotency_key_digest, start_intent_digest, start_proof_digest, start_session_digest, intent_digest, encrypted_destination, launch_manifest_digest, phase, publication_evidence_digest, published_at, encrypted_execution_receipts, failure_code, revision, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
		digest, launch, proof := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
		startKey, startIntent, startProof, startSession := strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64), strings.Repeat("4", 64)
		valid := []any{aggregate.JobID, aggregate.UserID, startKey, startIntent, startProof, startSession, digest, "enc:destination", launch, "awaiting_files", "", nil, "", "", 1, now, now}
		files := []any{filesOnly.JobID, filesOnly.UserID, startKey, startIntent, strings.Repeat("5", 64), startSession, digest, "enc:destination", "", "awaiting_files", "", nil, "", "", 1, now, now}
		for _, bad := range []struct {
			name  string
			index int
			value any
		}{
			{"missing job", 0, strings.Repeat("f", 32)},
			{"zero requester", 1, 0}, {"wrong requester", 1, filesOnly.UserID}, {"missing requester", 1, 999999999},
			{"short start key", 2, "abc"}, {"nonhex start key", 2, strings.Repeat("z", 64)},
			{"bad start intent", 3, ""}, {"bad start proof", 4, strings.Repeat("z", 64)}, {"bad session", 5, ""},
			{"short intent", 6, "abc"}, {"nonhex intent", 6, strings.Repeat("z", 64)},
			{"empty destination", 7, ""}, {"bad launch", 8, strings.Repeat("X", 64)},
			{"unknown phase", 9, "success"}, {"published without proof", 9, "published"},
			{"bad proof", 10, strings.Repeat("g", 64)}, {"proof without time", 10, proof},
			{"time without proof", 11, now}, {"early failure code", 13, "failed"},
			{"failure too long", 13, strings.Repeat("x", 65)}, {"zero revision", 14, 0},
		} {
			t.Run(bad.name, func(t *testing.T) {
				args := append([]any(nil), valid...)
				args[bad.index] = bad.value
				f.expectExecRejectedInRollback(t, db, insert, args...)
			})
		}
		f.mustExec(t, db, insert, valid...)
		f.expectExecRejectedInRollback(t, db, insert, valid...)
		if f.engine == "sqlite" {
			replacement := append([]any(nil), valid...)
			replacement[7] = "enc:other"
			f.expectExecRejectedInRollback(t, db, strings.Replace(insert, "INSERT INTO", "INSERT OR REPLACE INTO", 1), replacement...)
		}
		duplicateProof := append([]any(nil), files...)
		duplicateProof[4] = startProof
		f.expectExecRejectedInRollback(t, db, insert, duplicateProof...)
		if f.engine == "sqlite" {
			f.expectExecRejectedInRollback(t, db, strings.Replace(insert, "INSERT INTO", "INSERT OR REPLACE INTO", 1), duplicateProof...)
		}
		// Bypass only the owner/REPLACE guards inside a rolled-back fixture so
		// the requester/key unique index itself is exercised across two jobs.
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if f.engine == "sqlite" {
			_, err = tx.Exec(`DROP TRIGGER trg_recovery_delivery_requester_owner; DROP TRIGGER trg_recovery_delivery_no_replace_binding`)
		} else {
			_, err = tx.Exec(`ALTER TABLE backup_asset_recovery_deliveries DISABLE TRIGGER trg_recovery_delivery_requester_owner`)
		}
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		duplicateKey := append([]any(nil), files...)
		duplicateKey[1] = aggregate.UserID
		_, err = tx.Exec(f.bind(insert), duplicateKey...)
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			t.Fatal(rollbackErr)
		}
		if err == nil {
			t.Fatal("duplicate requester/start key accepted")
		}
		for _, mutation := range []struct {
			query string
			value any
		}{
			{"UPDATE backup_asset_recovery_deliveries SET job_id = ? WHERE job_id = ?", filesOnly.JobID},
			{"UPDATE backup_asset_recovery_deliveries SET requester_id = ? WHERE job_id = ?", filesOnly.UserID},
			{"UPDATE backup_asset_recovery_deliveries SET start_idempotency_key_digest = ? WHERE job_id = ?", strings.Repeat("6", 64)},
			{"UPDATE backup_asset_recovery_deliveries SET start_intent_digest = ? WHERE job_id = ?", strings.Repeat("6", 64)},
			{"UPDATE backup_asset_recovery_deliveries SET start_proof_digest = ? WHERE job_id = ?", strings.Repeat("6", 64)},
			{"UPDATE backup_asset_recovery_deliveries SET start_session_digest = ? WHERE job_id = ?", strings.Repeat("6", 64)},
			{"UPDATE backup_asset_recovery_deliveries SET intent_digest = ? WHERE job_id = ?", strings.Repeat("d", 64)},
			{"UPDATE backup_asset_recovery_deliveries SET encrypted_destination = ? WHERE job_id = ?", "enc:other"},
			{"UPDATE backup_asset_recovery_deliveries SET launch_manifest_digest = ? WHERE job_id = ?", ""},
		} {
			f.expectExecRejectedInRollback(t, db, mutation.query, mutation.value, aggregate.JobID)
		}
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_deliveries SET phase = 'failed', failure_code = ? WHERE job_id = ?`, strings.Repeat("x", 65), aggregate.JobID)
		f.expectExecAcceptedInRollback(t, db, `UPDATE backup_asset_recovery_deliveries SET phase = 'unknown', failure_code = 'ambiguous' WHERE job_id = ?`, aggregate.JobID)
		f.mustExec(t, db, `UPDATE backup_asset_recovery_deliveries SET phase = 'publishing', revision = 2, encrypted_execution_receipts = 'enc:receipt' WHERE job_id = ?`, aggregate.JobID)
		f.mustExec(t, db, `UPDATE backup_asset_recovery_deliveries SET phase = 'published', publication_evidence_digest = ?, published_at = ?, revision = 3 WHERE job_id = ?`, proof, now, aggregate.JobID)
		f.mustExec(t, db, `UPDATE backup_asset_recovery_deliveries SET phase = 'starting', revision = 4 WHERE job_id = ?`, aggregate.JobID)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_deliveries SET publication_evidence_digest = ? WHERE job_id = ?`, strings.Repeat("d", 64), aggregate.JobID)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_deliveries SET publication_evidence_digest = '', published_at = NULL WHERE job_id = ?`, aggregate.JobID)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_deliveries SET published_at = ? WHERE job_id = ?`, now.Add(time.Second), aggregate.JobID)
		if f.engine == "sqlite" {
			f.expectExecRejectedInRollback(t, db, strings.Replace(insert, "INSERT INTO", "INSERT OR REPLACE INTO", 1), valid...)
		}
		f.mustExec(t, db, `UPDATE backup_asset_recovery_deliveries SET phase = 'unknown', failure_code = 'ambiguous', revision = 5 WHERE job_id = ?`, aggregate.JobID)
		var timestamp time.Time
		var evidence, receipts string
		if err := db.QueryRow(f.bind(`SELECT published_at, publication_evidence_digest, encrypted_execution_receipts FROM backup_asset_recovery_deliveries WHERE job_id = ?`), aggregate.JobID).Scan(&timestamp, &evidence, &receipts); err != nil {
			t.Fatal(err)
		}
		if !timestamp.Equal(now) || timestamp.Location() != time.UTC || evidence != proof || receipts != "enc:receipt" {
			t.Fatalf("publication or receipts not retained: timestamp=%v evidence=%q receipts=%q", timestamp, evidence, receipts)
		}
		f.mustExec(t, db, insert, files...)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_deliveries SET phase = 'starting', publication_evidence_digest = ?, published_at = ? WHERE job_id = ?`, proof, now, filesOnly.JobID)
		f.mustExec(t, db, `UPDATE backup_asset_recovery_deliveries SET phase = 'succeeded', publication_evidence_digest = ?, published_at = ? WHERE job_id = ?`, proof, now, filesOnly.JobID)
		f.expectExecRejectedInRollback(t, db, `DELETE FROM backup_asset_recovery_deliveries WHERE job_id = ?`, aggregate.JobID)
		f.expectExecRejectedInRollback(t, db, `DELETE FROM backup_asset_recovery_jobs WHERE id = ?`, aggregate.JobID)
	})
	t.Run("UsedDownRejected", func(t *testing.T) {
		m, db := f.openAt(t, 103)
		aggregate := f.seedRecoveryMigrationAggregate(t, db, "delivery-used", 4, now)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		f.mustExec(t, db, `INSERT INTO backup_asset_recovery_deliveries (job_id, requester_id, start_idempotency_key_digest, start_intent_digest, start_proof_digest, start_session_digest, intent_digest, encrypted_destination, phase, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'awaiting_files', ?, ?)`, aggregate.JobID, aggregate.UserID, strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64), strings.Repeat("4", 64), strings.Repeat("a", 64), "enc:destination", now, now)
		if err := m.Steps(-1); err == nil {
			t.Fatal("used delivery downgrade succeeded")
		}
		assertMigrationVersion(t, m, 104)
		if err := validateMinimumRecoverySchema(db, f.engine, 104); err != nil {
			t.Fatal(err)
		}
		var destination string
		if err := db.QueryRow(f.bind(`SELECT encrypted_destination FROM backup_asset_recovery_deliveries WHERE job_id = ?`), aggregate.JobID).Scan(&destination); err != nil || destination != "enc:destination" {
			t.Fatalf("delivery changed during rejected downgrade: %q %v", destination, err)
		}
		var down []byte
		var err error
		if f.engine == "sqlite" {
			down, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000104_recovery_deliveries.down.sql")
		} else {
			down, err = postgresMigrationsFS.ReadFile("migrations/postgres/000104_recovery_deliveries.down.sql")
		}
		if err != nil {
			t.Fatal(err)
		}
		f.expectExecRejectedInRollback(t, db, string(down))
	})
	t.Run("SchemaDrift", func(t *testing.T) {
		for _, name := range []string{"binding", "owner", "downgrade", "no delete", "proof index", "key index"} {
			t.Run(name, func(t *testing.T) {
				_, db := f.openStateAt(t, 104)
				if name == "proof index" {
					f.mustExec(t, db, `DROP INDEX idx_recovery_delivery_start_proof`)
				} else if name == "key index" {
					f.mustExec(t, db, `DROP INDEX idx_recovery_delivery_requester_start_key`)
				} else if f.engine == "sqlite" {
					trigger, table := "trg_recovery_delivery_immutable", "backup_asset_recovery_deliveries"
					switch name {
					case "downgrade":
						trigger, table = "trg_recovery_delivery_downgrade_insert", "schema_migrations"
					case "no delete":
						trigger = "trg_recovery_delivery_no_delete"
					case "owner":
						trigger = "trg_recovery_delivery_requester_owner"
					}
					f.mustExec(t, db, `DROP TRIGGER `+trigger)
					event := "UPDATE"
					switch name {
					case "downgrade", "owner":
						event = "INSERT"
					case "no delete":
						event = "DELETE"
					}
					f.mustExec(t, db, `CREATE TRIGGER `+trigger+` BEFORE `+event+` ON `+table+` BEGIN SELECT 1; END`)
				} else {
					trigger, table := "trg_recovery_delivery_immutable", "backup_asset_recovery_deliveries"
					switch name {
					case "downgrade":
						trigger, table = "trg_recovery_delivery_downgrade_admission", "schema_migrations"
					case "no delete":
						trigger = "trg_recovery_delivery_no_delete"
					case "owner":
						trigger = "trg_recovery_delivery_requester_owner"
					}
					f.mustExec(t, db, `ALTER TABLE `+table+` DISABLE TRIGGER `+trigger)
				}
				for _, verify := range []func() error{
					func() error { return validateMinimumRecoverySchema(db, f.engine, 104) },
					func() error { return RunMigrations(f.recoveryWorkerGorm(t, db), f.engine) },
					func() error { return VerifyCurrentSchema(f.recoveryWorkerGorm(t, db), f.engine) },
				} {
					if err := verify(); !errors.Is(err, ErrMigrationSchemaDrift) {
						t.Fatalf("accepted ineffective delivery guard: %v", err)
					}
				}
			})
		}
	})
}
