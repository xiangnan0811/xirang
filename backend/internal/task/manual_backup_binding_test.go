package task

import (
	"context"
	"errors"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestManualBackupWorkerRejectsChangedOrMissingBinding(t *testing.T) {
	for _, change := range []string{"missing", "executor", "source", "hook", "dependency"} {
		t.Run(change, func(t *testing.T) {
			db := openManagerTestDB(t)
			taskEntity := seedTaskForManagerTest(t, db)
			policy := model.Policy{Name: "binding-policy", Enabled: true}
			if err := db.Create(&policy).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&taskEntity).Update("policy_id", policy.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Preload("Node").Preload("Policy").First(&taskEntity, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			fingerprint := model.TaskRunBackupConfigFingerprint(taskEntity)
			if change == "missing" {
				fingerprint = ""
			}
			run := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: "pending", ManualBackupOnly: true, BackupConfigFingerprint: fingerprint}
			if err := db.Create(&run).Error; err != nil {
				t.Fatal(err)
			}
			switch change {
			case "executor":
				if err := db.Model(&taskEntity).Update("executor_type", "command").Error; err != nil {
					t.Fatal(err)
				}
			case "source":
				if err := db.Model(&taskEntity).Update("rsync_source", "/changed").Error; err != nil {
					t.Fatal(err)
				}
			case "hook":
				if err := db.Model(&policy).Update("post_hook", "id").Error; err != nil {
					t.Fatal(err)
				}
			case "dependency":
				upstream := model.Task{Name: "upstream", NodeID: taskEntity.NodeID, ExecutorType: "command", Command: "id", Status: "pending"}
				if err := db.Create(&upstream).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Model(&taskEntity).Update("depends_on_task_id", upstream.ID).Error; err != nil {
					t.Fatal(err)
				}
			}
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			err := manager.enterTaskExecutionForReason(context.Background(), run.ID, taskEntity.NodeID, time.Now().UTC(), &taskEntity, "manual")
			if !errors.Is(err, errTaskRunBackupBindingMismatch) {
				t.Fatalf("binding error=%v", err)
			}
			if err := db.First(&run, run.ID).Error; err != nil {
				t.Fatal(err)
			}
			if run.Status != model.TaskRunStatusPending {
				t.Fatalf("execution entered: %+v", run)
			}
		})
	}
}

func TestManualBackupRecoveredRetryEffectRetainsRestriction(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	due := time.Now().UTC().Add(-time.Minute)
	if err := db.Model(&taskEntity).Updates(map[string]interface{}{"status": "retrying", "next_run_at": due}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&taskEntity, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	fingerprint := model.TaskRunBackupConfigFingerprint(taskEntity)
	source := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: "failed", ManualBackupOnly: true, BackupConfigFingerprint: fingerprint}
	if err := db.Create(&source).Error; err != nil {
		t.Fatal(err)
	}
	manager := bareEffectManager(db, "owner")
	if err := manager.reconstructMissingRetryEffect(context.Background(), taskEntity.ID); err != nil {
		t.Fatal(err)
	}
	var effect model.TaskRunEffect
	if err := db.Where("task_run_id = ? AND effect_type = ?", source.ID, model.TaskRunEffectTypeRetry).First(&effect).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&effect).Updates(map[string]interface{}{"status": model.TaskRunEffectStatusRunning, "claimed_by": "owner"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := manager.executeRetryTaskRunEffect(context.Background(), effect); err != nil {
		t.Fatal(err)
	}
	var retry model.TaskRun
	if err := db.Where("task_id = ? AND trigger_type = ?", taskEntity.ID, "retry").First(&retry).Error; err != nil {
		t.Fatal(err)
	}
	if !retry.ManualBackupOnly || retry.BackupConfigFingerprint != fingerprint {
		t.Fatalf("recovered retry=%+v", retry)
	}
}
