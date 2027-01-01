package database

import (
	"errors"
	"testing"
	"time"
)

func TestTaskBackupSourceNodesMigrationSQLite(t *testing.T) {
	testTaskBackupSourceNodesMigration(t, newSQLiteMigrationFixture(t))
}

func TestTaskBackupSourceNodesMigrationPostgres(t *testing.T) {
	testTaskBackupSourceNodesMigration(t, newRequiredPostgresMigrationFixture(t))
}

func testTaskBackupSourceNodesMigration(t *testing.T, f migrationFixture) {
	t.Helper()
	t.Run("WholeTree", func(t *testing.T) {
		m, db := f.openAt(t, 109)
		old := f.seedRecoveryMigrationPurgeablePlan(t, db, "scope", 215, time.Now().UTC().Truncate(time.Second))
		for range 2 {
			if err := m.Steps(1); err != nil {
				t.Fatal(err)
			}
			if err := validateMinimumRecoverySchema(db, f.engine, 110); err != nil {
				t.Fatal(err)
			}
			var whole bool
			if err := db.QueryRow(f.bind("SELECT whole_tree FROM backup_asset_recovery_plans WHERE id = ?"), old.PlanID).Scan(&whole); err != nil || whole {
				t.Fatalf("legacy plan acquired whole-tree access: %v %v", whole, err)
			}
			f.expectExecRejectedInRollback(t, db, "UPDATE backup_asset_recovery_plans SET whole_tree = true WHERE id = ?", old.PlanID)
			if err := m.Steps(-1); err != nil {
				t.Fatal(err)
			}
			assertBackupAssetRecoveryModelParity(t, f, db, 109)
		}
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		assertBackupAssetRecoveryModelParity(t, f, db, 110)
		f.mustExec(t, db, "CREATE TABLE plan_scope_probe AS SELECT * FROM backup_asset_recovery_plans WHERE id = ?", old.PlanID)
		id := recoveryMigrationOpaqueID(960101)
		f.mustExec(t, db, "UPDATE plan_scope_probe SET id = ?, idempotency_key_digest = ?, whole_tree = NULL", id, recoveryMigrationDigest(960102))
		const insert = "INSERT INTO backup_asset_recovery_plans SELECT * FROM plan_scope_probe"
		f.expectExecRejectedInRollback(t, db, insert)
		if f.engine == "sqlite" {
			f.mustExec(t, db, "UPDATE plan_scope_probe SET whole_tree = 2")
			f.expectExecRejectedInRollback(t, db, insert)
		}
		f.mustExec(t, db, "UPDATE plan_scope_probe SET whole_tree = true")
		f.mustExec(t, db, insert)
		f.expectExecRejectedInRollback(t, db, "UPDATE backup_asset_recovery_plans SET whole_tree = false WHERE id = ?", id)
		f.expectExecRejectedInRollback(t, db, "UPDATE schema_migrations SET version = 109, dirty = ?", true)
		if err := validateMinimumRecoverySchema(db, f.engine, 110); err != nil {
			t.Fatal(err)
		}
		f.mustExec(t, db, "DELETE FROM backup_asset_recovery_plans WHERE id = ?", id)
		if err := m.Steps(-1); err == nil {
			t.Fatal("deleted whole-tree plan allowed a downgrade")
		}
		assertMigrationVersion(t, m, 110)
	})
	t.Run("CacheOwnership", func(t *testing.T) {
		m, db := f.openAt(t, 109)
		f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (9901, 'primary', 'host', 'root', 'primary')`)
		f.mustExec(t, db, `INSERT INTO tasks (id, name, node_id, executor_type, status) VALUES (9903, 'task', 9901, 'rsync', 'pending')`)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		const insert = `INSERT INTO task_cache_source_nodes (task_id, node_id, run_id, cache_field) VALUES (?, ?, ?, 'status')`
		f.expectExecRejectedInRollback(t, db, insert, 9904, 9905, 9906)
		f.mustExec(t, db, insert, 9903, 9905, 9906)
		f.expectExecRejectedInRollback(t, db, insert, 9903, 9905, 9907)
		f.mustExec(t, db, `INSERT INTO task_cache_source_nodes(task_id,node_id,run_id,cache_field) VALUES (9903,9905,9907,'last_run_at')`)
		f.expectExecRejectedInRollback(t, db, `UPDATE schema_migrations SET version = 109, dirty = ?`, true)
		if err := validateMinimumRecoverySchema(db, f.engine, 110); err != nil {
			t.Fatal(err)
		}
		f.mustExec(t, db, `DELETE FROM tasks WHERE id=9903`)
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM task_cache_source_nodes`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("stale cache ownership: %d %v", count, err)
		}
		if err := m.Steps(-1); err == nil {
			t.Fatal("lost downgrade protection after deleting a cached task")
		}
	})
	t.Run("WholeTreeGuard", func(t *testing.T) {
		_, db := f.openAt(t, 110)
		if f.engine == "sqlite" {
			f.mustExec(t, db, "DROP TRIGGER trg_recovery_plans_whole_tree_immutable")
		} else {
			f.mustExec(t, db, "ALTER TABLE backup_asset_recovery_plans DISABLE TRIGGER trg_recovery_plans_whole_tree_guard")
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 110); err == nil {
			t.Fatal("accepted missing plan scope enforcement")
		}
	})
	t.Run("UnusedDownAndReupgrade", func(t *testing.T) {
		m, db := f.openAt(t, 109)
		for range 2 {
			if err := m.Steps(1); err != nil {
				t.Fatal(err)
			}
			assertMigrationVersion(t, m, 110)
			if err := validateMinimumRecoverySchema(db, f.engine, 110); err != nil {
				t.Fatal(err)
			}
			f.expectExecRejectedInRollback(t, db, `INSERT INTO task_run_source_nodes (run_id, node_id) VALUES (9999, 9902)`)
			var used int
			if err := db.QueryRow(`SELECT COUNT(*) FROM task_backup_source_nodes_usage`).Scan(&used); err != nil || used != 0 {
				t.Fatalf("rejected run source marked usage: count=%d err=%v", used, err)
			}
			if err := m.Steps(-1); err != nil {
				t.Fatal(err)
			}
			assertMigrationVersion(t, m, 109)
			for _, table := range []string{"task_backup_source_nodes", "task_run_source_nodes", "task_cache_source_nodes", "alert_source_nodes", "traffic_sample_source_nodes", "task_backup_source_nodes_usage", "recovery_followups", "recovery_followup_preparations"} {
				exists, err := migrationRelationExists(db, f.engine, table, "table")
				if err != nil || exists {
					t.Fatalf("rollback retained %s: exists=%v err=%v", table, exists, err)
				}
			}
		}
	})
	t.Run("ConstraintsAndUsedDown", func(t *testing.T) {
		m, db := f.openAt(t, 109)
		f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (9901, 'primary', 'host', 'root', 'primary'), (9902, 'source', 'host', 'root', 'source')`)
		f.mustExec(t, db, `INSERT INTO tasks (id, name, node_id, executor_type, status) VALUES (9903, 'task', 9901, 'rsync', 'pending')`)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		f.mustExec(t, db, `INSERT INTO task_backup_source_nodes (task_id, node_id) VALUES (9903, 9902)`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO task_backup_source_nodes (task_id, node_id) VALUES (9903, 9902)`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO task_backup_source_nodes (task_id, node_id) VALUES (9903, 9999)`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO task_backup_source_nodes (task_id, node_id) VALUES (9999, 9902)`)
		f.expectExecRejectedInRollback(t, db, `DELETE FROM nodes WHERE id = 9902`)
		f.expectExecRejectedInRollback(t, db, `UPDATE task_backup_source_nodes_usage SET id = 1`)
		f.expectExecRejectedInRollback(t, db, `DELETE FROM task_backup_source_nodes_usage`)
		f.expectExecRejectedInRollback(t, db, `UPDATE schema_migrations SET version = 109, dirty = ?`, true)
		f.mustExec(t, db, `UPDATE schema_migrations SET version = 111`)
		f.mustExec(t, db, `UPDATE schema_migrations SET version = 110`)
		if err := m.Steps(-1); err == nil {
			t.Fatal("used source node schema allowed downgrade")
		}
		assertMigrationVersion(t, m, 110)
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM task_backup_source_nodes WHERE task_id = 9903 AND node_id = 9902`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("used association changed: count=%d err=%v", count, err)
		}
		f.mustExec(t, db, `DELETE FROM tasks WHERE id = 9903`)
		if err := db.QueryRow(`SELECT COUNT(*) FROM task_backup_source_nodes`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("task deletion did not cascade: count=%d err=%v", count, err)
		}
		f.mustExec(t, db, `DELETE FROM nodes WHERE id = 9902`)
		if err := m.Steps(-1); err == nil {
			t.Fatal("deleted association allowed downgrade")
		}
		assertMigrationVersion(t, m, 110)
		var down []byte
		var err error
		if f.engine == "sqlite" {
			down, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000110_task_backup_source_nodes.down.sql")
		} else {
			down, err = postgresMigrationsFS.ReadFile("migrations/postgres/000110_task_backup_source_nodes.down.sql")
		}
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		_, downErr := tx.Exec(string(down))
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if downErr == nil {
			t.Fatal("direct down accepted permanent usage")
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 110); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 110)
	})
	t.Run("RunSourcesConstraintsAndUsedDown", func(t *testing.T) {
		m, db := f.openAt(t, 109)
		f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (9901, 'primary', 'host', 'root', 'primary'), (9902, 'source', 'host', 'root', 'source')`)
		f.mustExec(t, db, `INSERT INTO tasks (id, name, node_id, executor_type, status) VALUES (9903, 'task', 9901, 'rsync', 'pending')`)
		f.mustExec(t, db, `INSERT INTO task_runs (id, task_id, node_id_snapshot, executor_type_snapshot, trigger_type, status) VALUES (9904, 9903, 9901, 'rsync', 'manual', 'success')`)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		f.mustExec(t, db, `INSERT INTO task_run_source_nodes (run_id, node_id) VALUES (9904, 9902)`)
		f.mustExec(t, db, `INSERT INTO task_run_source_nodes (run_id, node_id, pause_writers) VALUES (9904, 9999, ?)`, true)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO task_run_source_nodes (run_id, node_id) VALUES (9904, 9902)`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO task_run_source_nodes (run_id, node_id) VALUES (9999, 9902)`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO task_run_source_nodes (run_id, node_id, pause_writers) VALUES (9904, 9901, NULL)`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO task_run_source_nodes (run_id, node_id) VALUES (9904, NULL)`)
		var paused bool
		if err := db.QueryRow(`SELECT pause_writers FROM task_run_source_nodes WHERE run_id = 9904 AND node_id = 9902`).Scan(&paused); err != nil || paused {
			t.Fatalf("default pause_writers: value=%v err=%v", paused, err)
		}
		if err := db.QueryRow(`SELECT pause_writers FROM task_run_source_nodes WHERE run_id = 9904 AND node_id = 9999`).Scan(&paused); err != nil || !paused {
			t.Fatalf("stored pause_writers: value=%v err=%v", paused, err)
		}
		f.mustExec(t, db, `DELETE FROM nodes WHERE id = 9902`)
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM task_run_source_nodes WHERE run_id = 9904 AND node_id = 9902`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("node deletion changed historical source: count=%d err=%v", count, err)
		}
		f.expectExecRejectedInRollback(t, db, `UPDATE schema_migrations SET version = 109, dirty = ?`, true)
		if err := m.Steps(-1); err == nil {
			t.Fatal("run source allowed downgrade")
		}
		assertMigrationVersion(t, m, 110)
		f.mustExec(t, db, `DELETE FROM task_runs WHERE id = 9904`)
		if err := db.QueryRow(`SELECT COUNT(*) FROM task_run_source_nodes`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("run deletion did not cascade: count=%d err=%v", count, err)
		}
		if err := db.QueryRow(`SELECT COUNT(*) FROM task_backup_source_nodes_usage WHERE id = 1`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("run source usage marker: count=%d err=%v", count, err)
		}
		if err := m.Steps(-1); err == nil {
			t.Fatal("deleted run sources allowed downgrade")
		}
		assertMigrationVersion(t, m, 110)
		var down []byte
		var err error
		if f.engine == "sqlite" {
			down, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000110_task_backup_source_nodes.down.sql")
		} else {
			down, err = postgresMigrationsFS.ReadFile("migrations/postgres/000110_task_backup_source_nodes.down.sql")
		}
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		_, downErr := tx.Exec(string(down))
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if downErr == nil {
			t.Fatal("direct down accepted deleted run source usage")
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 110); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("RunSourcesWithoutMarkerBlocked", func(t *testing.T) {
		m, db := f.openAt(t, 109)
		f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (9901, 'primary', 'host', 'root', 'primary')`)
		f.mustExec(t, db, `INSERT INTO tasks (id, name, node_id, executor_type, status) VALUES (9903, 'task', 9901, 'rsync', 'pending')`)
		f.mustExec(t, db, `INSERT INTO task_runs (id, task_id, node_id_snapshot, executor_type_snapshot, trigger_type, status) VALUES (9904, 9903, 9901, 'rsync', 'manual', 'success')`)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		if f.engine == "sqlite" {
			f.mustExec(t, db, `DROP TRIGGER trg_task_run_source_nodes_used`)
		} else {
			f.mustExec(t, db, `ALTER TABLE task_run_source_nodes DISABLE TRIGGER trg_task_run_source_nodes_used`)
		}
		f.mustExec(t, db, `INSERT INTO task_run_source_nodes (run_id, node_id) VALUES (9904, 9902)`)
		if f.engine == "sqlite" {
			f.mustExec(t, db, `CREATE TRIGGER trg_task_run_source_nodes_used AFTER INSERT ON task_run_source_nodes BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END`)
		} else {
			f.mustExec(t, db, `ALTER TABLE task_run_source_nodes ENABLE TRIGGER trg_task_run_source_nodes_used`)
		}
		f.expectExecRejectedInRollback(t, db, `UPDATE schema_migrations SET version = 109, dirty = ?`, true)
		if err := validateMinimumRecoverySchema(db, f.engine, 110); err == nil {
			t.Fatal("startup accepted unmarked run source")
		}
		var down []byte
		var err error
		if f.engine == "sqlite" {
			down, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000110_task_backup_source_nodes.down.sql")
		} else {
			down, err = postgresMigrationsFS.ReadFile("migrations/postgres/000110_task_backup_source_nodes.down.sql")
		}
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		_, downErr := tx.Exec(string(down))
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if downErr == nil {
			t.Fatal("direct down accepted unmarked run source")
		}
		assertMigrationVersion(t, m, 110)
	})
	t.Run("FollowupUsedDown", func(t *testing.T) {
		m, db := f.openAt(t, 109)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO recovery_followups (job_id, requester_id, action, source_task_id, task_id, created_at) VALUES ('bad', 1, 'invalid', 2, 3, ?)`, now)
		f.mustExec(t, db, `INSERT INTO recovery_followups (job_id, requester_id, action, source_task_id, task_id, created_at) VALUES ('job1', 1, 'migrate', 2, 3, ?), ('job2', 1, 'create', 2, 3, ?)`, now, now)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO recovery_followups (job_id, requester_id, action, source_task_id, task_id, created_at) VALUES ('job1', 1, 'create', 2, 3, ?)`, now)
		f.expectExecRejectedInRollback(t, db, `UPDATE recovery_followups SET encrypted_source_evidence = NULL WHERE job_id = 'job1'`)
		var evidence string
		if err := db.QueryRow(`SELECT encrypted_source_evidence FROM recovery_followups WHERE job_id = 'job1'`).Scan(&evidence); err != nil || evidence != "" {
			t.Fatalf("default source evidence: value=%q err=%v", evidence, err)
		}
		f.mustExec(t, db, `UPDATE recovery_followups SET encrypted_source_evidence = 'sealed' WHERE job_id = 'job1'`)
		if err := db.QueryRow(`SELECT encrypted_source_evidence FROM recovery_followups WHERE job_id = 'job1'`).Scan(&evidence); err != nil || evidence != "sealed" {
			t.Fatalf("stored source evidence: value=%q err=%v", evidence, err)
		}
		var down []byte
		var err error
		if f.engine == "sqlite" {
			down, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000110_task_backup_source_nodes.down.sql")
		} else {
			down, err = postgresMigrationsFS.ReadFile("migrations/postgres/000110_task_backup_source_nodes.down.sql")
		}
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		_, downErr := tx.Exec(string(down))
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if downErr == nil {
			t.Fatal("direct down accepted followup usage")
		}
		f.mustExec(t, db, `DELETE FROM recovery_followups`)
		if err := m.Steps(-1); err == nil {
			t.Fatal("deleted followups allowed downgrade")
		}
		assertMigrationVersion(t, m, 110)
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM task_backup_source_nodes_usage WHERE id = 1`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("followup usage marker: count=%d err=%v", count, err)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 110); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("PreparationUsedDown", func(t *testing.T) {
		m, db := f.openAt(t, 109)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		f.mustExec(t, db, `INSERT INTO recovery_followup_preparations (job_id, requester_id, source_task_id, task_id, source_revision, task_revision) VALUES ('job1', 1, 2, 3, 'source', 'task')`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO recovery_followup_preparations (job_id, requester_id, source_task_id, task_id, source_revision, task_revision) VALUES ('job1', 1, 2, 4, 'source', 'task')`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO recovery_followup_preparations (job_id, requester_id, source_task_id, task_id, source_revision, task_revision) VALUES ('job2', 1, 2, 3, 'source', 'task')`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO recovery_followup_preparations (job_id, requester_id, source_task_id, task_id, source_revision, task_revision) VALUES ('job2', 1, 2, 4, NULL, 'task')`)
		f.expectExecRejectedInRollback(t, db, `UPDATE schema_migrations SET version = 109, dirty = ?`, true)
		if err := m.Steps(-1); err == nil {
			t.Fatal("preparation allowed downgrade")
		}
		assertMigrationVersion(t, m, 110)
		var down []byte
		var err error
		if f.engine == "sqlite" {
			down, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000110_task_backup_source_nodes.down.sql")
		} else {
			down, err = postgresMigrationsFS.ReadFile("migrations/postgres/000110_task_backup_source_nodes.down.sql")
		}
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		_, downErr := tx.Exec(string(down))
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if downErr == nil {
			t.Fatal("direct down accepted preparation")
		}
		f.mustExec(t, db, `DELETE FROM recovery_followup_preparations`)
		if err := m.Steps(-1); err == nil {
			t.Fatal("deleted preparation allowed downgrade")
		}
		assertMigrationVersion(t, m, 110)
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM task_backup_source_nodes_usage WHERE id = 1`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("preparation usage marker: count=%d err=%v", count, err)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 110); err != nil {
			t.Fatal(err)
		}
	})
	for _, item := range []struct{ name, table, id, parent, insertParent string }{
		{"Alert", "alert_source_nodes", "alert_id", "alerts", `INSERT INTO alerts (id, node_id, node_name, severity, status, error_code, message) VALUES (9910, 9901, 'primary', 'warning', 'open', 'test', 'test')`},
		{"Sample", "traffic_sample_source_nodes", "sample_id", "task_traffic_samples", `INSERT INTO task_traffic_samples (id, task_id, node_id, run_started_at, sampled_at) VALUES (9910, 9903, 9901, ?, ?)`},
	} {
		t.Run("RetainedEvidence/"+item.name, func(t *testing.T) {
			m, db := f.openAt(t, 109)
			if err := m.Steps(1); err != nil {
				t.Fatal(err)
			}
			if item.name == "Sample" {
				now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
				f.mustExec(t, db, item.insertParent, now, now)
			} else {
				f.mustExec(t, db, item.insertParent)
			}
			insert := `INSERT INTO ` + item.table + ` (` + item.id + `, node_id) VALUES (?, ?)`
			f.mustExec(t, db, insert, 9910, 9999)
			f.expectExecRejectedInRollback(t, db, insert, 9910, 9999)
			f.expectExecRejectedInRollback(t, db, insert, 9999, 9999)
			f.expectExecRejectedInRollback(t, db, insert, 9910, nil)
			f.expectExecRejectedInRollback(t, db, `UPDATE schema_migrations SET version = 109, dirty = ?`, true)
			if err := validateMinimumRecoverySchema(db, f.engine, 110); err != nil {
				t.Fatal(err)
			}
			f.mustExec(t, db, `DELETE FROM `+item.parent+` WHERE id = 9910`)
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM ` + item.table).Scan(&count); err != nil || count != 0 {
				t.Fatalf("evidence deletion did not cascade: count=%d err=%v", count, err)
			}
			if err := db.QueryRow(`SELECT COUNT(*) FROM task_backup_source_nodes_usage WHERE id = 1`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("usage marker: count=%d err=%v", count, err)
			}
			if err := m.Steps(-1); err == nil {
				t.Fatal("deleted retained sources allowed downgrade")
			}
			assertMigrationVersion(t, m, 110)
		})
		t.Run("RetainedEvidenceUnmarked/"+item.name, func(t *testing.T) {
			m, db := f.openAt(t, 109)
			if err := m.Steps(1); err != nil {
				t.Fatal(err)
			}
			if item.name == "Sample" {
				now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
				f.mustExec(t, db, item.insertParent, now, now)
			} else {
				f.mustExec(t, db, item.insertParent)
			}
			trigger := "trg_" + item.table + "_used"
			if f.engine == "sqlite" {
				f.mustExec(t, db, `DROP TRIGGER `+trigger)
			} else {
				f.mustExec(t, db, `ALTER TABLE `+item.table+` DISABLE TRIGGER `+trigger)
			}
			f.mustExec(t, db, `INSERT INTO `+item.table+` (`+item.id+`, node_id) VALUES (9910, 9999)`)
			if f.engine == "sqlite" {
				f.mustExec(t, db, `CREATE TRIGGER `+trigger+` AFTER INSERT ON `+item.table+` BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END`)
			} else {
				f.mustExec(t, db, `ALTER TABLE `+item.table+` ENABLE TRIGGER `+trigger)
			}
			f.expectExecRejectedInRollback(t, db, `UPDATE schema_migrations SET version = 109, dirty = ?`, true)
			if err := validateMinimumRecoverySchema(db, f.engine, 110); err == nil {
				t.Fatal("startup accepted unmarked retained source")
			}
			var down []byte
			var err error
			if f.engine == "sqlite" {
				down, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000110_task_backup_source_nodes.down.sql")
			} else {
				down, err = postgresMigrationsFS.ReadFile("migrations/postgres/000110_task_backup_source_nodes.down.sql")
			}
			if err != nil {
				t.Fatal(err)
			}
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			_, downErr := tx.Exec(string(down))
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if downErr == nil {
				t.Fatal("direct down accepted unmarked retained source")
			}
			assertMigrationVersion(t, m, 110)
		})
	}
	for _, kind := range []string{"guard", "marker", "run_marker", "run_index", "run_table", "alert_marker", "sample_marker", "alert_table", "sample_table", "alert_foreign_key", "sample_foreign_key", "followup_marker", "preparation_marker", "preparation_index", "index"} {
		t.Run("SchemaDrift/"+kind, func(t *testing.T) {
			m, db := f.openStateAt(t, 110)
			switch kind {
			case "guard":
				if f.engine == "sqlite" {
					f.mustExec(t, db, `DROP TRIGGER trg_task_backup_source_nodes_downgrade_insert`)
					f.mustExec(t, db, `CREATE TRIGGER trg_task_backup_source_nodes_downgrade_insert BEFORE INSERT ON schema_migrations BEGIN SELECT 1; END`)
				} else {
					f.mustExec(t, db, `CREATE OR REPLACE FUNCTION task_backup_source_nodes_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END; $$`)
				}
			case "marker":
				if f.engine == "sqlite" {
					f.mustExec(t, db, `DROP TRIGGER trg_task_backup_source_nodes_used`)
				} else {
					f.mustExec(t, db, `ALTER TABLE task_backup_source_nodes DISABLE TRIGGER trg_task_backup_source_nodes_used`)
				}
			case "run_marker":
				if f.engine == "sqlite" {
					f.mustExec(t, db, `DROP TRIGGER trg_task_run_source_nodes_used`)
				} else {
					f.mustExec(t, db, `ALTER TABLE task_run_source_nodes DISABLE TRIGGER trg_task_run_source_nodes_used`)
				}
			case "run_index":
				f.mustExec(t, db, `DROP INDEX idx_task_run_source_nodes_node`)
			case "run_table":
				f.mustExec(t, db, `DROP TABLE task_run_source_nodes`)
			case "alert_marker", "sample_marker":
				table := "alert_source_nodes"
				if kind == "sample_marker" {
					table = "traffic_sample_source_nodes"
				}
				trigger := "trg_" + table + "_used"
				if f.engine == "sqlite" {
					f.mustExec(t, db, `DROP TRIGGER `+trigger)
				} else {
					f.mustExec(t, db, `ALTER TABLE `+table+` DISABLE TRIGGER `+trigger)
				}
			case "alert_foreign_key", "sample_foreign_key":
				table, id := "alert_source_nodes", "alert_id"
				if kind == "sample_foreign_key" {
					table, id = "traffic_sample_source_nodes", "sample_id"
				}
				f.mustExec(t, db, `DROP TABLE `+table)
				typ := "INTEGER"
				if f.engine == "postgres" {
					typ = "BIGINT"
				}
				f.mustExec(t, db, `CREATE TABLE `+table+` (`+id+` `+typ+` NOT NULL, node_id `+typ+` NOT NULL, PRIMARY KEY (`+id+`, node_id))`)
				trigger := "trg_" + table + "_used"
				if f.engine == "sqlite" {
					f.mustExec(t, db, `CREATE TRIGGER `+trigger+` AFTER INSERT ON `+table+` BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END`)
				} else {
					f.mustExec(t, db, `CREATE TRIGGER `+trigger+` AFTER INSERT ON `+table+` FOR EACH ROW EXECUTE FUNCTION task_backup_source_nodes_mark_used()`)
				}
			case "alert_table":
				f.mustExec(t, db, `DROP TABLE alert_source_nodes`)
			case "sample_table":
				f.mustExec(t, db, `DROP TABLE traffic_sample_source_nodes`)
			case "followup_marker":
				if f.engine == "sqlite" {
					f.mustExec(t, db, `DROP TRIGGER trg_recovery_followups_used`)
				} else {
					f.mustExec(t, db, `ALTER TABLE recovery_followups DISABLE TRIGGER trg_recovery_followups_used`)
				}
			case "preparation_marker":
				if f.engine == "sqlite" {
					f.mustExec(t, db, `DROP TRIGGER trg_recovery_followup_preparations_used`)
				} else {
					f.mustExec(t, db, `ALTER TABLE recovery_followup_preparations DISABLE TRIGGER trg_recovery_followup_preparations_used`)
				}
			case "preparation_index":
				f.mustExec(t, db, `DROP INDEX idx_recovery_followup_preparations_task`)
			case "index":
				f.mustExec(t, db, `DROP INDEX idx_task_backup_source_nodes_node`)
			}
			gdb := f.recoveryWorkerGorm(t, db)
			if err := VerifyCurrentSchema(gdb, f.engine); !errors.Is(err, ErrMigrationSchemaDrift) {
				t.Fatalf("verification accepted drift: %v", err)
			}
			if err := RunMigrations(gdb, f.engine); !errors.Is(err, ErrMigrationSchemaDrift) {
				t.Fatalf("startup accepted drift: %v", err)
			}
			assertMigrationVersion(t, m, 110)
		})
	}
}
