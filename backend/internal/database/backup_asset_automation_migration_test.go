package database

import (
	"errors"
	"strings"
	"testing"
)

func TestBackupAssetAutomationMigrationSQLite(t *testing.T) {
	testBackupAssetAutomationMigration(t, newSQLiteMigrationFixture(t))
}

func TestBackupAssetAutomationMigrationPostgres(t *testing.T) {
	testBackupAssetAutomationMigration(t, newRequiredPostgresMigrationFixture(t))
}

func testBackupAssetAutomationMigration(t *testing.T, f migrationFixture) {
	t.Helper()
	t.Run("UnusedDownAndReupgrade", func(t *testing.T) {
		m, db := f.openAt(t, 107)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 108)
		if err := validateMinimumRecoverySchema(db, f.engine, 108); err != nil {
			t.Fatal(err)
		}
		var used int
		if err := db.QueryRow(`SELECT used FROM backup_asset_automation WHERE slot = 1`).Scan(&used); err != nil || used != 0 {
			t.Fatalf("seed: used=%d err=%v", used, err)
		}
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_automation SET used = 2`)
		f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_automation SET slot = 2`)
		f.expectExecRejectedInRollback(t, db, `INSERT INTO backup_asset_auto_links (task_id, fingerprint, actor_id) VALUES (123, NULL, 4)`)
		f.expectExecRejectedInRollback(t, db, `DELETE FROM backup_asset_automation`)
		if f.engine == "sqlite" {
			f.expectExecRejectedInRollback(t, db, `INSERT OR REPLACE INTO backup_asset_automation (slot, used) VALUES (1, 0)`)
		}
		if err := m.Steps(-1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 107)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 108); err != nil {
			t.Fatal(err)
		}
	})
	for _, kind := range []string{"runtime", "approval"} {
		t.Run("UsedDown/"+kind, func(t *testing.T) {
			m, db := f.openAt(t, 107)
			if err := m.Steps(1); err != nil {
				t.Fatal(err)
			}
			if kind == "runtime" {
				f.mustExec(t, db, `UPDATE backup_asset_automation SET used = 1 WHERE slot = 1`)
			} else {
				f.mustExec(t, db, `INSERT INTO backup_asset_auto_links (task_id, fingerprint, actor_id) VALUES (123, ?, 4)`, strings.Repeat("a", 64))
				f.mustExec(t, db, `DELETE FROM backup_asset_auto_links WHERE task_id = 123`)
			}
			f.expectExecRejectedInRollback(t, db, `UPDATE backup_asset_automation SET used = 0 WHERE slot = 1`)
			f.expectExecRejectedInRollback(t, db, `DELETE FROM backup_asset_automation`)
			if f.engine == "sqlite" {
				f.expectExecRejectedInRollback(t, db, `INSERT OR REPLACE INTO backup_asset_automation (slot, used) VALUES (1, 0)`)
			}
			f.expectExecRejectedInRollback(t, db, `UPDATE schema_migrations SET version = 107, dirty = ?`, true)
			if err := m.Steps(-1); err == nil {
				t.Fatal("used automation allowed downgrade")
			}
			assertMigrationVersion(t, m, 108)
			var down []byte
			var err error
			if f.engine == "sqlite" {
				down, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000108_backup_asset_automation.down.sql")
			} else {
				down, err = postgresMigrationsFS.ReadFile("migrations/postgres/000108_backup_asset_automation.down.sql")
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
				t.Fatal("direct down accepted used automation")
			}
			assertMigrationVersion(t, m, 108)
			if err := validateMinimumRecoverySchema(db, f.engine, 108); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, kind := range []string{"guard", "marker", "seed"} {
		t.Run("SchemaDrift/"+kind, func(t *testing.T) {
			m, db := f.openStateAt(t, 108)
			switch kind {
			case "guard":
				if f.engine == "sqlite" {
					f.mustExec(t, db, `DROP TRIGGER trg_backup_asset_automation_downgrade_insert`)
					f.mustExec(t, db, `CREATE TRIGGER trg_backup_asset_automation_downgrade_insert BEFORE INSERT ON schema_migrations BEGIN SELECT 1; END`)
				} else {
					f.mustExec(t, db, `CREATE OR REPLACE FUNCTION backup_asset_automation_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END; $$`)
				}
			case "marker":
				if f.engine == "sqlite" {
					f.mustExec(t, db, `DROP TRIGGER trg_backup_asset_auto_links_used`)
				} else {
					f.mustExec(t, db, `ALTER TABLE backup_asset_auto_links DISABLE TRIGGER trg_backup_asset_auto_links_used`)
				}
			case "seed":
				if f.engine == "sqlite" {
					f.mustExec(t, db, `DROP TRIGGER trg_backup_asset_automation_no_delete`)
				} else {
					f.mustExec(t, db, `ALTER TABLE backup_asset_automation DISABLE TRIGGER trg_backup_asset_automation_immutable`)
				}
				f.mustExec(t, db, `DELETE FROM backup_asset_automation`)
				if f.engine == "sqlite" {
					f.mustExec(t, db, `CREATE TRIGGER trg_backup_asset_automation_no_delete BEFORE DELETE ON backup_asset_automation BEGIN SELECT RAISE(ABORT, 'backup asset automation marker is permanent'); END`)
				} else {
					f.mustExec(t, db, `ALTER TABLE backup_asset_automation ENABLE TRIGGER trg_backup_asset_automation_immutable`)
				}
			}
			gdb := f.recoveryWorkerGorm(t, db)
			if err := VerifyCurrentSchema(gdb, f.engine); !errors.Is(err, ErrMigrationSchemaDrift) {
				t.Fatalf("verification accepted drift: %v", err)
			}
			if err := RunMigrations(gdb, f.engine); !errors.Is(err, ErrMigrationSchemaDrift) {
				t.Fatalf("startup accepted drift: %v", err)
			}
			assertMigrationVersion(t, m, 108)
		})
	}
	t.Run("NewerVersionBeforeFixup", func(t *testing.T) {
		m, db := f.open(t)
		if err := m.Up(); err != nil {
			t.Fatal(err)
		}
		head, dirty, err := m.Version()
		if err != nil || dirty {
			t.Fatalf("migration head: version=%d dirty=%v err=%v", head, dirty, err)
		}
		future := head + 1
		f.mustExec(t, db, `ALTER TABLE policies RENAME COLUMN bwlimit TO bw_limit`)
		f.mustExec(t, db, `UPDATE schema_migrations SET version = ?`, future)
		err = RunMigrations(f.recoveryWorkerGorm(t, db), f.engine)
		if !errors.Is(err, ErrMigrationSchemaDrift) || !strings.Contains(err.Error(), "newer_than_compiled_version") {
			t.Fatalf("newer version accepted: %v", err)
		}
		exists, err := migrationColumnExists(db, f.engine, "policies", "bw_limit")
		if err != nil || !exists {
			t.Fatalf("legacy column changed before rejection: exists=%v err=%v", exists, err)
		}
		assertMigrationVersion(t, m, future)
	})
}
