package task

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func TestManualBackupAdmissionUsesLockedTaskAndOwnership(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, *gorm.DB, model.Task)
		user   uint
		role   string
		want   error
	}{
		{"owned", nil, 7, "operator", nil},
		{"missing owner", func(t *testing.T, db *gorm.DB, _ model.Task) {
			if err := db.Exec("DELETE FROM node_owners").Error; err != nil {
				t.Fatal(err)
			}
		}, 7, "operator", ErrManualBackupForbidden},
		{"invalid role", nil, 7, "viewer", ErrManualBackupForbidden},
		{"command changed before reservation", func(t *testing.T, db *gorm.DB, task model.Task) {
			if err := db.Model(&task).Updates(map[string]interface{}{"executor_type": "command", "command": "id"}).Error; err != nil {
				t.Fatal(err)
			}
		}, 7, "operator", ErrManualBackupStepUpRequired},
		{"downstream added before reservation", func(t *testing.T, db *gorm.DB, task model.Task) {
			child := model.Task{Name: "child", NodeID: task.NodeID, DependsOnTaskID: &task.ID, ExecutorType: "command", Command: "id", Status: "pending"}
			if err := db.Create(&child).Error; err != nil {
				t.Fatal(err)
			}
		}, 7, "operator", ErrManualBackupStepUpRequired},
		{"option operand", func(t *testing.T, db *gorm.DB, task model.Task) {
			if err := db.Model(&task).Update("rsync_source", "--help").Error; err != nil {
				t.Fatal(err)
			}
		}, 7, "operator", ErrManualBackupStepUpRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			taskEntity := seedTaskForManagerTest(t, db)
			if err := db.Exec("CREATE TABLE node_owners (node_id integer NOT NULL, user_id integer NOT NULL, PRIMARY KEY (node_id, user_id))").Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec("INSERT INTO node_owners (node_id, user_id) VALUES (?, ?)", taskEntity.NodeID, 7).Error; err != nil {
				t.Fatal(err)
			}
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			manager.beforeTaskRunReservation = func() {
				if tc.mutate != nil {
					tc.mutate(t, db, taskEntity)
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
			id, err := manager.TriggerManualBackup(context.Background(), taskEntity.ID, tc.user, tc.role)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error=%v, want %v", err, tc.want)
			}
			var runs []model.TaskRun
			if err := db.Where("task_id = ?", taskEntity.ID).Find(&runs).Error; err != nil {
				t.Fatal(err)
			}
			if tc.want != nil {
				if id != 0 || len(runs) != 0 {
					t.Fatalf("challenged with run %d rows %+v", id, runs)
				}
				return
			}
			if len(runs) != 1 || runs[0].ID != id || !runs[0].ManualBackupOnly || runs[0].TriggerType != "manual" || runs[0].BackupConfigFingerprint == "" {
				t.Fatalf("unexpected run %+v", runs)
			}
		})
	}
}

func TestManualBackupPolicyHookRaceRequiresStepUp(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	policy := model.Policy{Name: "manual-backup-policy", Enabled: true}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&taskEntity).Update("policy_id", policy.ID).Error; err != nil {
		t.Fatal(err)
	}
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	manager.beforeTaskRunReservation = func() {
		if err := db.Model(&policy).Update("pre_hook", " ").Error; err != nil {
			t.Fatal(err)
		}
	}
	id, err := manager.TriggerManualBackup(context.Background(), taskEntity.ID, 1, "admin")
	if id != 0 || !errors.Is(err, ErrManualBackupStepUpRequired) {
		t.Fatalf("id=%d error=%v", id, err)
	}
	var count int64
	if err := db.Model(&model.TaskRun{}).Where("task_id = ?", taskEntity.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("run count=%d err=%v", count, err)
	}
}

