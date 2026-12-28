package task

import (
	"context"
	"errors"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

type missingGrantBlockForTest struct {
	*backupasset.LegacyFallbackBlockedError
}

func (e missingGrantBlockForTest) Is(target error) bool {
	return target == backupasset.ErrIsolatedRsyncGrantMissing
}

func TestMissingIsolatedGrantKeepsManualAndCronTriggers(t *testing.T) {
	db := openManagerTestDB(t)
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	taskEntity := configureLegacyRclonePolicy(t, db, seedTaskForManagerTest(t, db), 3)
	scheduledAt := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if err := db.Model(&taskEntity).Updates(map[string]interface{}{"enabled": true, "cron_spec": "0 3 * * *", "next_run_at": scheduledAt}).Error; err != nil {
		t.Fatal(err)
	}
	worker := &successExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: worker}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	manager.publicationCoordinator = &publicationCoordinatorFake{err: missingGrantBlockForTest{&backupasset.LegacyFallbackBlockedError{Reason: "installation_managed_history"}}}
	for _, trigger := range []string{"manual", "manual", "cron"} {
		var runID uint
		var err error
		if trigger == "manual" {
			runID, err = manager.TriggerManual(taskEntity.ID)
		} else {
			if _, err = manager.ensureCronOccurrence(context.Background(), taskEntity.ID, scheduledAt); err != nil {
				t.Fatal(err)
			}
			runID, err = manager.triggerCore(taskEntity.ID, "cron", generateChainRunID(), nil, &scheduledAt)
		}
		if err != nil || runID == 0 {
			t.Fatalf("%s trigger: run=%d err=%v", trigger, runID, err)
		}
		run := waitTaskRunTerminal(t, db, runID)
		manager.taskWG.Wait()
		if run.Status != model.TaskRunStatusFailed || run.TriggerType != trigger {
			t.Fatalf("%s run status=%s trigger=%s", trigger, run.Status, run.TriggerType)
		}
	}
	var stored model.Task
	if err := db.First(&stored, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	var retries int64
	if err := db.Model(&model.TaskRunEffect{}).Where("effect_type = ?", model.TaskRunEffectTypeRetry).Count(&retries).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != "failed" || stored.RetryCount != 0 || stored.NextRunAt == nil || retries != 0 || worker.Calls() != 0 {
		t.Fatalf("task=%s retry_count=%d cron=%v retry_effects=%d provider_calls=%d", stored.Status, stored.RetryCount, stored.NextRunAt, retries, worker.Calls())
	}
}

func TestIsolatedRsyncGrantRetryOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		retry bool
	}{
		{name: "missing grant", err: missingGrantBlockForTest{&backupasset.LegacyFallbackBlockedError{Reason: "installation_managed_history"}}},
		{name: "probe or identity failure", err: &backupasset.LegacyFallbackBlockedError{Reason: "installation_managed_history"}, retry: true},
		{name: "active lease", err: &backupasset.LegacyFallbackBlockedError{Reason: "active_publication_lease"}, retry: true},
		{name: "other transient admission error", err: errors.New("temporary failure"), retry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
			t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
			taskEntity := configureLegacyRclonePolicy(t, db, seedTaskForManagerTest(t, db), 3)
			cursor := time.Now().UTC().Add(12 * time.Hour).Truncate(time.Second)
			if err := db.Model(&taskEntity).Updates(map[string]interface{}{"cron_spec": "0 3 * * *", "retry_count": 1, "next_run_at": cursor}).Error; err != nil {
				t.Fatal(err)
			}
			worker := &successExecutor{}
			coordinator := &publicationCoordinatorFake{err: tc.err}
			manager := NewManager(db, stubExecutorFactory{executor: worker}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			manager.publicationCoordinator = coordinator
			reasons := []string{"manual"}
			if !tc.retry {
				reasons = []string{"manual", "manual", "cron"}
			}
			for _, reason := range reasons {
				runID := createTestTaskRun(t, db, taskEntity.ID, reason)
				manager.runTask(taskEntity.ID, runID, reason, generateChainRunID())
				var run model.TaskRun
				if err := db.First(&run, runID).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
					t.Fatal(err)
				}
				wantStatus, wantCount, wantEffects := "failed", 1, int64(0)
				if tc.retry {
					wantStatus, wantCount, wantEffects = "retrying", 2, 1
				}
				var effects int64
				if err := db.Model(&model.TaskRunEffect{}).Where("task_run_id = ? AND effect_type = ?", runID, model.TaskRunEffectTypeRetry).Count(&effects).Error; err != nil {
					t.Fatal(err)
				}
				if run.Status != "failed" || taskEntity.Status != wantStatus || taskEntity.RetryCount != wantCount || effects != wantEffects || taskEntity.NextRunAt == nil || !taskEntity.NextRunAt.Equal(cursor) || worker.Calls() != 0 || coordinator.run.TaskRunID != runID {
					t.Fatalf("%s: run=%s task=%s retries=%d effects=%d next=%v provider calls=%d coordinator run=%d", reason, run.Status, taskEntity.Status, taskEntity.RetryCount, effects, taskEntity.NextRunAt, worker.Calls(), coordinator.run.TaskRunID)
				}
			}
		})
	}
}
