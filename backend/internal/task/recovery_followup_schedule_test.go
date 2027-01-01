package task

import (
	"testing"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task/scheduler"
)

func TestRecoveryFollowupScheduleRecovery(t *testing.T) {
	db, source, _ := followupFixture(t)
	ctx := t.Context()
	manager := &Manager{db: db, scheduler: scheduler.NewCronScheduler()}
	if err := manager.SyncSchedule(model.Task{ID: source.TaskID}); err != nil {
		t.Fatal(err)
	}
	var old model.Task
	if err := db.First(&old, source.TaskID).Error; err != nil {
		t.Fatal(err)
	}
	revision := TaskRevision(old)
	view, err := ApplyRecoveryFollowup(ctx, db, nil, source, "migrate", revision, followupGrant)
	if err != nil {
		t.Fatal(err)
	}
	check := func(pending bool) {
		t.Helper()
		receipt, err := ReadRecoveryFollowup(ctx, db, source.RequesterID, source.JobID)
		if err != nil {
			t.Fatal(err)
		}
		receipt.CheckSchedule(ctx, manager)
		if receipt.TaskID != view.TaskID || receipt.SchedulePending != pending {
			t.Fatalf("pending=%t receipt=%+v", pending, receipt)
		}
	}
	check(true)
	if err := manager.SyncSchedule(model.Task{ID: view.TaskID}); err != nil {
		t.Fatal(err)
	}
	check(true)
	if !manager.scheduler.HasTask(source.TaskID) {
		t.Fatal("GET unexpectedly modified stale registration")
	}
	if err := manager.SyncSchedule(old); err != nil {
		t.Fatal(err)
	}
	check(false)
	manager.scheduler.RemoveTask(view.TaskID)
	check(true)
	manager = &Manager{db: db, scheduler: scheduler.NewCronScheduler()}
	check(true)
	if err := manager.LoadSchedules(ctx); err != nil {
		t.Fatal(err)
	}
	check(false)
	if manager.scheduler.HasTask(source.TaskID) || !manager.scheduler.HasTask(view.TaskID) {
		t.Fatal("restart did not converge to exactly one registration")
	}
}
