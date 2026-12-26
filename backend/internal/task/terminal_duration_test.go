package task

import (
	"context"
	"errors"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestPreHookFailurePersistsElapsedDuration(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	policy := model.Policy{Name: "duration-hook", PreHook: "false"}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&taskEntity).Update("policy_id", policy.ID).Error; err != nil {
		t.Fatal(err)
	}
	exec := &successExecutor{}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	m.hookRunFunc = func(_ context.Context, _ model.Task, _ string) error {
		// Make elapsed time deterministic without sleeping inside the hook.
		started := time.Now().UTC().Add(-2 * time.Second)
		if err := db.Model(&model.TaskRun{}).Where("id = ?", runID).Update("started_at", started).Error; err != nil {
			t.Fatal(err)
		}
		return errors.New("hook failed")
	}
	m.runTask(taskEntity.ID, runID, "manual", generateChainRunID())
	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != model.TaskRunStatusFailed || run.StartedAt == nil || run.FinishedAt == nil || exec.Calls() != 0 {
		t.Fatalf("unexpected failure state: status=%s start=%v finish=%v executor calls=%d", run.Status, run.StartedAt, run.FinishedAt, exec.Calls())
	}
	if want := run.FinishedAt.Sub(*run.StartedAt).Milliseconds(); want < 2000 || run.DurationMs != want {
		t.Fatalf("duration=%d, want elapsed %dms", run.DurationMs, want)
	}
}

func TestTerminalDurationUsesStartedAttempt(t *testing.T) {
	finished := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	started := finished.Add(-4200 * time.Millisecond)
	future := finished.Add(time.Second)
	for _, tc := range []struct {
		name    string
		trigger string
		initial string
		status  TaskStatus
		started *time.Time
		updates map[string]interface{}
		want    int64
	}{
		{name: "pre-provider failure", trigger: "manual", initial: model.TaskRunStatusRunning, status: StatusFailed, started: &started, want: 4200},
		{name: "provider cancellation", trigger: "manual", initial: model.TaskRunStatusRunning, status: StatusCanceled, started: &started, want: 4200},
		{name: "restore cancellation", trigger: "restore", initial: model.TaskRunStatusRunning, status: StatusCanceled, started: &started, want: 4200},
		{name: "pending cancellation", trigger: "manual", initial: model.TaskRunStatusPending, status: StatusCanceled, want: 0},
		{name: "missing start", trigger: "manual", initial: model.TaskRunStatusRunning, status: StatusFailed, want: 0},
		{name: "same instant", trigger: "manual", initial: model.TaskRunStatusRunning, status: StatusFailed, started: &finished, want: 0},
		{name: "clock moved backwards", trigger: "manual", initial: model.TaskRunStatusRunning, status: StatusFailed, started: &future, want: 0},
		{name: "explicit zero", trigger: "manual", initial: model.TaskRunStatusRunning, status: StatusCanceled, started: &started, updates: map[string]interface{}{"duration_ms": int64(0)}, want: 0},
		{name: "explicit duration", trigger: "restore", initial: model.TaskRunStatusRunning, status: StatusFailed, started: &started, updates: map[string]interface{}{"duration_ms": int64(17)}, want: 17},
		{name: "cleared start", trigger: "restore", initial: model.TaskRunStatusRunning, status: StatusCanceled, started: &started, updates: map[string]interface{}{"started_at": nil}, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			taskEntity := seedTaskForManagerTest(t, db)
			run := model.TaskRun{TaskID: taskEntity.ID, NodeIDSnapshot: taskEntity.NodeID, TriggerType: tc.trigger, Status: tc.initial, StartedAt: tc.started}
			if err := db.Create(&run).Error; err != nil {
				t.Fatal(err)
			}
			m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, m)
			updates := map[string]interface{}{"finished_at": &finished}
			for key, value := range tc.updates {
				updates[key] = value
			}
			if err := m.terminalizeTaskRun(context.Background(), taskEntity.ID, run.ID, []string{tc.initial}, nil, nil, tc.status, updates); err != nil {
				t.Fatal(err)
			}
			var actual model.TaskRun
			if err := db.First(&actual, run.ID).Error; err != nil {
				t.Fatal(err)
			}
			if actual.DurationMs != tc.want || actual.FinishedAt == nil || !actual.FinishedAt.Equal(finished) {
				t.Fatalf("duration=%d finished=%v, want duration=%d finished=%v", actual.DurationMs, actual.FinishedAt, tc.want, finished)
			}
			if _, clearsStart := tc.updates["started_at"]; clearsStart && actual.StartedAt != nil {
				t.Fatalf("pre-start cancellation retained start: %v", actual.StartedAt)
			}
		})
	}
}
