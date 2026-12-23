package database

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestRsyncNamespaceMigrationSQLite(t *testing.T) {
	testRsyncNamespaceMigration(t, newSQLiteMigrationFixture(t))
}

func TestRsyncNamespaceMigrationPostgres(t *testing.T) {
	testRsyncNamespaceMigration(t, newRequiredPostgresMigrationFixture(t))
}

func testRsyncNamespaceMigration(t *testing.T, f migrationFixture) {
	t.Helper()
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	repositoryID := strings.Repeat("a", 32)
	insertPoint := func(t *testing.T, db *sql.DB, id, semantics, state string, composed bool, namespace any) {
		t.Helper()
		f.mustExec(t, db, `INSERT INTO recovery_points
			(id, repository_id, producing_task_name_snapshot, producing_node_id_snapshot, producing_node_name_snapshot,
			lineage_json, encrypted_provider_locator, encrypted_rollback_locator, semantics, state, manifest_digest_algorithm,
			manifest_digest, entry_count, logical_bytes, consistency_json, fidelity_json, capability_revision, capabilities_json,
			immutability_level, physical_availability, hold_state, created_at, updated_at, composed_source, encrypted_rsync_namespace)
			VALUES (?, ?, '', 0, '', '{}', '', '', ?, ?, 'sha256', '', 0, 0, '{}', '{}', 1, '{}', 'xirang_managed', 'online', 'none', ?, ?, ?, ?)`, id, repositoryID, semantics, state, now, now, composed, namespace)
	}
	t.Run("UpgradeAndUnusedDown", func(t *testing.T) {
		m, db := f.openAt(t, 105)
		f.insertRepository(t, db, repositoryID, "rsync", now)
		oldID := strings.Repeat("b", 32)
		f.mustExec(t, db, `INSERT INTO recovery_points
			(id, repository_id, semantics, state, immutability_level, physical_availability, hold_state, created_at, updated_at)
			VALUES (?, ?, 'xirang_manifest', 'preparing', 'xirang_managed', 'online', 'none', ?, ?)`, oldID, repositoryID, now, now)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 106)
		if err := validateMinimumRecoverySchema(db, f.engine, 106); err != nil {
			t.Fatal(err)
		}
		var namespace sql.NullString
		if err := db.QueryRow(f.bind(`SELECT encrypted_rsync_namespace FROM recovery_points WHERE id = ?`), oldID).Scan(&namespace); err != nil || namespace.Valid {
			t.Fatalf("upgraded historical point must have NULL evidence: %v, %v", namespace, err)
		}
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = 'sealed' WHERE id = ?`, oldID)
		if err := m.Steps(-1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 105)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 106); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("PointGuards", func(t *testing.T) {
		_, db := f.openStateAt(t, 106)
		f.insertRepository(t, db, repositoryID, "rsync", now)
		pointID := strings.Repeat("b", 32)
		insertPoint(t, db, pointID, "xirang_manifest", "preparing", false, "")
		insertSQL := `INSERT INTO recovery_points
			(id, repository_id, semantics, state, immutability_level, physical_availability, hold_state,
			created_at, updated_at, composed_source, encrypted_rsync_namespace)
			VALUES (?, ?, ?, ?, 'xirang_managed', 'online', 'none', ?, ?, ?, ?)`
		for _, invalid := range []struct {
			semantics, state string
			composed         bool
			namespace        string
		}{
			{"xirang_manifest", "preparing", false, "sealed"},
			{"xirang_manifest", "committed", false, ""},
			{"imported_baseline", "preparing", false, ""},
			{"xirang_manifest", "preparing", true, ""},
		} {
			f.expectExecRejectedInRollback(t, db, insertSQL, strings.Repeat("f", 32), repositoryID, invalid.semantics, invalid.state, now, now, invalid.composed, invalid.namespace)
		}
		otherRepositoryID := strings.Repeat("9", 32)
		f.insertRepository(t, db, otherRepositoryID, "restic", now)
		f.expectExecRejectedInRollback(t, db, insertSQL, strings.Repeat("f", 32), otherRepositoryID, "xirang_manifest", "preparing", now, now, false, "")
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = NULL WHERE id = ?`, pointID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET semantics = 'imported_baseline' WHERE id = ?`, pointID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = 'sealed', state = 'committed' WHERE id = ?`, pointID)
		f.mustExec(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = 'sealed' WHERE id = ?`, pointID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = 'replaced' WHERE id = ?`, pointID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = '' WHERE id = ?`, pointID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = NULL WHERE id = ?`, pointID)
		f.mustExec(t, db, `UPDATE recovery_points SET state = 'committed' WHERE id = ?`, pointID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = 'other' WHERE id = ?`, pointID)
		lateID := strings.Repeat("c", 32)
		insertPoint(t, db, lateID, "xirang_manifest", "preparing", false, "")
		f.mustExec(t, db, `UPDATE recovery_points SET state = 'committed' WHERE id = ?`, lateID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = 'late' WHERE id = ?`, lateID)
		oldID := strings.Repeat("d", 32)
		insertPoint(t, db, oldID, "imported_baseline", "preparing", false, nil)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = 'sealed' WHERE id = ?`, oldID)
		composedID := strings.Repeat("e", 32)
		insertPoint(t, db, composedID, "xirang_manifest", "preparing", true, nil)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_rsync_namespace = 'sealed' WHERE id = ?`, composedID)
		f.mustExec(t, db, `UPDATE recovery_points SET encrypted_source_namespace = 'composed-evidence' WHERE id = ?`, composedID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_source_namespace = 'replaced' WHERE id = ?`, composedID)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_points SET encrypted_source_namespace = 'not-composed' WHERE id = ?`, pointID)
	})
	t.Run("UsedDown", func(t *testing.T) {
		m, db := f.openAt(t, 105)
		f.insertRepository(t, db, repositoryID, "rsync", now)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		pointID := strings.Repeat("b", 32)
		insertPoint(t, db, pointID, "xirang_manifest", "preparing", false, "")
		f.mustExec(t, db, `DELETE FROM recovery_points WHERE id = ?`, pointID)
		f.expectExecRejectedInRollback(t, db, `DELETE FROM rsync_namespace_usage`)
		f.expectExecRejectedInRollback(t, db, `UPDATE rsync_namespace_usage SET id = 1`)
		if err := m.Steps(-1); err == nil {
			t.Fatal("used schema permitted downgrade")
		}
		assertMigrationVersion(t, m, 106)
		if err := validateMinimumRecoverySchema(db, f.engine, 106); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("SchemaDrift", func(t *testing.T) {
		for _, name := range []string{"point", "usage", "downgrade"} {
			t.Run(name, func(t *testing.T) {
				_, db := f.openStateAt(t, 106)
				if f.engine == "sqlite" {
					triggers := map[string]string{"point": "trg_rsync_namespace_immutable", "usage": "trg_rsync_namespace_usage_no_delete", "downgrade": "trg_rsync_namespace_downgrade_insert"}
					f.mustExec(t, db, `DROP TRIGGER `+triggers[name])
				} else {
					tables := map[string]string{"point": "recovery_points", "usage": "rsync_namespace_usage", "downgrade": "schema_migrations"}
					triggers := map[string]string{"point": "trg_rsync_namespace_point_guard", "usage": "trg_rsync_namespace_usage_immutable", "downgrade": "trg_rsync_namespace_downgrade_admission"}
					f.mustExec(t, db, `ALTER TABLE `+tables[name]+` DISABLE TRIGGER `+triggers[name])
				}
				if err := validateMinimumRecoverySchema(db, f.engine, 106); err == nil {
					t.Fatal("accepted missing or disabled namespace guard")
				}
			})
		}
	})
}
