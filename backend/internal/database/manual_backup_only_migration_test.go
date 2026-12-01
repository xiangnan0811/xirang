package database

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestManualBackupOnlyMigrationSQLite(t *testing.T) {
	testManualBackupOnlyMigration(t, newSQLiteMigrationFixture(t))
}

func TestManualBackupOnlyMigrationPostgres(t *testing.T) {
	testManualBackupOnlyMigration(t, newRequiredPostgresMigrationFixture(t))
}

func testManualBackupOnlyMigration(t *testing.T, f migrationFixture) {
	t.Helper()
	for _, state := range []string{"active", "retrying", "effect", "historical"} {
		t.Run(state, func(t *testing.T) {
			m, db := f.openAt(t, 101)
			f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (9901, 'manual-node', 'host', 'root', 'backup')`)
			f.mustExec(t, db, `INSERT INTO tasks (id, name, node_id, executor_type, status) VALUES (9902, 'manual-task', 9901, 'rsync', 'pending')`)
			now := time.Now().UTC()
			f.mustExec(t, db, `INSERT INTO task_runs (id, task_id, node_id_snapshot, executor_type_snapshot, trigger_type, status, created_at, updated_at) VALUES (9900, 9902, 9901, 'rsync', 'manual', 'success', ?, ?)`, now, now)
			if err := m.Steps(1); err != nil {
				t.Fatal(err)
			}
			assertMigrationVersion(t, m, 102)
			var historicalRestricted bool
			if err := db.QueryRow(`SELECT manual_backup_only FROM task_runs WHERE id = 9900`).Scan(&historicalRestricted); err != nil || historicalRestricted {
				t.Fatalf("historical provenance=%v err=%v", historicalRestricted, err)
			}
			if err := validateMinimumRecoverySchema(db, f.engine, 102); err != nil {
				t.Fatal(err)
			}
			status := "success"
			if state == "active" {
				status = "pending"
			}
			if state == "retrying" || state == "effect" {
				status = "failed"
			}
			f.mustExec(t, db, `INSERT INTO task_runs (id, task_id, node_id_snapshot, executor_type_snapshot, trigger_type, status, manual_backup_only, created_at, updated_at) VALUES (9903, 9902, 9901, 'rsync', 'manual', ?, ?, ?, ?)`, status, true, now, now)
			f.expectExecRejectedInRollback(t, db, `UPDATE task_runs SET manual_backup_only = ? WHERE id = 9903`, false)
			if state == "retrying" {
				f.mustExec(t, db, `UPDATE tasks SET status = 'retrying' WHERE id = 9902`)
			}
			if state == "effect" {
				f.mustExec(t, db, `INSERT INTO task_run_effects (task_run_id, effect_key, effect_type, payload, status, created_at, updated_at) VALUES (9903, 'retry', 'retry', '{}', 'pending', ?, ?)`, now, now)
			}
			err := m.Steps(-1)
			if state == "historical" {
				if err != nil {
					t.Fatalf("historical downgrade: %v", err)
				}
				assertMigrationVersion(t, m, 101)
				return
			}
			if err == nil {
				t.Fatal("executable restricted work allowed downgrade")
			}
			assertMigrationVersion(t, m, 102)
			if err := validateMinimumRecoverySchema(db, f.engine, 102); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("drift", func(t *testing.T) {
		for _, version := range []uint{102, latestMigrationVersion} {
			t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
				m, db := f.openAt(t, version)
				if f.engine == "sqlite" {
					f.mustExec(t, db, `DROP TRIGGER trg_manual_backup_only_downgrade_insert`)
					f.mustExec(t, db, `CREATE TRIGGER trg_manual_backup_only_downgrade_insert BEFORE INSERT ON schema_migrations BEGIN SELECT 1; END`)
				} else {
					f.mustExec(t, db, `ALTER TABLE schema_migrations DISABLE TRIGGER trg_manual_backup_only_downgrade_admission`)
				}
				verifiers := []func() error{
					func() error { return validateMinimumRecoverySchema(db, f.engine, int64(version)) },
					func() error { return RunMigrations(f.recoveryWorkerGorm(t, db), f.engine) },
				}
				if version == latestMigrationVersion {
					verifiers = append(verifiers, func() error { return VerifyCurrentSchema(f.recoveryWorkerGorm(t, db), f.engine) })
				}
				for _, verify := range verifiers {
					if err := verify(); !errors.Is(err, ErrMigrationSchemaDrift) {
						t.Fatalf("expected schema drift, got %v", err)
					}
				}
				assertMigrationVersion(t, m, version)
			})
		}
	})
}
