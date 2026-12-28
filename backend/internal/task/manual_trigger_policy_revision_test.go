package task

import (
	"context"
	"errors"
	"testing"

	"xirang/backend/internal/model"
)

func TestProtectedManualTriggerPolicyRevisionReservation(t *testing.T) {
	for _, mode := range []string{"matching", "hook changed", "policy disabled", "missing policy revision", "stale policy revision"} {
		t.Run(mode, func(t *testing.T) {
			db := openManagerTestDB(t)
			taskEntity := seedTaskForManagerTest(t, db)
			policy := model.Policy{Name: "policy revision", Enabled: true}
			if err := db.Create(&policy).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&taskEntity).Update("policy_id", policy.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.First(&policy, policy.ID).Error; err != nil {
				t.Fatal(err)
			}
			taskRevision, policyRevision := TaskRevision(taskEntity), PolicyRevision(policy)
			if mode == "missing policy revision" {
				policyRevision = ""
			}
			if mode == "stale policy revision" {
				policyRevision = "1"
			}
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			manager.beforeTaskRunReservation = func() {
				switch mode {
				case "hook changed":
					if err := db.Model(&policy).Update("pre_hook", "echo changed").Error; err != nil {
						t.Fatal(err)
					}
				case "policy disabled":
					if err := db.Model(&policy).Update("enabled", false).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			for range cap(manager.semaphore) {
				manager.semaphore <- struct{}{}
			}
			defer func() {
				for range cap(manager.semaphore) {
					<-manager.semaphore
				}
			}()
			id, err := manager.TriggerManualAtRevision(context.Background(), taskEntity.ID, taskRevision, policyRevision)
			var runs []model.TaskRun
			if queryErr := db.Where("task_id = ?", taskEntity.ID).Find(&runs).Error; queryErr != nil {
				t.Fatal(queryErr)
			}
			if mode == "matching" {
				if err != nil || id == 0 || len(runs) != 1 || runs[0].ManualBackupOnly {
					t.Fatalf("id=%d err=%v runs=%+v", id, err, runs)
				}
			} else {
				if !errors.Is(err, ErrTaskRevisionConflict) || id != 0 || len(runs) != 0 {
					t.Fatalf("id=%d err=%v runs=%+v", id, err, runs)
				}
				var current model.Task
				if err := db.First(&current, taskEntity.ID).Error; err != nil {
					t.Fatal(err)
				}
				if TaskRevision(current) != taskRevision {
					t.Fatalf("task revision changed during policy-only edit")
				}
			}
		})
	}
}
