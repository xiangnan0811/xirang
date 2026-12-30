package handlers

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"xirang/backend/internal/backuphealth"
	"xirang/backend/internal/model"
)

func TestBackupHealthTrendAndRecentExecutions(t *testing.T) {
	db := openBackupHealthTestDB(t)
	migrateBackupHealthTables(t, db)
	now := time.Date(2026, 5, 17, 12, 0, 0, 0, time.UTC)
	nodes := []model.Node{
		{Name: "owned", Host: "owned", Port: 22, Username: "root", AuthType: "password", BackupDir: "owned"},
		{Name: "other", Host: "other", Port: 22, Username: "root", AuthType: "password", BackupDir: "other"},
	}
	for i := range nodes {
		if err := db.Create(&nodes[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	user := model.User{Username: "health-executions", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY", Role: "operator"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: user.ID, NodeID: nodes[0].ID}).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "monthly", NodeID: nodes[0].ID, ExecutorType: "rsync", Status: "success"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	started := now.Add(-2 * time.Hour)
	finished := now.Add(-time.Hour)
	failed := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: nodes[0].ID, ExecutorTypeSnapshot: "rsync", TriggerType: "cron", Status: "failed", StartedAt: &started, FinishedAt: &finished, DurationMs: 3600000, CreatedAt: started}
	if err := db.Create(&failed).Error; err != nil {
		t.Fatal(err)
	}
	// A pending reservation is an attempt in the trend, but not an execution.
	pending := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: nodes[0].ID, ExecutorTypeSnapshot: "rsync", Status: "pending", CreatedAt: now.Add(-time.Minute)}
	if err := db.Create(&pending).Error; err != nil {
		t.Fatal(err)
	}
	// A task previously executed on another node and then moved to the owned node.
	migrated := model.Task{Name: "migrated", NodeID: nodes[1].ID, ExecutorType: "rsync", Status: "failed"}
	if err := db.Create(&migrated).Error; err != nil {
		t.Fatal(err)
	}
	otherStart := now.Add(-30 * time.Minute)
	other := model.TaskRun{TaskID: migrated.ID, NodeIDSnapshot: nodes[1].ID, ExecutorTypeSnapshot: "rsync", Status: "failed", StartedAt: &otherStart, CreatedAt: otherStart}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&migrated).Update("node_id", nodes[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	oldSuccess := now.AddDate(0, 0, -20)
	addBackupHealthFact(t, db, nodes[0].ID, oldSuccess)

	resp, result := callBackupHealthAt(t, db, "operator", user.ID, func() time.Time { return now })
	if resp.Code != http.StatusOK {
		t.Fatalf("status %d: %s", resp.Code, resp.Body.String())
	}
	if len(result.Data.Trend) != 7 {
		t.Fatalf("trend: %+v", result.Data.Trend)
	}
	if result.Data.Trend[0].SuccessRate != nil {
		t.Fatalf("no sample must be null: %+v", result.Data.Trend[0])
	}
	today := result.Data.Trend[6]
	if today.Total != 2 || today.Success != 0 || today.Failed != 1 || today.SuccessRate == nil || *today.SuccessRate != 0 {
		t.Fatalf("sampled zero must be distinct from missing; pending is not failure: %+v", today)
	}
	if len(result.Data.RecentRuns) != 1 || result.Data.RecentRuns[0].ID != failed.ID || result.Data.RecentRuns[0].Status != "failed" || result.Data.RecentRuns[0].FinishedAt == nil || result.Data.RecentRuns[0].DurationMs == nil || *result.Data.RecentRuns[0].DurationMs != 3600000 {
		t.Fatalf("recent execution must reflect run, not current task: %+v", result.Data.RecentRuns)
	}
	if len(result.Data.StaleNodes) != 1 || result.Data.StaleNodes[0].LastBackupAt == nil || !result.Data.StaleNodes[0].LastBackupAt.Equal(oldSuccess) {
		t.Fatalf("fixed threshold must report verified backup age independently of monthly schedule: %+v", result.Data.StaleNodes)
	}
}

func TestBackupHealthComposedRetry(t *testing.T) {
	db := openBackupHealthTestDB(t)
	migrateBackupHealthTables(t, db)
	now := time.Date(2026, 5, 17, 12, 0, 0, 0, time.UTC)
	node := model.Node{Name: "multi", Host: "multi", Port: 22, Username: "root", AuthType: "password", BackupDir: "multi"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "multi", NodeID: node.ID, ExecutorType: "composed"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	var ids []uint
	for i, trigger := range []string{"manual", "cron", "retry", "restore", "drill"} {
		started := now.Add(time.Duration(i-5) * time.Hour)
		finished := started.Add(time.Minute)
		run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: node.ID, ExecutorTypeSnapshot: task.ExecutorType, TriggerType: trigger, Status: "failed", StartedAt: &started, FinishedAt: &finished, CreatedAt: started}
		if trigger == "manual" || trigger == "retry" {
			run.Status = "success"
		}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		ids = append(ids, run.ID)
		if run.Status == "success" {
			if err := backuphealth.RecordManagedCommitted(t.Context(), db, backuphealth.ManagedCommittedInput{
				TaskID: task.ID, TaskRunID: run.ID, NodeID: node.ID, ExecutorType: "rsync",
				RecoveryPointID: fmt.Sprintf("%032x", run.ID), CommittedAt: finished,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	resp, result := callBackupHealthAt(t, db, "admin", 1, func() time.Time { return now })
	if resp.Code != http.StatusOK || len(result.Data.Trend) != 7 {
		t.Fatalf("status %d: %s", resp.Code, resp.Body.String())
	}
	day := result.Data.Trend[6]
	if day.Total != 3 || day.Success != 2 || day.Failed != 1 || day.SuccessRate == nil || *day.SuccessRate != 200.0/3 {
		t.Fatalf("wrong composed trend: %+v", day)
	}
	runs := result.Data.RecentRuns
	if len(runs) != 3 || runs[0].ID != ids[2] || runs[1].ID != ids[1] || runs[2].ID != ids[0] || runs[1].Status != "failed" {
		t.Fatalf("wrong composed history: %+v", runs)
	}
}

func TestBackupConfidenceComposedFailureIsOnlyABackupAttempt(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	_, _, task := seedConfidencePolicy(t, db, "composed-failure")
	if err := db.Model(&task).Update("executor_type", "composed").Error; err != nil {
		t.Fatal(err)
	}
	addRun(t, db, task.ID, "failed", "manual", time.Now().UTC().Add(-time.Hour), "none")
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
		t.Fatalf("status %d: %s", resp.Code, resp.Body.String())
	}
	codes := reasonCodes(result.Data.Items[0])
	if !codes["recent_backup_failed"] || codes["recent_run_failed"] {
		t.Fatalf("composed failure must only count as a backup attempt: %v", codes)
	}
}

func TestBackupConfidenceOperatorExcludesMigratedRunEvidence(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	_, owned, task := seedConfidencePolicy(t, db, "migrated-confidence")
	other := model.Node{Name: "old-node", Host: "old-node", Port: 22, Username: "root", AuthType: "password", BackupDir: "old-node"}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "migrated-operator", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY", Role: "operator"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: user.ID, NodeID: owned.ID}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	started := now.Add(-time.Hour)
	if err := db.Model(&task).Update("node_id", other.ID).Error; err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: other.ID, ExecutorTypeSnapshot: "rsync", Status: "failed", StartedAt: &started, FinishedAt: &now, CreatedAt: started}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	fact := model.BackupCompletion{TaskID: &task.ID, TaskRunID: &run.ID, NodeID: other.ID, ExecutorType: "rsync", FactKind: model.BackupCompletionKindLegacyTransferCompleted, EvidenceStatus: model.BackupCompletionEvidenceVerified, CompletedAt: now}
	if err := db.Create(&fact).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Update("node_id", owned.ID).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidenceWithUser(t, db, "operator", user.ID)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
		t.Fatalf("status %d: %s", resp.Code, resp.Body.String())
	}
	item := result.Data.Items[0]
	if !reasonCodes(item)["no_successful_backup"] || reasonCodes(item)["recent_backup_failed"] {
		t.Fatalf("unowned historical evidence leaked: %+v", item)
	}
	for _, evidence := range item.Evidence {
		if evidence.TaskRunID == run.ID {
			t.Fatalf("unowned execution leaked: %+v", evidence)
		}
	}
}

func TestBackupConfidenceSeparatesAttemptAndCompletionTimes(t *testing.T) {
	now := time.Date(2026, 5, 17, 12, 0, 0, 0, time.UTC)
	completed := now.Add(-20 * 24 * time.Hour)
	failed := now.Add(-time.Hour)
	run := model.TaskRun{ID: 12, TaskID: 7, Status: "failed", FinishedAt: &failed}
	completion := model.BackupCompletion{CompletedAt: completed, FactKind: model.BackupCompletionKindLegacyTransferCompleted}
	item := buildBackupConfidenceItem(now, confidencePolicyContext{Policy: model.Policy{ID: 1, CronSpec: "0 0 1 * *"}, Tasks: []model.Task{{ID: 7}}, LatestBackupRun: &run, LatestCompletion: &completion})
	var attemptAt, backupAt *time.Time
	for _, evidence := range item.Evidence {
		switch evidence.Type {
		case "backup_attempt":
			attemptAt = evidence.ObservedAt
		case "backup":
			backupAt = evidence.ObservedAt
		}
	}
	if attemptAt == nil || !attemptAt.Equal(failed) || backupAt == nil || !backupAt.Equal(completed) {
		t.Fatalf("attempt and verified completion must retain separate times: %+v", item.Evidence)
	}
	foundMissingDrill := false
	for _, reason := range item.Reasons {
		if reason.Code == "drill_missing" {
			foundMissingDrill = true
		}
	}
	if !foundMissingDrill {
		t.Fatalf("missing production drill must not be healthy: %+v", item)
	}
}

func TestBackupHealthConsecutiveFailuresAndLatestAttempt(t *testing.T) {
	db := openBackupHealthTestDB(t)
	migrateBackupHealthTables(t, db)
	policy := model.Policy{Name: "failure-streak", SourcePath: "/src", TargetPath: "/dst", CronSpec: "0 0 1 * *", Enabled: true}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "failure-streak-task", NodeID: 1, PolicyID: &policy.ID, ExecutorType: "rsync"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 17, 12, 0, 0, 0, time.UTC)
	for i := range 4 {
		finished := now.Add(-time.Duration(i) * time.Hour)
		run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, ExecutorTypeSnapshot: "rsync", Status: "failed", FinishedAt: &finished, CreatedAt: finished}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
	}
	resp, result := callBackupHealthAt(t, db, "admin", 1, func() time.Time { return now })
	if resp.Code != http.StatusOK || len(result.Data.DegradedPolicies) != 1 {
		t.Fatalf("status %d: %s", resp.Code, resp.Body.String())
	}
	degraded := result.Data.DegradedPolicies[0]
	if degraded.ConsecutiveFailures != 4 || degraded.LastFailedAt == nil || !degraded.LastFailedAt.Equal(now) {
		t.Fatalf("wrong failure streak: %+v", degraded)
	}
	// Equal creation timestamps resolve by run ID, matching the incident timeline.
	success := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, ExecutorTypeSnapshot: "rsync", Status: "success", CreatedAt: now}
	if err := db.Create(&success).Error; err != nil {
		t.Fatal(err)
	}
	addBackupHealthRunFact(t, db, success)
	resp, result = callBackupHealthAt(t, db, "admin", 1, func() time.Time { return now })
	if resp.Code != http.StatusOK || len(result.Data.DegradedPolicies) != 0 {
		t.Fatalf("newer verified attempt must clear failure streak: %s", resp.Body.String())
	}
}
