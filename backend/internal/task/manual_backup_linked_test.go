package task

import (
	"context"
	"errors"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func TestProtectedManualTriggerRevisionReservation(t *testing.T) {
	for _, change := range []bool{false, true} {
		name := "unchanged"
		if change {
			name = "changed before reservation"
		}
		t.Run(name, func(t *testing.T) {
			db := openManagerTestDB(t)
			taskEntity := seedTaskForManagerTest(t, db)
			if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			manager.beforeTaskRunReservation = func() {
				if change {
					if err := db.Model(&taskEntity).Update("name", "changed").Error; err != nil {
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
			revision := TaskRevision(taskEntity)
			id, err := manager.TriggerManualAtRevision(context.Background(), taskEntity.ID, revision, "")
			var runs []model.TaskRun
			if queryErr := db.Where("task_id = ?", taskEntity.ID).Find(&runs).Error; queryErr != nil {
				t.Fatal(queryErr)
			}
			if change {
				if !errors.Is(err, ErrTaskRevisionConflict) || id != 0 || len(runs) != 0 {
					t.Fatalf("id=%d error=%v runs=%+v", id, err, runs)
				}
			} else if err != nil || id == 0 || len(runs) != 1 || runs[0].ManualBackupOnly || runs[0].TriggerType != "manual" {
				t.Fatalf("id=%d error=%v runs=%+v", id, err, runs)
			}
		})
	}
}

func TestLinkedManualBackupReservation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		role   string
		mutate func(*testing.T, *gorm.DB, model.Task, model.TaskRepositoryLink)
		want   error
	}{
		{name: "accepted", role: "admin"},
		{name: "operator", role: "operator", want: ErrManualBackupForbidden},
		{name: "task changed", role: "admin", want: ErrManualBackupLinkedConflict, mutate: func(t *testing.T, db *gorm.DB, task model.Task, _ model.TaskRepositoryLink) {
			if err := db.Model(&task).Update("name", "changed").Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "unlinked", role: "admin", want: ErrManualBackupLinkedConflict, mutate: func(t *testing.T, db *gorm.DB, _ model.Task, link model.TaskRepositoryLink) {
			if err := db.Model(&link).Update("unlinked_at", time.Now().UTC()).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "different task link", role: "admin", want: ErrManualBackupLinkedConflict, mutate: func(t *testing.T, db *gorm.DB, task model.Task, link model.TaskRepositoryLink) {
			if err := db.Model(&link).Update("task_id", task.ID+1).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "nonlegacy link", role: "admin", want: ErrManualBackupLinkedConflict, mutate: func(t *testing.T, db *gorm.DB, _ model.Task, link model.TaskRepositoryLink) {
			if err := db.Model(&link).Update("publication_mode", string(backupasset.PublicationVersionedFullCopy)).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "policy attached", role: "admin", want: ErrManualBackupLinkedConflict, mutate: func(t *testing.T, db *gorm.DB, task model.Task, _ model.TaskRepositoryLink) {
			policy := model.Policy{Name: "policy", Enabled: true}
			if err := db.Create(&policy).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&task).UpdateColumn("policy_id", policy.ID).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "paused", role: "admin", want: ErrManualBackupLinkedConflict, mutate: func(t *testing.T, db *gorm.DB, task model.Task, _ model.TaskRepositoryLink) {
			if err := db.Model(&task).UpdateColumn("enabled", false).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "retrying", role: "admin", want: ErrManualBackupLinkedConflict, mutate: func(t *testing.T, db *gorm.DB, task model.Task, _ model.TaskRepositoryLink) {
			if err := db.Model(&task).UpdateColumn("status", "retrying").Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "rclone", role: "admin", want: ErrManualBackupLinkedConflict, mutate: func(t *testing.T, db *gorm.DB, task model.Task, _ model.TaskRepositoryLink) {
			if err := db.Model(&task).UpdateColumn("executor_type", "rclone").Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "versioned rsync", role: "admin", want: ErrManualBackupLinkedConflict, mutate: func(t *testing.T, db *gorm.DB, task model.Task, _ model.TaskRepositoryLink) {
			if err := db.Model(&task).UpdateColumn("executor_config", `{"version":1,"publication_mode":"versioned_full_copy"}`).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "unsafe rsync input", role: "admin", want: ErrManualBackupStepUpRequired, mutate: func(t *testing.T, db *gorm.DB, task model.Task, _ model.TaskRepositoryLink) {
			if err := db.Model(&task).UpdateColumn("rsync_source", "--help").Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "downstream dependency", role: "admin", want: ErrManualBackupStepUpRequired, mutate: func(t *testing.T, db *gorm.DB, task model.Task, _ model.TaskRepositoryLink) {
			child := model.Task{Name: "child", NodeID: task.NodeID, DependsOnTaskID: &task.ID, ExecutorType: "command", Command: "id", Status: "pending"}
			if err := db.Create(&child).Error; err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			if err := db.AutoMigrate(&model.TaskRepositoryLink{}); err != nil {
				t.Fatal(err)
			}
			taskEntity := seedTaskForManagerTest(t, db)
			if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			link := model.TaskRepositoryLink{ID: "linked", TaskID: &taskEntity.ID, RepositoryID: "repository", PublicationMode: string(backupasset.PublicationLegacyMutable), LinkedAt: time.Now().UTC()}
			if err := db.Create(&link).Error; err != nil {
				t.Fatal(err)
			}
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			manager.beforeTaskRunReservation = func() {
				if tc.mutate != nil {
					tc.mutate(t, db, taskEntity, link)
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
			id, err := manager.TriggerLinkedManualBackup(context.Background(), taskEntity.ID, 7, tc.role, TaskRevision(taskEntity))
			if !errors.Is(err, tc.want) {
				t.Fatalf("error=%v want=%v", err, tc.want)
			}
			var runs []model.TaskRun
			if err := db.Where("task_id = ?", taskEntity.ID).Find(&runs).Error; err != nil {
				t.Fatal(err)
			}
			if tc.want != nil {
				if id != 0 || len(runs) != 0 {
					t.Fatalf("unexpected run id=%d rows=%+v", id, runs)
				}
			} else if id == 0 || len(runs) != 1 || runs[0].ID != id || !runs[0].ManualBackupOnly {
				t.Fatalf("unexpected run id=%d rows=%+v", id, runs)
			}
		})
	}
}
