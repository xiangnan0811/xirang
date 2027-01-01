package task

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

func TestPauseTargetSelectionRequiredOnSave(t *testing.T) {
	db := openManagerTestDB(t)
	api, legacy, _, _ := composedUpdateFixture(t, db)
	raw, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "app", Kind: backupsource.KindFiles, NodeID: legacy.NodeID, Path: "/srv/app", Output: "app", PauseWriters: true}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := api.CreateTask(ctx, CreateTaskInput{Name: "pause", NodeID: legacy.NodeID, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: raw, RsyncTarget: "/backup/pause"}); !IsTaskValidationError(err) {
		t.Fatalf("create without confirmation: %v", err)
	}
	if _, err := api.UpdateTask(ctx, legacy.ID, UpdateTaskInput{ExpectedRevision: TaskRevision(legacy), BackupSourcesJSON: &raw}); !IsTaskValidationError(err) {
		t.Fatalf("update without confirmation: %v", err)
	}
	got, err := api.taskRepo.FindByID(ctx, legacy.ID)
	if err != nil || got.BackupSourcesJSON != legacy.BackupSourcesJSON || TaskRevision(*got) != TaskRevision(legacy) {
		t.Fatalf("unconfirmed update changed persisted sources: %v", err)
	}
}

func TestMultiSourceNodesTaskCreateUpdateAndRollback(t *testing.T) {
	db := openManagerTestDB(t)
	api, legacy, other, legacySource := composedUpdateFixture(t, db)
	if err := db.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE task_backup_source_nodes (task_id INTEGER NOT NULL REFERENCES tasks(id), node_id INTEGER NOT NULL REFERENCES nodes(id), PRIMARY KEY(task_id, node_id))`).Error; err != nil {
		t.Fatal(err)
	}
	encode := func(nodeID uint) string {
		t.Helper()
		raw, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: []backupsource.Source{
			{ID: "first", Kind: backupsource.KindFiles, NodeID: legacy.NodeID, Path: "/srv/first", Output: "first"},
			{ID: "second", Kind: backupsource.KindFiles, NodeID: nodeID, Path: "/srv/second", Output: "second"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	ctx := context.Background()
	sources := encode(other.ID)
	created, err := api.CreateTask(ctx, CreateTaskInput{Name: "multi", NodeID: legacy.NodeID, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: sources, RsyncTarget: "/backup/multi"})
	if err != nil {
		t.Fatal(err)
	}
	if created.Enabled {
		t.Fatal("composed task was created enabled")
	}
	checkRefs := func(id uint, count int64) {
		t.Helper()
		var got int64
		if err := db.Table("task_backup_source_nodes").Where("task_id = ?", id).Count(&got).Error; err != nil || got != count {
			t.Fatalf("task %d refs=%d, want %d, err=%v", id, got, count, err)
		}
	}
	checkRefs(created.ID, 2)
	updated, err := api.UpdateTask(ctx, legacy.ID, UpdateTaskInput{ExpectedRevision: TaskRevision(legacy), BackupSourcesJSON: &sources})
	if err != nil {
		t.Fatal(err)
	}
	checkRefs(updated.ID, 2)
	invalid := encode(999999)
	if _, err := api.UpdateTask(ctx, updated.ID, UpdateTaskInput{ExpectedRevision: TaskRevision(updated), BackupSourcesJSON: &invalid}); err == nil {
		t.Fatal("accepted nonexistent source node")
	}
	checkRefs(updated.ID, 2)
	persisted, err := api.taskRepo.FindByID(ctx, updated.ID)
	if err != nil || persisted.BackupSourcesJSON != sources || TaskRevision(*persisted) != TaskRevision(updated) {
		t.Fatalf("failed update changed task: %+v, %v", persisted, err)
	}
	updated, err = api.UpdateTask(ctx, updated.ID, UpdateTaskInput{ExpectedRevision: TaskRevision(updated), BackupSourcesJSON: &legacySource})
	if err != nil {
		t.Fatal(err)
	}
	checkRefs(updated.ID, 0)
}

func TestMultiSourceNodesScheduleControlsRejectPartialOwner(t *testing.T) {
	db := openManagerTestDB(t)
	_, entity, other, _ := composedUpdateFixture(t, db)
	if err := db.Exec(`CREATE TABLE node_owners (node_id INTEGER NOT NULL, user_id INTEGER NOT NULL, PRIMARY KEY(node_id,user_id))`).Error; err != nil {
		t.Fatal(err)
	}
	raw, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "files", Kind: backupsource.KindFiles, NodeID: other.ID, Path: "/srv/data", Output: "data"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&entity).Updates(map[string]any{"backup_sources_json": raw, "cron_spec": "0 * * * *"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO node_owners(node_id,user_id) VALUES (?,?)`, entity.NodeID, 7).Error; err != nil {
		t.Fatal(err)
	}
	manager := &Manager{db: db, chainRunner: NewChainRunner()}
	archive := NewArchiveService(ArchiveDependencies{DB: db})
	ctx := WithArchiveActor(context.Background(), backupasset.AuditActor{Role: "operator", UserID: 7})
	for _, action := range []func() error{
		func() error { return manager.CancelForActor(entity.ID, 7) },
		func() error { _, err := archive.Archive(ctx, entity.ID); return err },
		func() error { return manager.PauseForActor(entity.ID, false, 7) },
		func() error { return manager.SetSkipNextForActor(entity.ID, 7) },
		func() error { return manager.ResumeForActor(entity.ID, 7) },
	} {
		if err := action(); !errors.Is(err, ErrManualBackupForbidden) {
			t.Fatalf("partial owner action = %v", err)
		}
	}
	run, cancel := context.WithCancel(context.Background())
	defer cancel()
	manager.chainRunner.Store(entity.ID, cancel)
	if err := manager.CancelForActor(entity.ID, 7); !errors.Is(err, ErrManualBackupForbidden) || run.Err() != nil {
		t.Fatalf("partial owner reached live runner: %v, %v", err, run.Err())
	}
}

func TestMultiSourceNodesAdmissionChecksAllOwners(t *testing.T) {
	db := openManagerTestDB(t)
	if err := db.Exec(`CREATE TABLE node_owners (node_id INTEGER NOT NULL, user_id INTEGER NOT NULL, PRIMARY KEY(node_id,user_id))`).Error; err != nil {
		t.Fatal(err)
	}
	raw, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "files", Kind: backupsource.KindFiles, NodeID: 2, Path: "/srv/data", Output: "data"}}})
	if err != nil {
		t.Fatal(err)
	}
	taskEntity := model.Task{NodeID: 1, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: raw}
	admission := manualBackupAdmission{userID: 7, role: "operator", protected: true}
	if err := db.Exec(`INSERT INTO node_owners(node_id,user_id) VALUES (1,7)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return authorizeManualBackupTx(tx, taskEntity, admission) }); !errors.Is(err, ErrManualBackupForbidden) {
		t.Fatalf("partial owner admitted: %v", err)
	}
	if err := db.Exec(`INSERT INTO node_owners(node_id,user_id) VALUES (2,7)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return authorizeManualBackupTx(tx, taskEntity, admission) }); err != nil {
		t.Fatalf("complete owner denied: %v", err)
	}
	if err := db.Exec(`DELETE FROM node_owners WHERE node_id = 2 AND user_id = 7`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return authorizeManualBackupTx(tx, taskEntity, admission) }); !errors.Is(err, ErrManualBackupForbidden) {
		t.Fatalf("revoked owner admitted: %v", err)
	}
}