func TestManualBackupLateDependencyCreatesNoDownstreamEffects(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	child := model.Task{Name: "late-child", NodeID: taskEntity.NodeID, DependsOnTaskID: &taskEntity.ID, ExecutorType: "command", Command: "id", Status: "pending"}
	if err := db.Create(&child).Error; err != nil {
		t.Fatal(err)
	}
	for _, status := range []TaskStatus{StatusSuccess, StatusFailed, StatusWarning} {
		effects, err := buildTerminalEffects(db, taskEntity, model.TaskRun{ID: 42, TriggerType: "manual", ManualBackupOnly: true}, 42, status)
		if err != nil {
			t.Fatal(err)
		}
		for _, effect := range effects {
			if effect.Type == model.TaskRunEffectTypeDownstream || effect.Type == model.TaskRunEffectTypeDownstreamSkip {
				t.Fatalf("%s produced downstream effect %+v", status, effect)
			}
		}
	}
}

func TestManualBackupRetryPreservesBindingAndStopsDrift(t *testing.T) {
	for _, drift := range []string{"unchanged", "config", "dependency"} {
		t.Run(drift, func(t *testing.T) {
			db := openManagerTestDB(t)
			taskEntity := seedTaskForManagerTest(t, db)
			due := time.Now().UTC().Add(-time.Minute)
			if err := db.Model(&taskEntity).Updates(map[string]interface{}{"status": "retrying", "next_run_at": due}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Preload("Node").First(&taskEntity, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			fingerprint := model.TaskRunBackupConfigFingerprint(taskEntity)
			run := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: "failed", ManualBackupOnly: true, BackupConfigFingerprint: fingerprint}
			if err := db.Create(&run).Error; err != nil {
				t.Fatal(err)
			}
			payload, err := json.Marshal(retryTaskRunEffect{TaskID: taskEntity.ID, PredecessorRunID: run.ID})
			if err != nil {
				t.Fatal(err)
			}
			effect := model.TaskRunEffect{TaskRunID: run.ID, EffectKey: "retry", EffectType: model.TaskRunEffectTypeRetry, Payload: string(payload), Status: model.TaskRunEffectStatusRunning, ClaimedBy: "owner", NextAttemptAt: &due}
			if err := db.Create(&effect).Error; err != nil {
				t.Fatal(err)
			}
			switch drift {
			case "config":
				if err := db.Model(&taskEntity).Update("rsync_source", "/different").Error; err != nil {
					t.Fatal(err)
				}
			case "dependency":
				upstream := model.Task{Name: "retry-upstream", NodeID: taskEntity.NodeID, ExecutorType: "command", Command: "id", Status: "pending"}
				if err := db.Create(&upstream).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Model(&taskEntity).Update("depends_on_task_id", upstream.ID).Error; err != nil {
					t.Fatal(err)
				}
			}
			manager := bareEffectManager(db, "owner")
			if err := manager.executeRetryTaskRunEffect(context.Background(), effect); err != nil {
				t.Fatal(err)
			}
			var attempts []model.TaskRun
			if err := db.Where("task_id = ? AND trigger_type = ?", taskEntity.ID, "retry").Find(&attempts).Error; err != nil {
				t.Fatal(err)
			}
			if drift != "unchanged" {
				if len(attempts) != 0 {
					t.Fatalf("drift launched %+v", attempts)
				}
				if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
					t.Fatal(err)
				}
				if taskEntity.Status != "failed" {
					t.Fatalf("status=%s", taskEntity.Status)
				}
			} else if len(attempts) != 1 || !attempts[0].ManualBackupOnly || attempts[0].BackupConfigFingerprint != fingerprint {
				t.Fatalf("retry=%+v", attempts)
			}
			if err := db.First(&effect, effect.ID).Error; err != nil || effect.Status != model.TaskRunEffectStatusSucceeded {
				t.Fatalf("effect=%+v err=%v", effect, err)
			}
		})
	}
}

