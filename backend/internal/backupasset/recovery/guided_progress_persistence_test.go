package recovery

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

func TestGuidedFinalProgressDoesNotMutateActiveDeliveryOrTerminalTiming(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_GUIDED_PROGRESS_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, state TEXT)`,
		`CREATE TABLE backup_asset_recovery_attempts (id TEXT PRIMARY KEY, job_id TEXT, owner_id TEXT, fence INTEGER, created_at DATETIME)`,
		`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT PRIMARY KEY, intent_digest TEXT, encrypted_destination TEXT, encrypted_execution_receipts TEXT, phase TEXT, revision INTEGER, updated_at DATETIME)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := db.Exec(`INSERT INTO backup_asset_recovery_jobs VALUES (?, ?)`, "job", "running").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_attempts VALUES (?, ?, ?, ?, ?)`, "attempt", "job", "worker", 1, now).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_deliveries VALUES (?, ?, ?, ?, ?, ?, ?)`, "job", "intent", "", "", "awaiting_files", 4, now).Error; err != nil {
		t.Fatal(err)
	}
	registry := NewGuidedProgressRegistry()
	claim := RecoveryWorkerClaim{JobID: "job", AttemptID: "attempt", WorkerID: "worker", AttemptFence: 1, AbsoluteDeadline: now.Add(time.Hour)}
	ctx, finish := beginGuidedProgress(WithGuidedProgressRegistry(context.Background(), registry), claim, now)
	defer finish()
	guidedStage(ctx, "verifying")
	coordinator := &WorkerCoordinator{db: db, now: time.Now}
	coordinator.saveGuidedFinalProgress(ctx, claim)
	var row model.BackupAssetRecoveryDelivery
	if err := db.Where("job_id = ?", "job").Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.EncryptedExecutionReceipts != "" || row.Revision != 4 || !row.UpdatedAt.Equal(now) {
		t.Fatalf("active delivery changed: %+v", row)
	}
	if err := db.Exec(`UPDATE backup_asset_recovery_jobs SET state = ? WHERE id = ?`, "failed", "job").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE backup_asset_recovery_deliveries SET phase = ? WHERE job_id = ?`, "failed", "job").Error; err != nil {
		t.Fatal(err)
	}
	coordinator.saveGuidedFinalProgress(ctx, claim)
	if err := db.Where("job_id = ?", "job").Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if got := GuidedReceiptProgress(row); got == nil || got.Stage != "verifying" || row.Revision != 4 || !row.UpdatedAt.Equal(now) {
		t.Fatalf("terminal progress or timing: row=%+v progress=%+v", row, got)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_attempts VALUES (?, ?, ?, ?, ?)`, "newer", "job", "worker", 2, now.Add(time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	guidedStage(ctx, "publishing")
	coordinator.saveGuidedFinalProgress(ctx, claim)
	if err := db.Where("job_id = ?", "job").Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if got := GuidedReceiptProgress(row); got == nil || got.Stage != "verifying" {
		t.Fatalf("older attempt replaced terminal observation: %+v", got)
	}
}

func TestRecoveryPendingExecutionPositionsIncludeCompletedPrefix(t *testing.T) {
	fixture := newRecoveryExecutionFixtureWithKinds(t, []RecoveryOperationKind{RecoveryOperationCreate, RecoveryOperationCreate, RecoveryOperationSkip})
	executed, err := fixture.service.Authorize(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	coordinator := newRecoveryWorkerCoordinator(t, fixture)
	target := &recoveryExecutionTargetFake{db: fixture.db, now: func() time.Time { return fixture.now }}
	coordinator.target = target
	claim, found, err := coordinator.ClaimNext(context.Background(), "progress-prefix-worker")
	if err != nil || !found || claim.JobID != executed.JobID {
		t.Fatalf("claim: found=%v err=%v", found, err)
	}
	const callback = "test:progress-prefix-projection-crash"
	if err := fixture.db.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == (model.BackupAssetRecoveryCheckpoint{}).TableName() && len(target.writes) == 2 {
			_ = tx.AddError(errors.New("test projection interruption"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	source := newRecoveryRepositoryContractSource(t, fixture.db, claim.JobID)
	_ = coordinator.ExecuteClaim(context.Background(), claim, source, "")
	if err := fixture.db.Callback().Create().Remove(callback); err != nil {
		t.Fatal(err)
	}
	snapshot, err := coordinator.loadOrdinarySourceDeclarationSnapshot(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.pendingExecutionPositions) != 2 || snapshot.pendingExecutionPositions[0] != 2 || snapshot.pendingExecutionPositions[1] != 3 {
		t.Fatalf("pending execution positions: %v", snapshot.pendingExecutionPositions)
	}
	var job model.BackupAssetRecoveryJob
	if err := fixture.db.Where("id = ?", claim.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	if !snapshot.jobCreatedAt.Equal(job.CreatedAt) {
		t.Fatalf("admission time changed: %s != %s", snapshot.jobCreatedAt, job.CreatedAt)
	}
}
