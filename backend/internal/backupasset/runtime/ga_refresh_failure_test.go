package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/ga"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
)

func TestFailedInventoryRefreshInvalidatesOldEvidenceUntilMatchingRetry(t *testing.T) {
	fixture := newAdmissionControllerFixture(t, false, nil)
	db := fixture.db
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.BackupRepository{}, &model.RecoveryPointLifecycleTombstone{}, &model.BackupAssetInstallation{}, &model.BackupAssetInventoryRun{}, &model.BackupAssetRepositoryConflict{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	inventory := ga.NewInventoryService(ga.InventoryDependencies{DB: db})
	if _, err := inventory.DryRun(ctx); err != nil {
		t.Fatal(err)
	}
	ready := ga.NewDatabaseReadiness(ga.DatabaseReadinessDependencies{DB: db, ExportValid: func(context.Context) (bool, error) { return true, nil }, KeysReady: func(context.Context) (bool, error) { return true, nil }})
	snapshot, err := ready.CurrentReadiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := inventory.MaterializeReadiness(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if err := inventory.RecordEnablementSucceeded(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := db.Create(&model.BackupAssetManagedHistoryLatch{ID: "installation", Scope: "installation", FirstSemantics: "native_snapshot", FirstOrigin: "publication", FirstSeenAt: now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := inventory.DryRun(ctx); err != nil {
		t.Fatal(err)
	}
	runtime := EnablementRuntime(ready, nil).WithInventory(inventory)
	old, err := runtime.Readiness(ctx)
	if err != nil || ga.EvaluateEnablement(old.Snapshot) != nil {
		t.Fatalf("old readiness=%+v err=%v", old, err)
	}
	if err := db.Create(&model.Task{Name: "changed", NodeID: 1, ExecutorType: "command"}).Error; err != nil {
		t.Fatal(err)
	}
	failure := errors.New("inventory insert failed")
	const callback = "test:reject_inventory_run"
	if err := db.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "backup_asset_inventory_runs" {
			_ = tx.AddError(failure)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.RunInventory(ctx); !errors.Is(err, failure) {
		t.Fatalf("refresh error=%v", err)
	}
	if err := db.Callback().Create().Remove(callback); err != nil {
		t.Fatal(err)
	}
	var installation model.BackupAssetInstallation
	if err := db.Where("slot = ?", 1).First(&installation).Error; err != nil {
		t.Fatal(err)
	}
	if installation.InventoryDigest != old.Snapshot.InventoryDigest {
		t.Fatalf("failed write changed digest=%s", installation.InventoryDigest)
	}
	blocked, err := runtime.Readiness(ctx)
	if err != nil || blocked.Snapshot.InventoryComplete || ga.EvaluateEnablement(blocked.Snapshot) == nil {
		t.Fatalf("stale readiness=%+v err=%v", blocked, err)
	}
	if _, err := runtime.Acknowledge(ctx, 7, old.Snapshot.InventoryDigest); !errors.Is(err, ga.ErrEnablementBlocked) {
		t.Fatalf("stale acknowledgment=%v", err)
	}
	if err := runtime.authorizeEnablement(ctx); !errors.Is(err, ga.ErrEnablementBlocked) {
		t.Fatalf("stale enablement=%v", err)
	}
	retry, err := runtime.RunInventory(ctx)
	if err != nil || !retry.Snapshot.InventoryComplete || !errors.Is(ga.EvaluateEnablement(retry.Snapshot), ga.ErrEnablementAckRequired) {
		t.Fatalf("retry=%+v err=%v", retry, err)
	}
	if _, err := runtime.Acknowledge(ctx, 7, old.Snapshot.InventoryDigest); !errors.Is(err, ga.ErrInventoryDigestMismatch) {
		t.Fatalf("old digest acknowledged: %v", err)
	}
	if _, err := runtime.Acknowledge(ctx, 7, retry.Snapshot.InventoryDigest); err != nil {
		t.Fatal(err)
	}
	if err := runtime.authorizeEnablement(ctx); err != nil {
		t.Fatalf("current acknowledgment: %v", err)
	}
}

func TestSuccessfulInventoryRefreshKeepsManagedFeatureLive(t *testing.T) {
	fixture := newAdmissionControllerFixture(t, false, nil)
	db := fixture.db
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.BackupRepository{}, &model.RecoveryPointLifecycleTombstone{}, &model.BackupAssetInstallation{}, &model.BackupAssetInventoryRun{}, &model.BackupAssetRepositoryConflict{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inventory := ga.NewInventoryService(ga.InventoryDependencies{DB: db})
	if _, err := inventory.DryRun(ctx); err != nil {
		t.Fatal(err)
	}
	ready := ga.NewDatabaseReadiness(ga.DatabaseReadinessDependencies{DB: db, ExportValid: func(context.Context) (bool, error) { return true, nil }, KeysReady: func(context.Context) (bool, error) { return true, nil }})
	snapshot, err := ready.CurrentReadiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := inventory.MaterializeReadiness(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if err := inventory.RecordEnablementSucceeded(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := db.Create(&model.BackupAssetManagedHistoryLatch{ID: "installation", Scope: "installation", FirstSemantics: "native_snapshot", FirstOrigin: "publication", FirstSeenAt: now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := inventory.DryRun(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fixture.controller.InitializeManaged(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := ready.CurrentReadiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runtime := EnablementRuntime(ready, fixture.controller).WithFoundation(backupasset.NewFoundationService(runtimeFoundationSettings(true))).WithInventory(inventory)
	if live, err := runtime.FeatureLive(); err != nil || !live {
		t.Fatalf("before refresh FeatureLive=%t err=%v", live, err)
	}
	token, err := fixture.controller.Acquire(ctx, publication.OperationLegacyBackup)
	if err != nil {
		t.Fatal(err)
	}
	if token.Mode() != publication.AdmissionManaged {
		t.Fatalf("admission mode=%s", token.Mode())
	}
	if err := token.Close(); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	const callback = "test:pause_inventory_facts"
	if err := db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "tasks" {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct {
		report ga.AdminReport
		err    error
	}, 1)
	go func() {
		report, err := runtime.RunInventory(ctx)
		done <- struct {
			report ga.AdminReport
			err    error
		}{report: report, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("inventory did not reach fact query")
	}
	if live, err := runtime.FeatureLive(); err != nil || !live {
		t.Fatalf("during unchanged refresh FeatureLive=%t err=%v", live, err)
	}
	close(release)
	result := <-done
	if result.err != nil || result.report.Snapshot.InventoryDigest != before.InventoryDigest {
		t.Fatalf("unchanged refresh digest=%q want=%q err=%v", result.report.Snapshot.InventoryDigest, before.InventoryDigest, result.err)
	}
	if err := db.Callback().Query().Remove(callback); err != nil {
		t.Fatal(err)
	}
	if live, err := runtime.FeatureLive(); err != nil || !live {
		t.Fatalf("after refresh FeatureLive=%t err=%v", live, err)
	}
}
