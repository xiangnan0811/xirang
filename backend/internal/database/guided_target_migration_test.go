package database

import (
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestGuidedTargetMigrationSQLite(t *testing.T) {
	testGuidedTargetMigration(t, newSQLiteMigrationFixture(t))
}
func TestGuidedTargetMigrationPostgres(t *testing.T) {
	testGuidedTargetMigration(t, newRequiredPostgresMigrationFixture(t))
}

func testGuidedTargetMigration(t *testing.T, f migrationFixture) {
	t.Helper()
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	t.Run("UnusedDownAndReupgrade", func(t *testing.T) {
		m, db := f.openAt(t, 104)
		f.seedRecoveryMigrationPurgeablePlan(t, db, "guided-old", 1, now)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 105)
		if err := validateMinimumRecoverySchema(db, f.engine, 105); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM backup_asset_guided_targets`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("unexpected backfill: count=%d err=%v", count, err)
		}
		if err := m.Steps(-1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 104)
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		if err := validateMinimumRecoverySchema(db, f.engine, 105); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("AuthorityAndDowngrade", func(t *testing.T) {
		m, db := f.openAt(t, 105)
		plan := f.seedRecoveryMigrationPurgeablePlan(t, db, "guided", 2, now)
		other := f.seedRecoveryMigrationPurgeablePlan(t, db, "other", 3, now)
		insert := `INSERT INTO backup_asset_guided_targets (plan_id, target_node_id, target_root_id, encrypted_leaf, parent_device, parent_inode, parent_mount_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
		valid := []any{plan.PlanID, plan.NodeID, "root-guided", "enc:leaf", "18446744073709551615", "9223372036854775808", "0", now}
		f.expectExecRejectedInRollback(t, db, insert, valid...) // non-guided provenance
		f.mustExec(t, db, `UPDATE backup_asset_recovery_plans SET endpoint = '/api/v1/recovery-plans/guided' WHERE id = ?`, plan.PlanID)
		f.mustExec(t, db, `UPDATE backup_asset_recovery_plans SET endpoint = '/api/v1/recovery-plans/guided' WHERE id = ?`, other.PlanID)
		for _, bad := range []struct {
			index int
			value any
		}{
			{0, "missing"}, {1, other.NodeID}, {2, "root-other"}, {3, ""},
			{4, "18446744073709551616"}, {4, "-1"}, {5, "01"}, {6, "1x"},
		} {
			args := append([]any(nil), valid...)
			args[bad.index] = bad.value
			f.expectExecRejectedInRollback(t, db, insert, args...)
		}
		f.mustExec(t, db, insert, valid...)
		f.mustExec(t, db, `UPDATE backup_asset_recovery_plans SET target_root_id = 'root-guided' WHERE id = ?`, other.PlanID)
		duplicate := append([]any(nil), valid...)
		duplicate[0], duplicate[1] = other.PlanID, other.NodeID
		f.expectExecRejectedInRollback(t, db, insert, duplicate...)
		if f.engine == "sqlite" {
			f.expectExecRejectedInRollback(t, db, strings.Replace(insert, "INSERT INTO", "INSERT OR REPLACE INTO", 1), duplicate...)
		}
		for _, query := range []string{
			`UPDATE backup_asset_guided_targets SET parent_inode = '3' WHERE plan_id = ?`,
			`DELETE FROM backup_asset_guided_targets WHERE plan_id = ?`,
			`DELETE FROM backup_asset_recovery_plans WHERE id = ?`,
			`UPDATE backup_asset_recovery_plans SET endpoint = 'other' WHERE id = ?`,
			`UPDATE backup_asset_recovery_plans SET target_root_id = 'other' WHERE id = ?`,
			`UPDATE backup_asset_recovery_plans SET encrypted_target_root_locator = 'enc:changed' WHERE id = ?`,
			`UPDATE backup_asset_recovery_plans SET root_locator_digest = 'changed' WHERE id = ?`,
		} {
			f.expectExecRejectedInRollback(t, db, query, plan.PlanID)
		}
		if f.engine == "sqlite" {
			f.expectExecRejectedInRollback(t, db, strings.Replace(insert, "INSERT INTO", "INSERT OR REPLACE INTO", 1), valid...)
		}
		var device, inode string
		if err := db.QueryRow(f.bind(`SELECT parent_device, parent_inode FROM backup_asset_guided_targets WHERE plan_id = ?`), plan.PlanID).Scan(&device, &inode); err != nil || device != valid[4] || inode != valid[5] {
			t.Fatalf("identity lost: %q %q %v", device, inode, err)
		}
		want := gormColumnNames(t, model.BackupAssetGuidedTarget{})
		var got []string
		if f.engine == "sqlite" {
			got = sqliteColumnNames(t, db, "backup_asset_guided_targets")
		} else {
			got = postgresColumnNames(t, db, "backup_asset_guided_targets")
		}
		sort.Strings(want)
		sort.Strings(got)
		if strings.Join(want, ",") != strings.Join(got, ",") {
			t.Fatalf("model/schema mismatch: got %v want %v", got, want)
		}
		if err := m.Steps(-1); err == nil {
			t.Fatal("used downgrade succeeded")
		}
		assertMigrationVersion(t, m, 105)
		if err := validateMinimumRecoverySchema(db, f.engine, 105); err != nil {
			t.Fatal(err)
		}
		var down []byte
		var err error
		if f.engine == "sqlite" {
			down, err = sqliteMigrationsFS.ReadFile("migrations/sqlite/000105_guided_targets.down.sql")
		} else {
			down, err = postgresMigrationsFS.ReadFile("migrations/postgres/000105_guided_targets.down.sql")
		}
		if err != nil {
			t.Fatal(err)
		}
		f.expectExecRejectedInRollback(t, db, string(down))
	})
	t.Run("SchemaDrift", func(t *testing.T) {
		_, db := f.openStateAt(t, 105)
		if f.engine == "sqlite" {
			f.mustExec(t, db, `DROP TRIGGER trg_guided_target_downgrade_update`)
			f.mustExec(t, db, `CREATE TRIGGER trg_guided_target_downgrade_update BEFORE UPDATE ON schema_migrations BEGIN SELECT 1; END`)
		} else {
			f.mustExec(t, db, `CREATE OR REPLACE FUNCTION guided_target_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END; $$`)
		}
		for _, verify := range []func() error{
			func() error { return validateMinimumRecoverySchema(db, f.engine, 105) },
			func() error { return RunMigrations(f.recoveryWorkerGorm(t, db), f.engine) },
			func() error { return VerifyCurrentSchema(f.recoveryWorkerGorm(t, db), f.engine) },
		} {
			if err := verify(); !errors.Is(err, ErrMigrationSchemaDrift) {
				t.Fatalf("accepted ineffective downgrade guard: %v", err)
			}
		}
	})
}
