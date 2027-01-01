package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

func TestPauseNodeAdmissionSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:" + t.TempDir() + "/scope.db?_busy_timeout=5000&_txlock=immediate&_loc=UTC"))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	exercisePauseNodeAdmission(t, db)
}

func TestPauseNodeAdmissionPostgres(t *testing.T) {
	exercisePauseNodeAdmission(t, guidedHistoryTestDB(t, "postgres"))
}

func exercisePauseNodeAdmission(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.SSHKey{}, &model.Node{}, &model.Policy{}, &model.PolicyNode{}, &model.Task{}, &model.TaskRun{}, &model.TaskRunSourceNode{}, &model.TaskCacheSourceNode{}, &model.RestoreDrillEvidence{}, &model.BackupAssetRecoveryNodeLease{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	coordinator, err := NewNodeWriteCoordinator(db)
	if err != nil {
		t.Fatal(err)
	}
	manager := task.NewManager(db, nodeWriteManagerExecutorFactory{executor: &nodeWriteManagerExecutor{}}, nil, nil, nil, nil, 8, 90)
	manager.SetNodeWriteAdmission(coordinator)
	secondary, _ := seedNodeWriteCoordinatorTask(t, db, "pause-source")
	primary, entity := seedNodeWriteCoordinatorTask(t, db, "pause-main")
	readOnly, _ := seedNodeWriteCoordinatorTask(t, db, "db-read")
	unrelated, _ := seedNodeWriteCoordinatorTask(t, db, "other")
	configure := func(node uint) {
		t.Helper()
		cfg, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: []backupsource.Source{
			{ID: "db", Kind: "sqlite", NodeID: readOnly.ID, Path: "/data/db", Output: "db"},
			{ID: "files", Kind: "files", NodeID: node, Path: "/srv/app", Output: "app", PauseWriters: true, PauseTargets: []string{strings.Repeat("c", 64)}},
			{ID: "other", Kind: "files", NodeID: node, Path: "/srv/config", Output: "config"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&entity).Updates(map[string]any{"executor_type": "composed", "backup_sources_json": cfg, "rsync_target": "/tmp/pause-source-backup"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	configure(secondary.ID)
	reserve := func() (uint, error) {
		var runID uint
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var err error
			runID, err = manager.ReserveAutomationRunTx(ctx, tx, entity.ID)
			return err
		})
		return runID, err
	}
	claim := func(nodeID uint) error { return claimNodeWriteRecovery(ctx, db, coordinator, nodeID) }
	release := func(nodeID uint) {
		t.Helper()
		if err := db.Where("node_id = ?", nodeID).Delete(&model.BackupAssetRecoveryNodeLease{}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := claim(secondary.ID); err != nil {
		t.Fatal(err)
	}
	if id, err := reserve(); !errors.Is(err, task.ErrNodeWriteConflict) || id != 0 {
		t.Fatalf("lease first: run=%d err=%v", id, err)
	}
	release(secondary.ID)
	if err := claim(readOnly.ID); err != nil {
		t.Fatal(err)
	}
	id, err := reserve()
	if err != nil {
		t.Fatal(err)
	}
	var rows []model.TaskRunSourceNode
	if err := db.Where("run_id = ?", id).Order("node_id").Find(&rows).Error; err != nil || len(rows) != 3 || rows[0].NodeID != secondary.ID || !rows[0].PauseWriters || rows[1].NodeID != primary.ID || rows[2].PauseWriters {
		t.Fatalf("wrong reservation: %+v, %v", rows, err)
	}
	if err := claim(secondary.ID); !errors.Is(err, task.ErrNodeWriteConflict) {
		t.Fatalf("pending task first: %v", err)
	}
	// Simulate a lease acquired out of band after enqueue, before the start CAS.
	if err := db.Create(nodeWriteTestLease(secondary.ID)).Error; err != nil {
		t.Fatal(err)
	}
	start := func() error {
		return db.Transaction(func(tx *gorm.DB) error {
			return coordinator.EnterTaskExecutionTx(ctx, tx, id, primary.ID, time.Now().UTC())
		})
	}
	if err := start(); !errors.Is(err, task.ErrNodeWriteConflict) {
		t.Fatalf("start ignored newly acquired lease: %v", err)
	}
	release(secondary.ID)
	if err := start(); err != nil {
		t.Fatal(err)
	}
	configure(unrelated.ID)
	if err := claim(secondary.ID); !errors.Is(err, task.ErrNodeWriteConflict) {
		t.Fatalf("live task edit erased running scope: %v", err)
	}
	if err := claim(unrelated.ID); err != nil {
		t.Fatalf("unrelated target blocked: %v", err)
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", id).Update("status", model.TaskRunStatusSuccess).Error; err != nil {
		t.Fatal(err)
	}
	configure(secondary.ID)
	gate := make(chan struct{})
	results := make(chan error, 2)
	go func() { <-gate; _, err := reserve(); results <- err }()
	go func() { <-gate; results <- claim(secondary.ID) }()
	close(gate)
	one, two := <-results, <-results
	if one != nil {
		one, two = two, one
	}
	if one != nil || !errors.Is(two, task.ErrNodeWriteConflict) {
		t.Fatalf("expected exactly one durable winner: %v %v", one, two)
	}
	var active int64
	if err := db.Raw(`SELECT (SELECT count(*) FROM task_runs WHERE task_id = ? AND status IN ?) + (SELECT count(*) FROM backup_asset_recovery_node_leases WHERE node_id = ? AND state='active')`, entity.ID, model.TaskRunActiveStatuses(), secondary.ID).Scan(&active).Error; err != nil || active != 1 {
		t.Fatalf("durable winner count %d: %v", active, err)
	}
}
