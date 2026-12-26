package handlers

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"xirang/backend/internal/model"
)

func TestDatabaseRepairPreviewResumableTaskIDs(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.PolicyNode{}, &model.Task{}, &model.TaskRun{}, &model.DatabaseBackupRepair{}, &model.AppCredential{}); err != nil {
		t.Fatal(err)
	}
	credential := model.AppCredential{Name: "repair", Type: "docker-postgres", Config: `{"container_name":"database","user":"postgres"}`}
	if err := db.Create(&credential).Error; err != nil {
		t.Fatal(err)
	}
	policy := model.Policy{Name: "repair group", Enabled: true, BackupScope: "database_only", AppProfile: credential.Type, AppCredentialID: &credential.ID}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	var tasks []model.Task
	for i := range 3 {
		node := model.Node{Name: fmt.Sprintf("node-%d", i), Host: fmt.Sprintf("host-%d", i), Username: "root", AuthType: "key", BackupDir: fmt.Sprintf("node-%d", i)}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: node.ID}).Error; err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, fmt.Sprintf("target-%d", i))
		cron := "0 2 * * *"
		if i == 2 {
			cron = ""
		}
		task := model.Task{Name: fmt.Sprintf("task-%d", i), NodeID: node.ID, PolicyID: &policy.ID, Source: "policy", ExecutorType: "rsync", RsyncTarget: target, CronSpec: cron, Status: "failed"}
		if err := db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
		repair := model.DatabaseBackupRepair{TaskID: task.ID, NodeID: node.ID, PolicyID: policy.ID, NewTarget: target, State: "connecting", WasEnabled: i != 1}
		if err := db.Create(&repair).Error; err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	admin, err := loadRepairPlan(db, tasks[0].ID, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !admin.view.CanResume || len(admin.view.ResumableTaskIDs) != 1 || admin.view.ResumableTaskIDs[0] != tasks[0].ID || len(admin.view.Affected) != 3 || admin.view.AppProfile != credential.Type {
		t.Fatalf("admin preview=%+v", admin.view)
	}
	viewer, err := loadRepairPlan(db, tasks[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(viewer.view)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, exposed := fields["resumable_task_ids"]; exposed {
		t.Fatalf("non-admin saw resumable task IDs: %s", raw)
	}
	if err := db.Model(&policy).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	disabled, err := loadRepairPlan(db, tasks[0].ID, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.view.CanResume || len(disabled.view.ResumableTaskIDs) != 0 {
		t.Fatalf("disabled policy: %+v", disabled.view)
	}
}
