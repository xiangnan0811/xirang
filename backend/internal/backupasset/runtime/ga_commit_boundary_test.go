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

func TestFoundationEditPreservesDisabledAdmissionAfterInventoryFailure(t *testing.T) {
	for _, history := range []bool{false, true} {
		name := "pristine"
		if history {
			name = "rollback_safe"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newAdmissionControllerFixture(t, false, &runtimeTombstoneSource{installation: history})
			if err := fixture.controller.InitializeDisabled(context.Background()); err != nil {
				t.Fatal(err)
			}
			prior, err := fixture.controller.CurrentMode()
			if err != nil {
				t.Fatal(err)
			}
			events := []string{}
			export := &runtimeExportSettingsManagerFake{events: &events}
			recovery := &featureTransitionContextAwareRecoveryProbe{}
			values := runtimeFoundationSettings(true)
			runtime := &Runtime{admission: fixture.controller, transitioner: fixture.controller, exportManager: export, recoveryManager: recovery, foundation: backupasset.NewFoundationService(values), enablement: readyGAEnablement()}
			runtime.inventory = ga.NewInventoryService(ga.InventoryDependencies{Source: &startupInventorySource{fail: true}, Store: startupInventoryStore{}})
			if err := runtime.authorizeRequestedStartupEnablement(context.Background()); !errors.Is(err, ga.ErrEnablementBlocked) {
				t.Fatalf("startup observation=%v", err)
			}
			effective := runtimeFoundationSettings(true)
			effective["backup_assets.retention_reconcile_interval"] = "6m"
			persisted := false
			err = runtime.TransitionBackupAssetSettingsContextWithRestore(context.Background(), values, map[string]string{"backup_assets.retention_reconcile_interval": "6m"}, effective, backupasset.ExportConfig{}, func(context.Context) error { persisted = true; return nil }, func(context.Context) error { return nil })
			if err != nil || !persisted {
				t.Fatalf("foundation edit persisted=%t err=%v", persisted, err)
			}
			token, err := fixture.controller.Acquire(context.Background(), publication.OperationLegacyBackup)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := token.Close(); err != nil {
					t.Errorf("close admission token: %v", err)
				}
			}()
			if token.Mode() != prior || prior == publication.AdmissionManaged {
				t.Fatalf("prior=%s token=%s", prior, token.Mode())
			}
			if len(export.globalEnabled) != 1 || export.globalEnabled[0] {
				t.Fatalf("export global=%v", export.globalEnabled)
			}
			if recovery.ctx == nil || recoveryRuntimeConfigFromContext(recovery.ctx, backupasset.RecoveryConfig{}).GlobalAllowed {
				t.Fatal("recovery became globally allowed")
			}
			if live, err := runtime.FeatureLive(); err != nil || live {
				t.Fatalf("FeatureLive=%t err=%v", live, err)
			}
		})
	}
}

func TestEnableRechecksCommittedInventoryAfterDrain(t *testing.T) {
	for _, failRefresh := range []bool{false, true} {
		name := "complete_changed_inventory_succeeds"
		if failRefresh {
			name = "failed_refresh_blocks"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newAdmissionControllerFixture(t, false, nil)
			db := fixture.db
			if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.BackupRepository{}, &model.RecoveryPointLifecycleTombstone{}, &model.BackupAssetInstallation{}, &model.BackupAssetInventoryRun{}, &model.BackupAssetRepositoryConflict{}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			inventory := ga.NewInventoryService(ga.InventoryDependencies{DB: db})
			ctx := context.Background()
			if _, err := inventory.DryRun(ctx); err != nil {
				t.Fatal(err)
			}
			ready := ga.NewDatabaseReadiness(ga.DatabaseReadinessDependencies{DB: db, ExportValid: func(context.Context) (bool, error) { return true, nil }, KeysReady: func(context.Context) (bool, error) { return true, nil }})
			fresh, err := ready.CurrentReadiness(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := inventory.MaterializeReadiness(ctx, fresh); err != nil {
				t.Fatal(err)
			}
			if err := inventory.RecordEnablementSucceeded(ctx); err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&model.BackupAssetManagedHistoryLatch{ID: "installation", Scope: "installation", FirstSemantics: "native_snapshot", FirstOrigin: "publication", FirstSeenAt: now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := inventory.DryRun(ctx); err != nil {
				t.Fatal(err)
			}
			if err := fixture.controller.InitializeDisabled(ctx); err != nil {
				t.Fatal(err)
			}
			prior, err := fixture.controller.CurrentMode()
			if err != nil {
				t.Fatal(err)
			}
			events := []string{}
			runtime := EnablementRuntime(ready, fixture.controller).WithInventory(inventory)
			runtime.contentManager = &runtimeContentManagerFake{events: &events}
			worker, err := NewSearchWorker(SearchWorkerDependencies{Config: func() (SearchWorkerConfig, error) {
				return SearchWorkerConfig{Enabled: true, ReconcileInterval: time.Minute, ReconcileBatchSize: 10, WorkerConcurrency: 1}, nil
			}, Backend: newSearchWorkerBackendFake()})
			if err != nil {
				t.Fatal(err)
			}
			runtime.searchWorker = worker
			token, err := fixture.controller.Acquire(ctx, publication.OperationLegacyBackup)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			persisted := false
			go func() { done <- runtime.TransitionFeature(ctx, true, func() error { persisted = true; return nil }) }()
			fixture.waitTransitioning(t)
			if err := db.Create(&model.Task{Name: "ga-change", NodeID: 1, ExecutorType: "command"}).Error; err != nil {
				t.Fatal(err)
			}
			refreshErr := errors.New("inventory refresh failed")
			const callback = "test:reject_inventory_during_enable"
			if failRefresh {
				if err := db.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
					if tx.Statement.Table == "backup_asset_inventory_runs" {
						_ = tx.AddError(refreshErr)
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			_, err = runtime.RunInventory(ctx)
			if failRefresh {
				if !errors.Is(err, refreshErr) {
					t.Fatalf("refresh error=%v", err)
				}
				if err := db.Callback().Create().Remove(callback); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if err := token.Close(); err != nil {
				t.Fatal(err)
			}
			err = <-done
			mode, modeErr := fixture.controller.CurrentMode()
			if modeErr != nil {
				t.Fatal(modeErr)
			}
			if !failRefresh {
				if err != nil || !persisted || mode != publication.AdmissionManaged {
					t.Fatalf("complete refresh transition err=%v persisted=%t mode=%s", err, persisted, mode)
				}
			} else if !errors.Is(err, ga.ErrEnablementBlocked) || persisted || mode != prior {
				t.Fatalf("failed refresh transition err=%v persisted=%t mode=%s prior=%s", err, persisted, mode, prior)
			} else if len(worker.wake) != 0 {
				t.Fatal("rejected enable queued a search wake")
			}
		})
	}
}
