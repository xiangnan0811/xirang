package database

import (
	"strings"
	"testing"
	"time"
)

func TestComposedSourcesMigrationSQLite(t *testing.T) {
	testComposedSourcesMigration(t, newSQLiteMigrationFixture(t))
}

func TestComposedSourcesMigrationPostgres(t *testing.T) {
	testComposedSourcesMigration(t, newRequiredPostgresMigrationFixture(t))
}

func testComposedSourcesMigration(t *testing.T, f migrationFixture) {
	t.Helper()
	t.Run("unused downgrade", func(t *testing.T) {
		m, db := f.openAt(t, 102)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 103); err != nil {
			t.Fatal(err)
		}
		if err := m.Steps(-1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 102)
	})
	t.Run("namespace evidence is write once", func(t *testing.T) {
		_, db := f.openStateAt(t, 103)
		now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		repositoryID, pointID := strings.Repeat("a", 32), strings.Repeat("b", 32)
		f.insertRepository(t, db, repositoryID, "rsync", now)
		f.mustExec(t, db, `INSERT INTO recovery_points
			(id, repository_id, producing_task_name_snapshot, producing_node_id_snapshot, producing_node_name_snapshot,
			lineage_json, encrypted_provider_locator, encrypted_rollback_locator, semantics, state, manifest_digest_algorithm,
			manifest_digest, entry_count, logical_bytes, consistency_json, fidelity_json, capability_revision, capabilities_json,
			immutability_level, physical_availability, hold_state, created_at, updated_at, composed_source)
			VALUES (?, ?, '', 0, '', '{}', '', '', 'xirang_manifest', 'preparing', 'sha256', '', 0, 0, '{}', '{}', 1, '{}', 'xirang_managed', 'online', 'none', ?, ?, ?)`, pointID, repositoryID, now, now, true)
		f.mustExec(t, db, `UPDATE recovery_points SET encrypted_source_namespace = 'sealed' WHERE id = ?`, pointID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_source_namespace = 'replaced' WHERE id = ?`, pointID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_source_namespace = '' WHERE id = ?`, pointID)
	})
	t.Run("used remains blocked after deletion", func(t *testing.T) {
		m, db := f.openAt(t, 102)
		f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (9901, 'node', 'host', 'root', 'backup')`)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		f.mustExec(t, db, `INSERT INTO tasks (id, name, node_id, executor_type, status) VALUES (9902, 'composed', 9901, 'composed', 'pending')`)
		f.mustExec(t, db, `DELETE FROM tasks WHERE id = 9902`)
		f.expectExecRejectedInRollback(t, db, `DELETE FROM composed_sources_usage`)
		if err := m.Steps(-1); err == nil {
			t.Fatal("used schema permitted downgrade")
		}
		assertMigrationVersion(t, m, 103)
		if err := validateMinimumRecoverySchema(db, f.engine, 103); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("guard drift", func(t *testing.T) {
		_, db := f.openStateAt(t, 103)
		if f.engine == "sqlite" {
			f.mustExec(t, db, `DROP TRIGGER trg_composed_sources_downgrade_insert`)
			f.mustExec(t, db, `CREATE TRIGGER trg_composed_sources_downgrade_insert BEFORE INSERT ON schema_migrations BEGIN SELECT 1; END`)
		} else {
			f.mustExec(t, db, `ALTER TABLE schema_migrations DISABLE TRIGGER trg_composed_sources_downgrade_admission`)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 103); err == nil {
			t.Fatal("accepted ineffective downgrade guard")
		}
	})
	t.Run("namespace guard drift", func(t *testing.T) {
		_, db := f.openStateAt(t, 103)
		if f.engine == "sqlite" {
			f.mustExec(t, db, `DROP TRIGGER trg_composed_namespace_immutable`)
		} else {
			f.mustExec(t, db, `ALTER TABLE recovery_points DISABLE TRIGGER trg_composed_namespace_immutable`)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 103); err == nil {
			t.Fatal("accepted missing namespace immutability guard")
		}
	})
}
