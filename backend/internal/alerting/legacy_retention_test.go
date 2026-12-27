package alerting

import (
	"testing"

	"xirang/backend/internal/model"
)

func TestLegacyRetentionPauseAlertDeduplicatesAndReopens(t *testing.T) {
	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}, &model.AlertDelivery{}, &model.Integration{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE tasks (id integer PRIMARY KEY)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO tasks (id) VALUES (12)").Error; err != nil {
		t.Fatal(err)
	}
	dispatcher := NewDispatcher(db, nil, nil)
	task := model.Task{ID: 12, NodeID: 3, Node: model.Node{Name: "node"}}
	for range 2 {
		if err := dispatcher.RaiseLegacyRetentionPaused(task); err != nil {
			t.Fatal(err)
		}
	}
	var count int64
	if err := db.Model(&model.Alert{}).Where("task_id = ? AND status = ?", task.ID, "open").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("open alerts=%d err=%v", count, err)
	}
	if err := db.Model(&model.Alert{}).Where("task_id = ? AND status = ?", task.ID, "open").Update("status", "acked").Error; err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.RaiseLegacyRetentionPaused(task); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Alert{}).Where("task_id = ? AND status = ?", task.ID, "acked").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("acknowledged alerts=%d err=%v", count, err)
	}
	if err := db.Model(&model.Alert{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("alerts after acknowledged dedup=%d err=%v", count, err)
	}
	if err := dispatcher.ResolveAlertsByErrorCode(LegacyRetentionPausedCode(task.ID), "resolved"); err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.RaiseLegacyRetentionPaused(task); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Alert{}).Where("task_id = ? AND status = ?", task.ID, "open").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("reopened alerts=%d err=%v", count, err)
	}
}
