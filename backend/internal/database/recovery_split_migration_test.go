package database

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRecoverySplitMigrationSQLite(t *testing.T) {
	testRecoverySplitMigration(t, newSQLiteMigrationFixture(t))
}

func TestRecoverySplitMigrationPostgres(t *testing.T) {
	testRecoverySplitMigration(t, newRequiredPostgresMigrationFixture(t))
}

func testRecoverySplitMigration(t *testing.T, f migrationFixture) {
	t.Helper()
	t.Run("UpgradeAndUnusedDown", func(t *testing.T) {
		m, db := f.openAt(t, 110)
		now := time.Now().UTC().Truncate(time.Second)
		old := f.seedRecoveryMigrationAggregate(t, db, "split-old", 230, now)
		if f.engine == "sqlite" {
			var enabled int
			if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&enabled); err != nil || enabled != 1 {
				t.Fatalf("foreign keys must be enabled: %d %v", enabled, err)
			}
			assertSQLiteForeignKeyCheck(t, db)
		}
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 111)
		assertBackupAssetRecoveryModelParity(t, f, db, 111)
		if err := validateMinimumRecoverySchema(db, f.engine, 111); err != nil {
			t.Fatal(err)
		}
		var planNode, leaseNode int64
		if err := db.QueryRow(f.bind(`SELECT database_target_node_id FROM backup_asset_recovery_plans WHERE id = ?`), old.PlanID).Scan(&planNode); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(f.bind(`SELECT database_node_id FROM backup_asset_recovery_node_leases WHERE id = ?`), old.NodeLeaseID).Scan(&leaseNode); err != nil {
			t.Fatal(err)
		}
		if planNode != 0 || leaseNode != 0 {
			t.Fatalf("legacy split values: %d %d", planNode, leaseNode)
		}
		if err := m.Steps(-1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 110)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 111); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := m.Steps(-3); err != nil {
				t.Fatal(err)
			}
			assertMigrationVersion(t, m, 108)
			var count int
			if err := db.QueryRow(f.bind(`SELECT count(*) FROM backup_asset_recovery_job_items WHERE id = ? AND job_id = ?`), old.JobItemID, old.JobID).Scan(&count); err != nil || count != 1 {
				t.Fatalf("historical item lost on downgrade: count=%d err=%v", count, err)
			}
			if err := db.QueryRow(f.bind(`SELECT count(*) FROM backup_asset_recovery_checkpoints WHERE id = ? AND job_id = ?`), old.CheckpointID, old.JobID).Scan(&count); err != nil || count != 1 {
				t.Fatalf("historical checkpoint lost on downgrade: count=%d err=%v", count, err)
			}
			if err := m.Steps(3); err != nil {
				t.Fatal(err)
			}
			assertMigrationVersion(t, m, 111)
			assertBackupAssetRecoveryModelParity(t, f, db, 111)
			if err := validateMinimumRecoverySchema(db, f.engine, 111); err != nil {
				t.Fatal(err)
			}
			if f.engine == "sqlite" {
				assertSQLiteForeignKeyCheck(t, db)
			}
		}
	})
	t.Run("SourceOnlyProjection", func(t *testing.T) {
		_, db := f.openAt(t, 111)
		now := time.Now().UTC().Truncate(time.Second)
		f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (996201, 'source-y', 'host', 'root', 'source-y')`)
		split := f.seedRecoveryMigrationAggregateWithOptions(t, db, "source-split", 235, now, recoveryMigrationSeedOptions{claimableAttempt: true, splitDatabaseNodeID: 996201, composedSource: true})
		single := f.seedRecoveryMigrationAggregateWithOptions(t, db, "source-single", 236, now, recoveryMigrationSeedOptions{claimableAttempt: true, composedSource: true})
		f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (996202, 'ordinary-y', 'host', 'root', 'ordinary-y')`)
		ordinary := f.seedRecoveryMigrationAggregateWithOptions(t, db, "source-ordinary", 237, now, recoveryMigrationSeedOptions{claimableAttempt: true, splitDatabaseNodeID: 996202, wholeTree: true})
		update := `UPDATE backup_asset_recovery_job_items SET source_only = ?, outcome = 'succeeded', bytes_written = 0, verified_size = expected_post_bytes, verified_digest = expected_post_identity_digest WHERE id = ?`
		f.expectExecRejectedInRollback(t, db, update, false, split.JobItemID)
		f.expectExecRejectedInRollback(t, db, update, true, single.JobItemID)
		f.expectExecRejectedInRollback(t, db, update, true, ordinary.JobItemID)
		f.expectExecAcceptedInRollback(t, db, `UPDATE backup_asset_recovery_job_items SET outcome = 'succeeded', bytes_written = expected_post_bytes, verified_size = expected_post_bytes, verified_digest = expected_post_identity_digest WHERE id = ?`, single.JobItemID)
		for _, set := range []string{
			`source_only = ?, outcome = 'failed', failure_category = 'failure'`,
			`source_only = ?, outcome = 'succeeded', bytes_written = 1, verified_size = expected_post_bytes, verified_digest = expected_post_identity_digest`,
			`source_only = ?, outcome = 'succeeded', bytes_written = 0, verified_size = 0, verified_digest = expected_post_identity_digest`,
			`source_only = ?, outcome = 'succeeded', bytes_written = 0, verified_size = expected_post_bytes, verified_digest = ''`,
			`source_only = ?, outcome = 'succeeded', bytes_written = 0, verified_size = expected_post_bytes, verified_digest = expected_post_identity_digest, failure_category = 'failure'`,
			`source_only = ?`,
		} {
			f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_job_items SET `+set+` WHERE id = ?`, true, split.JobItemID)
		}
		// The insert is otherwise identical to a valid successful source-only row.
		f.mustExec(t, db, `CREATE TEMP TABLE source_only_insert_probe AS SELECT * FROM backup_asset_recovery_job_items WHERE id = ?`, split.JobItemID)
		f.mustExec(t, db, `UPDATE source_only_insert_probe SET source_only = ?, outcome = 'succeeded', verified_size = expected_post_bytes, verified_digest = expected_post_identity_digest`, true)
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.bind(`DELETE FROM backup_asset_recovery_job_items WHERE id = ?`), split.JobItemID); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(`INSERT INTO backup_asset_recovery_job_items SELECT * FROM source_only_insert_probe`)
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			t.Fatal(rollbackErr)
		}
		if err == nil {
			t.Fatal("source-only insert accepted")
		}
		f.mustExec(t, db, update, true, split.JobItemID)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_job_items SET source_only = ? WHERE id = ?`, false, split.JobItemID)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_job_items SET estimated_bytes = 2 WHERE id = ?`, split.JobItemID)
		if err := validateMinimumRecoverySchema(db, f.engine, 111); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("SourceOnlyGuardDrift", func(t *testing.T) {
		_, db := f.openAt(t, 111)
		if f.engine == "sqlite" {
			f.mustExec(t, db, `DROP TRIGGER trg_recovery_split_source_only_update`)
		} else {
			f.mustExec(t, db, `ALTER TABLE backup_asset_recovery_job_items DROP CONSTRAINT recovery_job_item_outcome_check`)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 111); !errors.Is(err, ErrMigrationSchemaDrift) {
			t.Fatalf("missing source-only safeguard accepted: %v", err)
		}
	})
	t.Run("PlanTargetAndUsedDown", func(t *testing.T) {
		m, db := f.openAt(t, 111)
		now := time.Now().UTC().Truncate(time.Second)
		base := f.seedRecoveryMigrationPurgeablePlan(t, db, "split-plan", 231, now)
		f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (?, 'split-y', 'host', 'root', 'split-y')`, base.NodeID+1)
		f.mustExec(t, db, `CREATE TABLE split_plan_probe AS SELECT * FROM backup_asset_recovery_plans WHERE id = ?`, base.PlanID)
		f.mustExec(t, db, `UPDATE split_plan_probe SET id = ?, idempotency_key_digest = ?, database_target_node_id = target_node_id`, recoveryMigrationOpaqueID(996001), recoveryMigrationDigest(996002))
		f.expectExecRejectedInRollback(t, db, `INSERT INTO backup_asset_recovery_plans SELECT * FROM split_plan_probe`)
		f.mustExec(t, db, `UPDATE split_plan_probe SET database_target_node_id = ?, endpoint = 'recovery_plan_create'`, base.NodeID+1)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO backup_asset_recovery_plans SELECT * FROM split_plan_probe`)
		f.mustExec(t, db, `UPDATE split_plan_probe SET endpoint = '/api/v1/recovery-plans/guided', target_mode = 'in_place'`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO backup_asset_recovery_plans SELECT * FROM split_plan_probe`)
		f.mustExec(t, db, `UPDATE split_plan_probe SET target_mode = 'isolated'`)
		f.mustExec(t, db, `INSERT INTO backup_asset_recovery_plans SELECT * FROM split_plan_probe`)
		id := recoveryMigrationOpaqueID(996001)
		if err := validateMinimumRecoverySchema(db, f.engine, 111); !errors.Is(err, ErrMigrationSchemaDrift) {
			t.Fatalf("missing split target accepted: %v", err)
		}
		const insert = `INSERT INTO backup_asset_recovery_split_targets (plan_id, target_node_id, binding_digest, evidence, created_at) SELECT id, ?, binding_digest, ?, ? FROM backup_asset_recovery_plans WHERE id = ?`
		f.expectExecRejectedInRollback(t, db, insert, base.NodeID, "encrypted", now, id)
		f.expectExecRejectedInRollback(t, db, insert, base.NodeID+1, "", now, id)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO backup_asset_recovery_split_targets (plan_id, target_node_id, binding_digest, evidence, created_at) VALUES (?, ?, ?, ?, ?)`, id, base.NodeID+1, recoveryMigrationDigest(996003), "encrypted", now)
		f.mustExec(t, db, insert, base.NodeID+1, "encrypted", now, id)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_split_targets SET evidence = 'changed' WHERE plan_id = ?`, id)
		f.expectExecRejectedInRollback(t, db, `DELETE FROM backup_asset_recovery_split_targets WHERE plan_id = ?`, id)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_plans SET database_target_node_id = 0 WHERE id = ?`, id)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_plans SET binding_digest = ? WHERE id = ?`, recoveryMigrationDigest(996004), id)
		if err := validateMinimumRecoverySchema(db, f.engine, 111); err != nil {
			t.Fatal(err)
		}
		f.mustExec(t, db, `DELETE FROM backup_asset_recovery_plans WHERE id = ?`, id)
		var remaining int
		if err := db.QueryRow(f.bind(`SELECT count(*) FROM backup_asset_recovery_split_targets WHERE plan_id = ?`), id).Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("cascade: %d %v", remaining, err)
		}
		f.expectExecRejectedInRollback(t, db, `UPDATE schema_migrations SET version = 110, dirty = ?`, true)
		var down []byte
		var readErr error
		if f.engine == "sqlite" {
			down, readErr = sqliteMigrationsFS.ReadFile("migrations/sqlite/000111_recovery_split_targets.down.sql")
		} else {
			down, readErr = postgresMigrationsFS.ReadFile("migrations/postgres/000111_recovery_split_targets.down.sql")
		}
		if readErr != nil {
			t.Fatal(readErr)
		}
		f.expectExecRejectedInRollback(t, db, string(down))
		if err := m.Steps(-1); err == nil {
			t.Fatal("used split migration downgraded")
		}
		assertMigrationVersion(t, m, 111)
	})
	t.Run("LeaseBindingsAndOverlap", func(t *testing.T) {
		_, db := f.openAt(t, 111)
		now := time.Now().UTC().Truncate(time.Second)
		other := f.seedRecoveryMigrationAggregate(t, db, "split-other", 232, now)
		f.mustExec(t, db, `UPDATE backup_asset_recovery_node_leases SET state = 'released', released_at = ? WHERE id = ?`, now, other.NodeLeaseID)
		split := f.seedRecoveryMigrationAggregateWithOptions(t, db, "split-active", 233, now, recoveryMigrationSeedOptions{splitDatabaseNodeID: other.NodeID})
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_node_leases SET database_node_id = 0 WHERE id = ?`, split.NodeLeaseID)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_node_leases SET state = 'active', released_at = NULL WHERE id = ?`, other.NodeLeaseID)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO backup_asset_recovery_node_leases (id, node_id, holder_kind, job_id, attempt_id, owner_id, fence, state, lease_expires_at, created_at, updated_at, database_node_id) SELECT ?, node_id, holder_kind, job_id, attempt_id, owner_id, fence + 1, 'active', lease_expires_at, created_at, updated_at, database_node_id FROM backup_asset_recovery_node_leases WHERE id = ?`, recoveryMigrationOpaqueID(996005), other.NodeLeaseID)
		f.mustExec(t, db, `UPDATE backup_asset_recovery_node_leases SET state = 'released', released_at = ? WHERE id = ?`, now, split.NodeLeaseID)
		f.mustExec(t, db, `UPDATE backup_asset_recovery_node_leases SET state = 'active', released_at = NULL WHERE id = ?`, other.NodeLeaseID)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_recovery_node_leases SET state = 'active', released_at = NULL WHERE id = ?`, split.NodeLeaseID)
		if err := validateMinimumRecoverySchema(db, f.engine, 111); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("PersistedBindingDrift", func(t *testing.T) {
		_, db := f.openAt(t, 111)
		now := time.Now().UTC().Truncate(time.Second)
		f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (996101, 'split-drift', 'host', 'root', 'split-drift')`)
		plan := f.seedRecoveryMigrationAggregateWithOptions(t, db, "split-drift", 234, now, recoveryMigrationSeedOptions{purgeablePlan: true, splitDatabaseNodeID: 996101})
		if err := validateMinimumRecoverySchema(db, f.engine, 111); err != nil {
			t.Fatal(err)
		}
		if f.engine == "sqlite" {
			f.mustExec(t, db, `DROP TRIGGER trg_recovery_split_target_update`)
			f.mustExec(t, db, `UPDATE backup_asset_recovery_split_targets SET binding_digest = ? WHERE plan_id = ?`, recoveryMigrationDigest(996102), plan.PlanID)
			source, err := sqliteMigrationsFS.ReadFile("migrations/sqlite/000111_recovery_split_targets.up.sql")
			if err != nil {
				t.Fatal(err)
			}
			text := string(source)
			start := strings.Index(text, "CREATE TRIGGER trg_recovery_split_target_update ")
			if start < 0 {
				t.Fatal("missing target update trigger definition")
			}
			end := strings.Index(text[start:], "\nEND;")
			if end < 0 {
				t.Fatal("unterminated target update trigger definition")
			}
			f.mustExec(t, db, text[start:start+end+len("\nEND;")])
		} else {
			f.mustExec(t, db, `ALTER TABLE backup_asset_recovery_split_targets DISABLE TRIGGER trg_recovery_split_target_guard`)
			f.mustExec(t, db, `UPDATE backup_asset_recovery_split_targets SET binding_digest = ? WHERE plan_id = ?`, recoveryMigrationDigest(996102), plan.PlanID)
			f.mustExec(t, db, `ALTER TABLE backup_asset_recovery_split_targets ENABLE TRIGGER trg_recovery_split_target_guard`)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 111); !errors.Is(err, ErrMigrationSchemaDrift) {
			t.Fatalf("mismatched target binding accepted: %v", err)
		}
	})
	t.Run("IndexDrift", func(t *testing.T) {
		_, db := f.openAt(t, 111)
		f.mustExec(t, db, `DROP INDEX idx_recovery_node_leases_database_node`)
		if err := validateMinimumRecoverySchema(db, f.engine, 111); !errors.Is(err, ErrMigrationSchemaDrift) {
			t.Fatalf("missing lease index accepted: %v", err)
		}
	})
	t.Run("GuardDrift", func(t *testing.T) {
		_, db := f.openAt(t, 111)
		if f.engine == "sqlite" {
			f.mustExec(t, db, `DROP TRIGGER trg_recovery_split_lease_update`)
			f.mustExec(t, db, `CREATE TRIGGER trg_recovery_split_lease_update BEFORE UPDATE ON backup_asset_recovery_node_leases BEGIN SELECT 1; END`)
		} else {
			f.mustExec(t, db, `ALTER TABLE backup_asset_recovery_node_leases DISABLE TRIGGER trg_recovery_split_lease_guard`)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 111); !errors.Is(err, ErrMigrationSchemaDrift) {
			t.Fatalf("ineffective guard accepted: %v", err)
		}
	})
}
