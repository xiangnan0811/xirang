package task

import (
	"context"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"
)

func TestSuccessfulTaskRunWakesAutoLinkAfterCommit(t *testing.T) {
	db := openConcurrentManagerTestDB(t)
	node := model.Node{Name: "auto-link-wake", Host: "127.0.0.1", Username: "root", BackupDir: "auto-link-wake"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "backup", NodeID: node.ID, ExecutorType: "rsync", RsyncSource: "/source", RsyncTarget: "/backup", Status: "running"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	lease := time.Now().Add(time.Hour)
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: node.ID, TriggerType: "manual", Status: model.TaskRunStatusRunning, ExecutionOwnerID: "owner", ExecutionLeaseUntil: &lease}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	settingsService := settings.NewService(db)
	manager := &Manager{db: db, settingsSvc: settingsService, stateMachine: NewStateMachine(), executionOwnerID: "owner", executionLeaseDuration: time.Minute}
	status := StatusSuccess
	settled, err := manager.terminalizeSuccessfulTaskRun(context.Background(), nil, task, task.ID, run.ID, &status, nil, StatusSuccess, nil)
	if err != nil || !settled {
		t.Fatalf("terminalize settled=%v error=%v", settled, err)
	}
	select {
	case <-settingsService.BackupAssetChanges():
	default:
		t.Fatal("successful committed run did not notify automatic connection")
	}
	var stored model.TaskRun
	if err := db.First(&stored, run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != model.TaskRunStatusSuccess {
		t.Fatalf("notified before success committed: %s", stored.Status)
	}
}
