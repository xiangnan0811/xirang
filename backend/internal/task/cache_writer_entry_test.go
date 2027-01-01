package task

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

// ExerciseTaskCacheWriter is only linked into the external consumer test.
// The observer uses the real HTTP and WS entry points on this same database.
func ExerciseTaskCacheWriter(t *testing.T, dsn, trigger string, observe func(*gorm.DB, model.Task, uint, string)) {
	var db *gorm.DB
	if dsn == "" {
		db = openManagerTestDB(t)
	} else {
		db = openTaskRetentionPostgresDB(t, dsn)
	}
	db = db.Session(&gorm.Session{NowFunc: func() time.Time { return time.Now().UTC() }})
	if err := db.AutoMigrate(&model.User{}, &model.NodeOwner{}, &model.TaskBackupSourceNode{}, &model.AutomationRule{}, &model.AutomationRuleLog{}, &model.AlertDelivery{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE backup_asset_auto_links(task_id BIGINT PRIMARY KEY, actor_id BIGINT NOT NULL, target_identity TEXT NOT NULL DEFAULT '')`).Error; err != nil {
		t.Fatal(err)
	}
	api, entity, other, _ := composedUpdateFixture(t, db)
	ctx := context.Background()
	for i := uint(1); i <= 2; i++ {
		if err := db.Create(&model.User{ID: i, Username: fmt.Sprintf("cache-%d", i), Role: "operator", PasswordHash: "fixture"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.NodeOwner{UserID: i, NodeID: entity.NodeID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.NodeOwner{UserID: 2, NodeID: other.ID}).Error; err != nil {
		t.Fatal(err)
	}
	load := func() model.Task {
		t.Helper()
		var current model.Task
		if err := db.Preload("Node").First(&current, entity.ID).Error; err != nil {
			t.Fatal(err)
		}
		return current
	}
	change := func(path string, shared bool) {
		t.Helper()
		cfg := backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "app", NodeID: entity.NodeID, Kind: "files", Path: path, Output: "app"}}}
		if shared {
			cfg.Sources = append(cfg.Sources, backupsource.Source{ID: "db", NodeID: other.ID, Kind: "files", Path: "/srv/db", Output: "db"})
		}
		raw, err := backupsource.Encode(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := api.UpdateTask(ctx, entity.ID, UpdateTaskInput{ExpectedRevision: TaskRevision(load()), BackupSourcesJSON: &raw}); err != nil {
			t.Fatal(err)
		}
	}
	change("/srv/one", true)
	if err := db.Model(&entity).Update("enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	exec := &countingRetryRejectionExecutor{}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	manual := func() model.TaskRun {
		t.Helper()
		r, err := m.reserveTaskRun(ctx, entity.NodeID, model.TaskRun{TaskID: entity.ID, TriggerType: "manual", Status: "pending", ExecutionOwnerID: m.executionOwnerID, ChainRunID: generateChainRunID()})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	old := manual()
	started := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	current := load()
	if err := m.enterTaskExecutionForReason(ctx, old.ID, entity.NodeID, started, &current, "manual"); err != nil {
		t.Fatal(err)
	}
	status := StatusFailed
	updates := map[string]any{"last_error": "private previous outcome", "retry_count": 4, "verify_status": "failed"}
	if trigger == "retry" {
		status = StatusRetrying
		deadline := time.Now().UTC().Add(time.Hour)
		updates["next_run_at"] = &deadline
	}
	if err := m.terminalizeTaskRun(ctx, entity.ID, old.ID, []string{"running"}, &status, updates, StatusFailed, map[string]any{"last_error": "private previous outcome"}); err != nil {
		t.Fatal(err)
	}
	change("/srv/two", false)
	if trigger == "manual" {
		// A transaction rollback must restore both the task and its provenance.
		original := load()
		rollback := errors.New("forced transaction rollback")
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := updateCacheWriter(tx, original, 0, map[string]any{"status": "failed", "last_error": "replaced"}); err != nil {
				return err
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatal(err)
		}
		comp := manual()
		next := load()
		if err := m.enterTaskExecutionForReason(ctx, comp.ID, entity.NodeID, time.Now().UTC(), &next, "manual"); err != nil {
			t.Fatal(err)
		}
		if err := m.cancelTaskExecutionBeforeExecutor(comp.ID, entity.ID, entity.NodeID, &original, "cancel"); err != nil {
			t.Fatal(err)
		}
		observe(db, load(), other.ID, "compensated")
		if err := db.Model(&comp).UpdateColumn("created_at", started.Add(-72*time.Hour)).Error; err != nil {
			t.Fatal(err)
		}
		if n, err := m.cleanupExpiredTaskRunBatch(started.Add(-24 * time.Hour)); err != nil || n != 1 {
			t.Fatalf("purge compensation=%d %v", n, err)
		}
	}
	var rejected model.TaskRun
	switch trigger {
	case "manual":
		rejected = manual()
	case "auto":
		err := db.Transaction(func(tx *gorm.DB) error {
			id, err := m.ReserveAutomationRunTx(ctx, tx, entity.ID)
			if err != nil {
				return err
			}
			return tx.First(&rejected, id).Error
		})
		if err != nil {
			t.Fatal(err)
		}
	case "retry":
		// Deliver the actual retry effect after the source edit. Retain local
		// ownership until the second edit so the queued run cannot start early.
		_, gate, claimed := m.claimPendingRunOwnership(entity.ID)
		if !claimed {
			t.Fatal("could not hold execution gate")
		}
		if err := db.Model(&model.TaskRunEffect{}).Where("task_run_id = ? AND effect_type = ?", old.ID, model.TaskRunEffectTypeRetry).Update("next_attempt_at", started).Error; err != nil {
			t.Fatal(err)
		}
		err := m.drainTaskRunEffects(ctx, old.ID)
		m.releasePendingRunAdmission(gate)
		m.pendingRuns.CompareAndDelete(entity.ID, gate)
		gate.cancel()
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Where("task_id = ? AND trigger_type = ? AND status = ?", entity.ID, "retry", "pending").First(&rejected).Error; err != nil {
			t.Fatal(err)
		}
	}
	change("/srv/three", false)
	m.runTask(entity.ID, rejected.ID, trigger, rejected.ChainRunID)
	if err := db.First(&rejected, rejected.ID).Error; err != nil || rejected.Status != "failed" || rejected.StartedAt != nil || rejected.LastError != "任务执行入口拒绝" || atomic.LoadInt32(&exec.calls) != 0 {
		t.Fatalf("entry rejection not reached: status=%s error=%q err=%v", rejected.Status, rejected.LastError, err)
	}
	check := func(stage string) {
		t.Helper()
		raw := load()
		if raw.LastRunAt == nil || !raw.LastRunAt.Equal(started) {
			t.Fatalf("%s changed earlier start time", stage)
		}
		if trigger == "retry" {
			if raw.LastError != rejected.LastError {
				t.Fatalf("retry did not write cache: %q", raw.LastError)
			}
		} else if raw.LastError != "private previous outcome" || raw.RetryCount != 4 {
			t.Fatal("ordinary rejection changed cache")
		}
		observe(db, raw, other.ID, stage)
	}
	check("both retained")
	for i, id := range []uint{old.ID, rejected.ID} {
		if err := db.Model(&model.TaskRun{}).Where("id=?", id).UpdateColumn("created_at", started.Add(-72*time.Hour)).Error; err != nil {
			t.Fatal(err)
		}
		if n, err := m.cleanupExpiredTaskRunBatch(started.Add(-24 * time.Hour)); err != nil || n != 1 {
			t.Fatalf("purge %d deleted=%d err=%v", i, n, err)
		}
		check([]string{"old pruned", "both pruned"}[i])
	}
}
