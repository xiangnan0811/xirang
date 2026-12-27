package ws

import (
	"testing"

	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
)

func TestDrillLogsRequireBothOwnersLiveAndBackfill(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskRun{}, &model.TaskLog{}, &model.RestoreDrillEvidence{}, &model.NodeOwner{}); err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "source", NodeID: 1, ExecutorType: "rsync"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	ordinary := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: 1, TriggerType: "manual", Status: "failed"}
	drill := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: 1, TriggerType: "drill", Status: "failed"}
	missing := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: 1, TriggerType: "drill", Status: "success"}
	for _, run := range []*model.TaskRun{&ordinary, &drill, &missing} {
		if err := db.Create(run).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.RestoreDrillEvidence{TaskID: task.ID, TaskRunID: drill.ID, SandboxNodeID: 2, SandboxPath: "/sandbox", Status: "failed"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, owner := range []model.NodeOwner{{UserID: 11, NodeID: 1}, {UserID: 12, NodeID: 1}, {UserID: 12, NodeID: 2}} {
		if err := db.Create(&owner).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, log := range []model.TaskLog{
		{TaskID: task.ID, TaskRunID: &ordinary.ID, Level: "info", Message: "ordinary"},
		{TaskID: task.ID, TaskRunID: &drill.ID, Level: "error", Message: "drill"},
		{TaskID: task.ID, TaskRunID: &missing.ID, Level: "error", Message: "missing"},
	} {
		if err := db.Create(&log).Error; err != nil {
			t.Fatal(err)
		}
	}
	hub := NewHub(db, nil, false)
	canAccessRun := func(access AccessScope, event LogEvent) bool {
		var count int64
		query := db.Model(&model.TaskRun{}).Where("task_runs.id = ? AND task_runs.task_id = ?", *event.TaskRunID, event.TaskID)
		return middleware.DrillRunVisibility(query, "task_runs", access.UserID).Count(&count).Error == nil && count > 0
	}
	for _, tc := range []struct {
		user      uint
		wantDrill bool
		wantCount int
	}{{11, false, 1}, {12, true, 2}} {
		access := AccessScope{Role: "operator", UserID: tc.user, AllowedNodeIDs: map[uint]struct{}{1: {}}}
		if got := canAccessRun(access, LogEvent{TaskID: task.ID, TaskRunID: &drill.ID}); got != tc.wantDrill {
			t.Fatalf("user %d drill live=%v", tc.user, got)
		}
		if canAccessRun(access, LogEvent{TaskID: task.ID, TaskRunID: &missing.ID}) {
			t.Fatalf("user %d saw missing evidence", tc.user)
		}
		if !canAccessRun(access, LogEvent{TaskID: task.ID, TaskRunID: &ordinary.ID}) {
			t.Fatalf("user %d lost ordinary log", tc.user)
		}
		events, err := hub.loadBackfillEvents(0, nil, access)
		if err != nil || len(events) != tc.wantCount {
			t.Fatalf("user %d events=%+v err=%v", tc.user, events, err)
		}
		if events[0].TaskRunID == nil || *events[0].TaskRunID != ordinary.ID {
			t.Fatalf("missing run association: %+v", events[0])
		}
	}
}

func TestBackfillPreservesBuiltinExportEventOnly(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskLog{}); err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "source", NodeID: 1, ExecutorType: "rsync"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	const event = "本次备份将纳入并核验数据库导出物 .xirang-postgres.sql"
	for _, message := range []string{event, event + ".example.com"} {
		if err := db.Create(&model.TaskLog{TaskID: task.ID, Level: "info", Message: message}).Error; err != nil {
			t.Fatal(err)
		}
	}
	events, err := NewHub(db, nil, false).loadBackfillEvents(0, nil, AccessScope{Role: "admin"})
	if err != nil || len(events) != 2 {
		t.Fatalf("events=%+v err=%v", events, err)
	}
	if events[0].Message != event || events[1].Message == event+".example.com" {
		t.Fatalf("unsafe export handling: %+v", events)
	}
}
