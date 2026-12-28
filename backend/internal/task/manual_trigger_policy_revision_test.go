package task

import (
	"context"
	"errors"
	"testing"

	"xirang/backend/internal/model"
	gormrepo "xirang/backend/internal/repository/gorm"
)

func TestBatchTriggerRevisionReservation(t *testing.T) {
	for _, mode := range []string{"matching", "policy changed", "task changed", "missing policy revision"} {
		t.Run(mode, func(t *testing.T) {
			db := openManagerTestDB(t)
			first := seedTaskForManagerTest(t, db)
			policy := model.Policy{Name: "batch policy", Enabled: true}
			if err := db.Create(&policy).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&first).Update("policy_id", policy.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.First(&first, first.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.First(&policy, policy.ID).Error; err != nil {
				t.Fatal(err)
			}
			revision := BatchTriggerRevision{ExpectedRevision: TaskRevision(first), ExpectedPolicyRevision: PolicyRevision(policy)}
			if mode == "missing policy revision" {
				revision.ExpectedPolicyRevision = ""
			}
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			manager.beforeTaskRunReservation = func() {
				switch mode {
				case "policy changed":
					if err := db.Model(&policy).Update("pre_hook", "echo changed").Error; err != nil {
						t.Fatal(err)
					}
				case "task changed":
					if err := db.Model(&first).Update("name", "changed").Error; err != nil {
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
			service := NewTaskApiService(gormrepo.NewTaskRepository(db), gormrepo.NewNodeRepository(db), gormrepo.NewPolicyRepository(db), manager)
			results := service.BulkTriggerTasks(context.Background(), []uint{first.ID}, map[uint]BatchTriggerRevision{first.ID: revision})
			var runs []model.TaskRun
			if err := db.Where("task_id = ?", first.ID).Find(&runs).Error; err != nil {
				t.Fatal(err)
			}
			if mode == "matching" {
				if len(results) != 1 || results[0].RunID == 0 || results[0].Error != "" || len(runs) != 1 {
					t.Fatalf("results=%+v runs=%+v", results, runs)
				}
			} else if len(results) != 1 || results[0].RunID != 0 || results[0].Error == "" || len(runs) != 0 {
				t.Fatalf("results=%+v runs=%+v", results, runs)
			}
		})
	}
}

func TestBatchTriggerRevisionConflictKeepsOtherResults(t *testing.T) {
	db := openManagerTestDB(t)
	first := seedTaskForManagerTest(t, db)
	second := model.Task{Name: "other task", NodeID: first.NodeID, ExecutorType: first.ExecutorType, Status: first.Status, RsyncSource: first.RsyncSource, RsyncTarget: t.TempDir()}
	if err := db.Create(&second).Error; err != nil {
		t.Fatal(err)
	}
	// The API confirms the persisted revision, including the database's timestamp precision.
	if err := db.First(&second, second.ID).Error; err != nil {
		t.Fatal(err)
	}
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	for range cap(manager.semaphore) {
		manager.semaphore <- struct{}{}
	}
	defer func() {
		for range cap(manager.semaphore) {
			<-manager.semaphore
		}
	}()
	service := NewTaskApiService(gormrepo.NewTaskRepository(db), gormrepo.NewNodeRepository(db), gormrepo.NewPolicyRepository(db), manager)
	results := service.BulkTriggerTasks(context.Background(), []uint{first.ID, second.ID}, map[uint]BatchTriggerRevision{
		first.ID:  {ExpectedRevision: "1"},
		second.ID: {ExpectedRevision: TaskRevision(second)},
	})
	if len(results) != 2 || results[0].TaskID != first.ID || results[0].Error == "" || results[0].RunID != 0 || results[1].TaskID != second.ID || results[1].Error != "" || results[1].RunID == 0 {
		t.Fatalf("results=%+v", results)
	}
	var runs []model.TaskRun
	if err := db.Find(&runs).Error; err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].TaskID != second.ID {
		t.Fatalf("runs=%+v", runs)
	}
}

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
