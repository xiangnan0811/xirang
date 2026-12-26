package database

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDatabaseBackupMigrationSQLite(t *testing.T) {
	testDatabaseBackupMigration(t, newSQLiteMigrationFixture(t))
}
func TestDatabaseBackupMigrationPostgres(t *testing.T) {
	testDatabaseBackupMigration(t, newRequiredPostgresMigrationFixture(t))
}

func testDatabaseBackupMigration(t *testing.T, f migrationFixture) {
	t.Helper()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	seed := func(t *testing.T, db *sql.DB) {
		f.mustExec(t, db, `INSERT INTO nodes (id, name, host, username, backup_dir, created_at, updated_at) VALUES (1, 'node', '127.0.0.1', 'root', '/tmp/node', ?, ?)`, now, now)
		f.mustExec(t, db, `INSERT INTO policies (id, name, source_path, target_path, cron_spec, enabled, created_at, updated_at) VALUES (1, 'policy', '/source', '/target', '@every 1h', ?, ?, ?)`, true, now, now)
		f.mustExec(t, db, `INSERT INTO tasks (id, name, node_id, executor_type, status, created_at, updated_at) VALUES (1, 'task', 1, 'local', 'idle', ?, ?)`, now, now)
		f.mustExec(t, db, `INSERT INTO task_runs (id, task_id, node_id_snapshot, trigger_type, status, created_at, updated_at) VALUES (1, 1, 1, 'manual', 'success', ?, ?)`, now, now)
	}
	t.Run("UpgradeUnusedDown", func(t *testing.T) {
		m, db := f.openAt(t, 106)
		seed(t, db)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 107)
		if err := validateMinimumRecoverySchema(db, f.engine, 107); err != nil {
			t.Fatal(err)
		}
		var scope, diagnostic string
		if err := db.QueryRow(`SELECT backup_scope FROM policies WHERE id = 1`).Scan(&scope); err != nil || scope != "" {
			t.Fatalf("scope default: %q %v", scope, err)
		}
		if err := db.QueryRow(`SELECT diagnostic_json FROM task_runs WHERE id = 1`).Scan(&diagnostic); err != nil || diagnostic != "" {
			t.Fatalf("diagnostic default: %q %v", diagnostic, err)
		}
		f.expectExecRejectedInRollback(t, db, `UPDATE policies SET backup_scope = 'invalid' WHERE id = 1`)
		if err := m.Steps(-1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 106)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 107); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("RepairConstraints", func(t *testing.T) {
		_, db := f.openStateAt(t, 107)
		insert := `INSERT INTO database_backup_repairs (task_id, node_id, policy_id, old_target, new_target, state, was_enabled, created_at, updated_at) VALUES (?, 1, 1, ?, ?, ?, ?, ?, ?)`
		f.mustExec(t, db, insert, 1, "", "new-a", "reserved", true, now, now)
		f.mustExec(t, db, insert, 2, "", "new-b", "connecting", false, now, now)
		f.mustExec(t, db, insert, 3, "old", "new-c", "ready", true, now, now)
		f.expectExecRejectedInRollback(t, db, insert, 4, "old", "new-d", "ready", true, now, now)
		f.expectExecRejectedInRollback(t, db, insert, 4, "another", "new-c", "ready", true, now, now)
		f.expectExecRejectedInRollback(t, db, insert, 4, "another", "new-d", "invalid", true, now, now)
		var run int
		var identity string
		if err := db.QueryRow(`SELECT run_id, directory_identity FROM database_backup_repairs WHERE task_id = 1`).Scan(&run, &identity); err != nil || run != 0 || identity != "" {
			t.Fatalf("repair defaults: %d %q %v", run, identity, err)
		}
	})
	for _, kind := range []string{"policy", "diagnostic", "repair", "artifact"} {
		t.Run("UsedDown/"+kind, func(t *testing.T) {
			m, db := f.openAt(t, 106)
			seed(t, db)
			if err := m.Steps(1); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "policy":
				f.mustExec(t, db, `UPDATE policies SET backup_scope = 'database_only' WHERE id = 1`)
				f.mustExec(t, db, `UPDATE policies SET backup_scope = '' WHERE id = 1`)
			case "diagnostic":
				f.mustExec(t, db, `UPDATE task_runs SET diagnostic_json = '{}' WHERE id = 1`)
				f.mustExec(t, db, `UPDATE task_runs SET diagnostic_json = '' WHERE id = 1`)
			case "repair":
				f.mustExec(t, db, `INSERT INTO database_backup_repairs (task_id, node_id, policy_id, new_target, state, was_enabled, created_at, updated_at) VALUES (1, 1, 1, 'new', 'reserved', ?, ?, ?)`, true, now, now)
				f.mustExec(t, db, `DELETE FROM database_backup_repairs`)
			case "artifact":
				repository, point := strings.Repeat("a", 32), strings.Repeat("b", 32)
				f.insertRepository(t, db, repository, "restic", now)
				f.mustExec(t, db, `INSERT INTO recovery_points (id, repository_id, semantics, state, immutability_level, physical_availability, hold_state, created_at, updated_at) VALUES (?, ?, 'xirang_manifest', 'preparing', 'xirang_managed', 'online', 'none', ?, ?)`, point, repository, now, now)
				f.mustExec(t, db, `INSERT INTO database_backup_artifacts (id, task_id, run_id, node_id, repository_id, point_id, created_at) VALUES (?, 1, 1, 1, ?, ?, ?)`, strings.Repeat("c", 32), repository, point, now)
				f.expectExecRejectedInRollback(t, db, `DELETE FROM task_runs WHERE id = 1`)
				f.expectExecRejectedInRollback(t, db, `DELETE FROM tasks WHERE id = 1`)
				f.expectExecRejectedInRollback(t, db, `DELETE FROM nodes WHERE id = 1`)
				f.expectExecRejectedInRollback(t, db, `DELETE FROM recovery_points WHERE id = ?`, point)
				f.expectExecRejectedInRollback(t, db, `DELETE FROM backup_repositories WHERE id = ?`, repository)
				f.mustExec(t, db, `DELETE FROM database_backup_artifacts`)
			}
			f.expectExecRejectedInRollback(t, db, `DELETE FROM database_backup_usage`)
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`UPDATE schema_migrations SET version = 108`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`UPDATE schema_migrations SET version = 107`); err != nil {
				t.Fatal(err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := m.Steps(-1); err == nil {
				t.Fatal("used database backup schema permitted downgrade")
			}
			assertMigrationVersion(t, m, 107)
			if err := validateMinimumRecoverySchema(db, f.engine, 107); err != nil {
				t.Fatal(err)
			}
			var down []byte
			if f.engine == "sqlite" {
				down, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000107_database_backup.down.sql")
			} else {
				down, err = postgresMigrationsFS.ReadFile("migrations/postgres/000107_database_backup.down.sql")
			}
			if err != nil {
				t.Fatal(err)
			}
			tx, err = db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			_, downErr := tx.Exec(string(down))
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if downErr == nil {
				t.Fatal("direct down accepted used schema")
			}
			assertMigrationVersion(t, m, 107)
		})
	}
	t.Run("SchemaDrift", func(t *testing.T) {
		for _, kind := range []string{"index", "guard", "marker"} {
			t.Run(kind, func(t *testing.T) {
				m, db := f.openStateAt(t, latestMigrationVersion)
				switch kind {
				case "index":
					f.mustExec(t, db, `DROP INDEX idx_database_backup_repairs_old_target`)
				case "guard":
					if f.engine == "sqlite" {
						f.mustExec(t, db, `DROP TRIGGER trg_database_backup_downgrade_insert`)
						f.mustExec(t, db, `CREATE TRIGGER trg_database_backup_downgrade_insert BEFORE INSERT ON schema_migrations BEGIN SELECT 1; END`)
					} else {
						f.mustExec(t, db, `CREATE OR REPLACE FUNCTION database_backup_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END; $$`)
					}
				case "marker":
					if f.engine == "sqlite" {
						f.mustExec(t, db, `DROP TRIGGER trg_database_backup_policy_update`)
					} else {
						f.mustExec(t, db, `ALTER TABLE policies DISABLE TRIGGER trg_database_backup_policy_used`)
					}
				}
				gormDB := f.recoveryWorkerGorm(t, db)
				if err := VerifyCurrentSchema(gormDB, f.engine); !errors.Is(err, ErrMigrationSchemaDrift) {
					t.Fatalf("accepted drift: %v", err)
				}
				if err := RunMigrations(gormDB, f.engine); !errors.Is(err, ErrMigrationSchemaDrift) {
					t.Fatalf("startup accepted drift: %v", err)
				}
				assertMigrationVersion(t, m, latestMigrationVersion)
			})
		}
	})
}
