package api

import (
	"net/http"
	"testing"
	"time"

	"xirang/backend/internal/api/handlers"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task"
)

func TestProtectedManualTriggerPolicyRevisionRouter(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy string
		query  func(string, string) string
		want   int
	}{
		{"matching", "enabled", func(r, p string) string { return "?expected_revision=" + r + "&expected_policy_revision=" + p }, http.StatusAccepted},
		{"stale", "enabled", func(r, p string) string { return "?expected_revision=" + r + "&expected_policy_revision=1" }, http.StatusConflict},
		{"missing revision", "enabled", func(r, p string) string { return "?expected_revision=" + r }, http.StatusConflict},
		{"disabled policy", "disabled", func(r, p string) string { return "?expected_revision=" + r + "&expected_policy_revision=" + p }, http.StatusConflict},
		{"missing policy", "missing", func(r, p string) string { return "?expected_revision=" + r + "&expected_policy_revision=" + p }, http.StatusConflict},
		{"policy supplied without policy", "none", func(r, p string) string { return "?expected_revision=" + r + "&expected_policy_revision=1" }, http.StatusConflict},
		{"empty", "enabled", func(r, p string) string { return "?expected_revision=" + r + "&expected_policy_revision=" }, http.StatusBadRequest},
		{"noncanonical", "enabled", func(r, p string) string { return "?expected_revision=" + r + "&expected_policy_revision=0" + p }, http.StatusBadRequest},
		{"zero", "enabled", func(r, p string) string { return "?expected_revision=" + r + "&expected_policy_revision=0" }, http.StatusBadRequest},
		{"overflow", "enabled", func(r, p string) string {
			return "?expected_revision=" + r + "&expected_policy_revision=9223372036854775808"
		}, http.StatusBadRequest},
		{"duplicate", "enabled", func(r, p string) string {
			return "?expected_revision=" + r + "&expected_policy_revision=" + p + "&expected_policy_revision=" + p
		}, http.StatusBadRequest},
		{"without task revision", "enabled", func(r, p string) string { return "?expected_policy_revision=" + p }, http.StatusBadRequest},
		{"with mode", "enabled", func(r, p string) string {
			return "?expected_revision=" + r + "&expected_policy_revision=" + p + "&mode=backup"
		}, http.StatusBadRequest},
		{"with linked revision", "enabled", func(r, p string) string {
			return "?expected_revision=" + r + "&expected_policy_revision=" + p + "&mode=backup&expected_linked_revision=" + r
		}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newEmergencyBackupRouterFixture(t)
			node := seedEmergencyBackupNode(t, fixture.db, 100)
			taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
			if err := fixture.db.Model(&taskEntity).Updates(map[string]any{"executor_type": "command", "command": "echo protected"}).Error; err != nil {
				t.Fatal(err)
			}
			policy := model.Policy{Name: "policy revision", Enabled: true}
			if err := fixture.db.Create(&policy).Error; err != nil {
				t.Fatal(err)
			}
			if tc.policy != "none" {
				policyID := policy.ID
				if tc.policy == "missing" {
					policyID += 999
				}
				if err := fixture.db.Model(&taskEntity).Update("policy_id", policyID).Error; err != nil {
					t.Fatal(err)
				}
			}
			if tc.policy == "disabled" {
				if err := fixture.db.Model(&policy).Update("enabled", false).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := fixture.db.First(&taskEntity, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := fixture.db.First(&policy, policy.ID).Error; err != nil {
				t.Fatal(err)
			}
			proof := generateEmergencyBackupProof(t, fixture, "admin", auth.StepUpActionTaskManualTrigger)
			seedEmergencyBackupGrant(t, fixture.db, fixture.users["admin"], taskEntity.ID, handlers.CredentialGrantActionTaskManualTrigger, sshutil.PurposeTaskCommand, handlers.CredentialGrantStatusActive, time.Now().UTC().Add(10*time.Minute))
			resp := manualBackupTriggerRequest(t, fixture, taskEntity.ID, tc.query(task.TaskRevision(taskEntity), task.PolicyRevision(policy)), fixture.tokens["admin"], proof)
			if resp.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", resp.Code, tc.want, resp.Body.String())
			}
			if tc.want != http.StatusAccepted {
				assertNoEmergencyBackupExecution(t, fixture, taskEntity.ID)
				return
			}
			var run model.TaskRun
			if err := fixture.db.Where("task_id = ?", taskEntity.ID).First(&run).Error; err != nil || run.ManualBackupOnly {
				t.Fatalf("run=%+v err=%v", run, err)
			}
		})
	}
}
