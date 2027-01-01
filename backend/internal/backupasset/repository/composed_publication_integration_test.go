package repository

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/scheduler"

	"gorm.io/gorm"
)

func TestComposedTaskPublishesSeparateHistoricalTrees(t *testing.T) {
	t.Run("v1", func(t *testing.T) { testComposedHistoricalTrees(t, 1) })
	t.Run("v2", func(t *testing.T) { testComposedHistoricalTrees(t, 2) })
}

func testComposedHistoricalTrees(t *testing.T, version int) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	db, setup, configured, first := composedSetupFixture(t)
	prepareComposedPublicationTables(t, db)
	second := filepath.Join(filepath.Dir(first), "other", filepath.Base(first))
	if err := os.MkdirAll(second, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(dir, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "content.txt"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(first, "first")
	write(second, "second")
	cfg := backupsource.Config{Version: version, Sources: []backupsource.Source{
		{ID: "first", Kind: backupsource.KindFiles, Path: first, Output: "alpha"},
		{ID: "second", Kind: backupsource.KindFiles, Path: second, Output: "beta"},
	}}
	if version == 2 {
		if err := db.AutoMigrate(&task.RecoveryFollowup{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`CREATE TABLE IF NOT EXISTS task_backup_source_nodes (task_id INTEGER NOT NULL, node_id INTEGER NOT NULL, PRIMARY KEY(task_id,node_id))`).Error; err != nil {
			t.Fatal(err)
		}
		other := model.Node{Name: "additional source", BackupDir: "second-source"}
		if err := db.Create(&other).Error; err != nil {
			t.Fatal(err)
		}
		cfg.Sources[0].NodeID, cfg.Sources[1].NodeID = configured.NodeID, other.ID
		for _, src := range cfg.Sources {
			if err := db.Exec("INSERT INTO task_backup_source_nodes(task_id,node_id) VALUES (?,?)", configured.ID, src.NodeID).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	sources, err := backupsource.Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&configured).Update("backup_sources_json", sources).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&configured, configured.ID).Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := setup.ActivateComposedBackup(ctx, configured.ID, composedRevision(configured), RequestContext{}); err != nil {
		t.Fatal(err)
	}
	manager, publisher := composedPublicationManager(t, db, setup, nil)
	if err := manager.Resume(configured.ID); err != nil {
		t.Fatal(err)
	}
	run := func() string {
		t.Helper()
		runID, err := manager.TriggerManualBackup(ctx, configured.ID, 1, "admin")
		if err != nil {
			t.Fatal(err)
		}
		poll := time.NewTicker(15 * time.Millisecond)
		defer poll.Stop()
		for {
			var recorded model.TaskRun
			if err := db.First(&recorded, runID).Error; err != nil {
				t.Fatal(err)
			}
			if recorded.FinishedAt != nil {
				if recorded.Status != model.TaskRunStatusSuccess {
					t.Fatalf("run did not complete: %s %s", recorded.Status, recorded.LastError)
				}
				break
			}
			select {
			case <-ctx.Done():
				t.Fatalf("run %d stalled in %s (%s): %v", runID, recorded.Status, recorded.LastError, ctx.Err())
			case <-poll.C:
			}
		}
		// A terminal TaskRun can be visible before its worker releases the run slot.
		if err := manager.Shutdown(ctx); err != nil {
			t.Fatalf("drain backup run %d: %v", runID, err)
		}
		var point model.RecoveryPoint
		if err := db.Where("producing_task_run_id = ?", runID).First(&point).Error; err != nil {
			t.Fatal(err)
		}
		outcome, err := publisher.ProcessPoint(ctx, point.ID)
		if err != nil || outcome.State != backupasset.RecoveryPointCommitted || !point.ComposedSource {
			t.Fatalf("point did not commit as composed: %+v, %v", outcome, err)
		}
		if err := db.First(&point, "id = ?", point.ID).Error; err != nil {
			t.Fatal(err)
		}
		locator, err := decodeManagedRsyncPointLocator(point.EncryptedProviderLocator)
		if err != nil {
			t.Fatal(err)
		}
		attempt, err := provider.DecodeRsyncTreeAttemptV1(locator.TaggedAttempt)
		if err != nil || attempt.RootIdentityScheme != provider.RsyncRootIdentityDurableV1 {
			t.Fatalf("persisted composed attempt scheme = %q, error = %v", attempt.RootIdentityScheme, err)
		}
		runtime, err := loadExactManagedRsyncPublicationRuntime(ctx, db, configured.ID)
		if err != nil || runtime.binding.validateForAttempt(attempt) != nil {
			t.Fatalf("persisted attempt does not match binding: %v", err)
		}
		mismatched := attempt
		mismatched.RootIdentityScheme = ""
		if err := runtime.binding.validateForAttempt(mismatched); err == nil {
			t.Fatal("binding accepted a mismatched root identity scheme")
		}
		marker, err := os.ReadFile(filepath.Join(configured.RsyncTarget, "points", point.ID, "attempt.json"))
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			Attempt provider.RsyncTreeAttemptV1 `json:"attempt"`
		}
		if err := json.Unmarshal(marker, &wire); err != nil || wire.Attempt != attempt {
			t.Fatalf("attempt marker differs from persisted attempt: %v", err)
		}
		return filepath.Join(configured.RsyncTarget, "points", point.ID, "tree")
	}
	older := run()
	if err := os.Remove(filepath.Join(first, "content.txt")); err != nil {
		t.Fatal(err)
	}
	manager, publisher = composedPublicationManager(t, db, setup, nil)
	newer := run()
	verifyContents := func(tree, relative, expected string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(tree, relative))
		if err != nil || string(got) != expected {
			t.Fatalf("%s: got %q, want %q (%v)", relative, got, expected, err)
		}
	}
	verifyContents(older, "alpha/content.txt", "first")
	verifyContents(older, "beta/content.txt", "second")
	verifyContents(newer, "beta/content.txt", "second")
	if _, err := os.Stat(filepath.Join(newer, "alpha", "content.txt")); !os.IsNotExist(err) {
		t.Fatalf("new point retained a removed file: %v", err)
	}
	payload, err := os.ReadFile(filepath.Join(older, backupsource.InventoryPath))
	var inventory backupsource.Inventory
	if err != nil || json.Unmarshal(payload, &inventory) != nil || inventory.Version != version || len(inventory.Sources) != 2 {
		t.Fatalf("point lacks its verified source layout: %v", err)
	}
	if version == 2 {
		for _, item := range inventory.Sources {
			if item.StartedAt == nil || item.CapturedAt.Before(*item.StartedAt) || len(item.Fidelity) != 2 {
				t.Fatal("missing source window or file metadata")
			}
		}
		checkPublishedSourceOwnership(t, db, setup, configured.ID, cfg.Sources[0].NodeID, cfg.Sources[1].NodeID)
	}
}

func prepareComposedPublicationTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.Policy{}, &model.TaskRunEffect{}, &model.BackupCompletion{}, &model.TaskLog{}, &model.TaskTrafficSample{}, &model.CredentialAuditEvent{}, &model.Alert{}, &model.Integration{}, &model.AppCredential{}); err != nil {
		t.Fatal(err)
	}
}

func composedPublicationManager(t *testing.T, db *gorm.DB, setup *Service, cron *scheduler.CronScheduler) (*task.Manager, *PublicationService) {
	t.Helper()
	strategy, err := provider.NewLocalRsyncTreePublicationStrategy(time.Now)
	if err != nil {
		t.Fatal(err)
	}
	// Shared-cache SQLite returns table-lock errors when fixture publication
	// races the run's asynchronous log flush. Queue these independent writes.
	if db.Name() == "sqlite" {
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		sqlDB.SetMaxOpenConns(1)
	}
	return composedManagerWithStrategy(t, db, setup, cron, strategy)
}

func composedManagerWithStrategy(t *testing.T, db *gorm.DB, setup *Service, cron *scheduler.CronScheduler, strategy provider.PublicationStrategy) (*task.Manager, *PublicationService) {
	t.Helper()
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRsync, provider.Registration{
		Prober: &scriptedProber{}, PublicationStrategy: strategy,
	}); err != nil {
		t.Fatal(err)
	}
	lease, err := backupasset.NewLeaseService(db, time.Now, backupasset.LeaseConfig{Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	history, err := NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	publisher, err := NewPublicationService(PublicationDependencies{
		DB: db, Foundation: backupasset.NewFoundationService(completeRepositoryFoundationSettings(true)), Registry: registry,
		Keyring: setup.keyring, Lease: lease, History: history, Admission: &publicationAdmission{mode: publication.AdmissionManaged, generation: 1},
		Audit: &auditSpy{}, Metrics: publication.NoopMetrics{}, Now: time.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	manager := task.NewManager(db, executor.NewFactoryWithPublicationStrategies("rsync", nil, strategy), nil, cron, nil, nil, 2, 2)
	manager.SetPublicationCoordinator(publisher)
	t.Cleanup(func() {
		shutdownCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := manager.Shutdown(shutdownCtx); err != nil {
			t.Error(err)
		}
	})
	return manager, publisher
}
