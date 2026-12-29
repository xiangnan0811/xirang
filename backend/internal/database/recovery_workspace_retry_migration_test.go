package database

import (
	"testing"
	"time"
)

func TestRecoveryWorkspaceRetryMigrationSQLite(t *testing.T) {
	testWorkspaceRetryMigration(t, newSQLiteMigrationFixture(t))
}
func TestRecoveryWorkspaceRetryMigrationPostgres(t *testing.T) {
	testWorkspaceRetryMigration(t, newRequiredPostgresMigrationFixture(t))
}
func testWorkspaceRetryMigration(t *testing.T, f migrationFixture) {
	m, db := f.openAt(t, 108)
	aggregate := f.seedRecoveryMigrationAggregate(t, db, "8", 108, time.Now().UTC().Truncate(time.Second), true)
	for range 2 {
		if err := m.Steps(1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 109)
		assertBackupAssetRecoveryModelParity(t, f, db, 109)
		if err := validateMinimumRecoverySchema(db, f.engine, 109); err != nil {
			t.Fatal(err)
		}
		var id, reason string
		var immediate bool
		if err := db.QueryRow("SELECT id,workspace_cleanup_reason,workspace_cleanup_retry_at IS NULL FROM backup_asset_recovery_jobs").Scan(&id, &reason, &immediate); err != nil || id != aggregate.JobID || reason != "" || !immediate {
			t.Fatalf("legacy cleanup eligibility: reason=%q immediate=%v err=%v", reason, immediate, err)
		}
		f.expectExecRejectedInRollback(t, db, "UPDATE backup_asset_recovery_jobs SET workspace_cleanup_reason = '/private'")
		if err := m.Steps(-1); err != nil {
			t.Fatal(err)
		}
		assertMigrationVersion(t, m, 108)
		assertBackupAssetRecoveryModelParity(t, f, db, 108)
	}
}
