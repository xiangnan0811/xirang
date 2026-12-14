package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
)

// This fixture uses the production runtime's validation, graph builder and
// publication, while controlling the target scan so offline transitions are deterministic.
func productionRecoveryLatchFixture(t *testing.T, offline bool) (*Runtime, *managedRecoveryRuntime, *managedRecoveryDowngradeReconcilerFake) {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	db := openProcessingRuntimeTestDB(t)
	if err := db.AutoMigrate(
		&model.BackupAssetRecoveryPlan{}, &model.BackupAssetRecoveryPlanItem{},
		&model.BackupAssetRecoveryPreflight{}, &model.BackupAssetRecoveryGrant{},
		&model.BackupAssetRecoveryJob{}, &model.BackupAssetRecoveryJobItem{},
		&model.BackupAssetRecoveryAttempt{}, &model.BackupAssetRecoveryCheckpoint{},
		&model.BackupAssetRecoveryEvidence{}, &model.BackupAssetRecoveryResultSet{},
		&model.BackupAssetRecoveryResult{}, &model.BackupAssetRecoveryNodeLease{},
		&model.BackupAssetGuidedTarget{}, &model.Node{}, &model.Task{}, &model.TaskRun{},
		&model.BackupRepository{}, &model.RepositoryAccessBinding{}, &model.TaskRepositoryLink{},
	); err != nil {
		t.Fatal(err)
	}
	service := settings.NewService(db)
	if err := service.UpdateMany(map[string]string{
		"backup_assets.enabled": "true", "backup_assets.recovery.enabled": "true",
		"backup_assets.worker_local_enabled": "true", "backup_assets.derived_store_root": filepath.Join(t.TempDir(), "derived"),
	}); err != nil {
		t.Fatal(err)
	}
	transport := &runtimeTransportFake{}
	dependencies := Dependencies{DB: db, Settings: service, Transport: transport, StreamTransport: transport,
		StagedPayload: &runtimeStagedPayloadFake{}, Metrics: publication.NoopMetrics{},
		ContentMetrics: content.NoopMetrics{}, SessionRevocations: &runtimeSessionRevocationsFake{}}
	setRuntimeAlertDispatcherForTest(t, &dependencies, alerting.NewDispatcher(db, service, nil))
	runtime, err := New(dependencies)
	if err != nil {
		t.Fatal(err)
	}
	runtime.processingManager.bundledProcessingFingerprint = strings.Repeat("a", 64)
	if err := runtime.processingManager.Startup(context.Background()); err != nil {
		t.Fatal(err)
	}
	seedRecoveryBundledSnapshot(t, runtime.processingManager, strings.Repeat("a", 64), time.Now())
	if !runtime.processingManager.recoverySecurityReady() {
		t.Fatal("Processing security did not start")
	}
	manager := runtime.recoveryManager.(*managedRecoveryRuntime)
	scan := &managedRecoveryDowngradeReconcilerFake{result: recovery.RecoveryReconciliationResult{
		State: recovery.RecoveryReconciliationClear, Complete: true, AdmissionReady: true,
	}}
	if offline {
		scan.err = recovery.ErrRecoveryReconciliationUnavailable
	}
	build := manager.build
	manager.build = func(ctx context.Context, config backupasset.RecoveryConfig) (*managedRecoveryGraph, error) {
		graph, err := build(ctx, config)
		if err == nil && graph != nil && graph.reconciliationOwner != nil {
			graph.downgradeReconciler = scan
			graph.reconciliationOwner.reconciler = scan
		}
		return graph, err
	}
	config, err := runtime.foundation.RecoveryConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartupWithConfig(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	return runtime, manager, scan
}

func requireRecoveryAdmission(t *testing.T, manager *managedRecoveryRuntime, want bool) {
	t.Helper()
	_, release, ok := manager.publication.acquireAdmission()
	if ok {
		release()
	}
	if ok != want {
		t.Fatalf("Recovery admission=%t, want %t", ok, want)
	}
}

func TestRecoveryProductionGraphLatchesInitialTargetReconciliation(t *testing.T) {
	for _, initialOffline := range []bool{false, true} {
		t.Run(map[bool]string{false: "offline after opening", true: "offline before opening"}[initialOffline], func(t *testing.T) {
			runtime, manager, scan := productionRecoveryLatchFixture(t, initialOffline)
			graph := manager.publication.current()
			requireRecoveryAdmission(t, manager, !initialOffline)
			if !initialOffline {
				scan.err = recovery.ErrRecoveryReconciliationUnavailable
				if !graph.reconciliationOwner.runPass(context.Background()) {
					t.Fatal("offline pass stopped")
				}
				if graph.currentReconciliationState() != recovery.RecoveryReconciliationBlocked {
					t.Fatal("offline status was not recorded")
				}
				requireRecoveryAdmission(t, manager, true)
				runtime.processingManager.bundledScanner.Store(false)
				requireRecoveryAdmission(t, manager, false)
				runtime.processingManager.bundledScanner.Store(true)
				requireRecoveryAdmission(t, manager, true)
			} else {
				scan.err = nil
				if !graph.reconciliationOwner.runPass(context.Background()) {
					t.Fatal("healthy pass stopped")
				}
				requireRecoveryAdmission(t, manager, true)
			}
		})
	}
}

func TestRecoveryCurrentMutationScannerLossRetainsMaintenance(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(map[bool]string{false: "successful mutation", true: "failed mutation and rollback"}[rollback], func(t *testing.T) {
			runtime, manager, _ := productionRecoveryLatchFixture(t, false)
			requireRecoveryAdmission(t, manager, true)
			injected := errors.New("target mutation failed")
			restored := false
			err := manager.TransitionCurrentWithRestore(context.Background(), func() error {
				if manager.publication.current() != nil {
					t.Fatal("previous graph still published during mutation")
				}
				runtime.processingManager.bundledScanner.Store(false)
				if rollback {
					return injected
				}
				return nil
			}, func() error { restored = true; return nil })
			if rollback {
				if !errors.Is(err, injected) || !restored {
					t.Fatalf("rollback error=%v restored=%t", err, restored)
				}
			} else if err != nil {
				t.Fatalf("target mutation: %v", err)
			}
			graph, release, ok := manager.publication.acquire()
			if !ok || graph.cleanup == nil || graph.workerCoordinator == nil || manager.downgradeFenced {
				if ok {
					release()
				}
				t.Fatal("scanner loss removed or fenced Recovery maintenance")
			}
			release()
			requireRecoveryAdmission(t, manager, false)
			runtime.processingManager.bundledScanner.Store(true)
			requireRecoveryAdmission(t, manager, false)
			if !graph.reconciliationOwner.runPass(context.Background()) {
				t.Fatal("fresh reconciliation stopped")
			}
			requireRecoveryAdmission(t, manager, true)
		})
	}
}