func TestManualBackupTypedInputs(t *testing.T) {
	for _, tc := range []struct {
		name, executorType, config, source, target string
		allowed                                    bool
	}{
		{"rsync", "rsync", "", "/source", "/target", true},
		{"restic", "restic", `{"repository_password":"pw","exclude_patterns":["cache"],"repository_version":2}`, "/source", "/repo", true},
		{"rclone", "rclone", `{"transfers":2}`, "/source", "remote:backup", true},
		{"restic null version", "restic", `{"repository_version":null}`, "/source", "/repo", true},
		{"restic null password", "restic", `{"repository_password":null}`, "/source", "/repo", false},
		{"restic null exclude patterns", "restic", `{"exclude_patterns":null}`, "/source", "/repo", false},
		{"restic invalid version", "restic", `{"repository_version":3}`, "/source", "/repo", false},
		{"restic invalid version type", "restic", `{"repository_version":"2"}`, "/source", "/repo", false},
		{"rclone portable managed", "rclone", `{"version":1,"publication_mode":"versioned_prefix"}`, "/source", "", true},
		{"rclone native managed", "rclone", `{"version":1,"publication_mode":"native_object_versions"}`, "/source", "", true},
		{"rclone empty legacy target", "rclone", "", "/source", "", false},
		{"rclone empty target unknown mode", "rclone", `{"version":1,"publication_mode":"unknown"}`, "/source", "", false},
		{"empty rsync target", "rsync", "", "/source", "", false},
		{"empty restic target", "restic", "", "/source", "", false},
		{"command", "command", "", "/source", "/target", false},
		{"unknown", "local", "", "/source", "/target", false},
		{"invalid restic type", "restic", `{"repository_password":123}`, "/source", "/target", false},
		{"unknown restic field", "restic", `{"extra":true}`, "/source", "/target", false},
		{"legacy restic append only", "restic", `{"append_only":true}`, "/source", "/target", false},
		{"rclone bad option", "rclone", `{"transfers":-1}`, "/source", "remote:backup", false},
		{"option source", "restic", "", "--help", "/repo", false},
		{"option target", "rclone", "", "/source", "--config=/tmp/x", false},
		{"empty source", "rsync", "", "", "/target", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			taskEntity := model.Task{ExecutorType: tc.executorType, ExecutorConfig: tc.config, RsyncSource: tc.source, RsyncTarget: tc.target}
			if got := ordinaryManualBackupInputs(taskEntity); got != tc.allowed {
				t.Fatalf("allowed=%v, want %v", got, tc.allowed)
			}
		})
	}
}

func TestManualBackupAdmissionStorageFailuresPreserveCause(t *testing.T) {
	for _, tc := range []struct {
		name, table, role string
	}{
		{"owner", "node_owners", "operator"},
		{"dependency", "tasks", "admin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			taskEntity := seedTaskForManagerTest(t, db)
			cause := errors.New("injected storage failure")
			callback := "manual_admission_failure_" + tc.name
			if err := db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == tc.table {
					_ = tx.AddError(cause)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Callback().Query().Remove(callback) })
			err := authorizeManualBackupTx(db, taskEntity, manualBackupAdmission{userID: 7, role: tc.role})
			if !errors.Is(err, ErrManualBackupAdmissionUnavailable) || !errors.Is(err, cause) {
				t.Fatalf("error=%v, want admission sentinel and original cause", err)
			}
		})
	}
}

func TestManualBackupAdmissionAcceptsManagedRclone(t *testing.T) {
	for _, mode := range []string{"versioned_prefix", "native_object_versions"} {
		t.Run(mode, func(t *testing.T) {
			db := openManagerTestDB(t)
			taskEntity := seedTaskForManagerTest(t, db)
			config := `{"version":1,"publication_mode":"` + mode + `"}`
			if err := db.Model(&taskEntity).Updates(map[string]interface{}{"executor_type": "rclone", "executor_config": config, "rsync_target": ""}).Error; err != nil {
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
			id, err := manager.TriggerManualBackup(context.Background(), taskEntity.ID, 1, "admin")
			if err != nil || id == 0 {
				t.Fatalf("run=%d err=%v", id, err)
			}
			var run model.TaskRun
			if err := db.First(&run, id).Error; err != nil || !run.ManualBackupOnly {
				t.Fatalf("run=%+v err=%v", run, err)
			}
		})
	}
}
