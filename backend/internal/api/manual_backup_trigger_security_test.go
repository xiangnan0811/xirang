package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/api/handlers"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task"

	"gorm.io/gorm"
)

func manualBackupRouterFixture(t *testing.T) *emergencyBackupRouterFixture {
	t.Helper()
	fixture := newEmergencyBackupRouterFixture(t)
	if err := fixture.db.AutoMigrate(&model.SSHKey{}, &model.RecoveryPoint{}, &model.BatchCommand{}, &model.BatchCommandDispatch{}, &model.BatchCommandRunEvidence{}); err != nil {
		t.Fatalf("migrate manual backup fixtures: %v", err)
	}
	if err := fixture.db.Model(&model.User{}).Where("id IN ?", []uint{fixture.users["admin"].ID, fixture.users["operator"].ID}).Update("totp_enabled", false).Error; err != nil {
		t.Fatalf("disable TOTP for fixture users: %v", err)
	}
	return fixture
}

func manualBackupTriggerRequest(t *testing.T, fixture *emergencyBackupRouterFixture, taskID uint, query, token, proof string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tasks/%d/trigger%s", taskID, query), nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if proof != "" {
		req.Header.Set(handlers.StepUpHeaderName, proof)
	}
	resp := httptest.NewRecorder()
	fixture.router.ServeHTTP(resp, req)
	return resp
}

func assertManualBackupStepUpChallenge(t *testing.T, resp *httptest.ResponseRecorder) {
	t.Helper()
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			ErrorCode       string `json:"error_code"`
			ProofTTLSeconds int    `json:"proof_ttl_seconds"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode challenge: %v, body=%s", err, resp.Body.String())
	}
	if resp.Code != http.StatusForbidden || payload.Code != http.StatusForbidden || payload.Message != "需要二次验证" || payload.Data.ErrorCode != "STEP_UP_REQUIRED" || payload.Data.ProofTTLSeconds != 300 {
		t.Fatalf("unexpected challenge: status=%d body=%s", resp.Code, resp.Body.String())
	}
}

func TestManualBackupTriggerRouterAuthenticationAndOwnership(t *testing.T) {
	tests := []struct {
		name  string
		user  string
		owned bool
		want  int
	}{
		{name: "admin_without_totp", user: "admin", want: http.StatusAccepted},
		{name: "owned_operator_without_totp", user: "operator", owned: true, want: http.StatusAccepted},
		{name: "viewer", user: "viewer", want: http.StatusForbidden},
		{name: "unowned_operator", user: "operator", want: http.StatusForbidden},
		{name: "no_session", want: http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := manualBackupRouterFixture(t)
			node := seedEmergencyBackupNode(t, fixture.db, 100)
			taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
			if err := fixture.db.Model(&taskEntity).Updates(map[string]any{"rsync_source": "/source", "rsync_target": "/target"}).Error; err != nil {
				t.Fatal(err)
			}
			if tc.owned {
				if err := fixture.db.Create(&model.NodeOwner{NodeID: node.ID, UserID: fixture.users[tc.user].ID}).Error; err != nil {
					t.Fatalf("create node ownership: %v", err)
				}
			}
			resp := manualBackupTriggerRequest(t, fixture, taskEntity.ID, "?mode=backup", fixture.tokens[tc.user], "")
			if resp.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", resp.Code, tc.want, resp.Body.String())
			}
			if tc.want != http.StatusAccepted {
				assertNoEmergencyBackupExecution(t, fixture, taskEntity.ID)
				return
			}
			var payload struct {
				Code int `json:"code"`
				Data struct {
					Message string `json:"message"`
					RunID   uint   `json:"run_id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil || payload.Code != http.StatusAccepted || payload.Data.Message != "triggered" || payload.Data.RunID == 0 {
				t.Fatalf("invalid accepted response: %v body=%s", err, resp.Body.String())
			}
			var run model.TaskRun
			if err := fixture.db.First(&run, payload.Data.RunID).Error; err != nil || run.TaskID != taskEntity.ID || !run.ManualBackupOnly {
				t.Fatalf("run %d is not restricted to task %d: %+v err=%v", payload.Data.RunID, taskEntity.ID, run, err)
			}
		})
	}
}

func TestManualBackupTriggerRouterManagedRclone(t *testing.T) {
	for _, mode := range []backupasset.TaskPublicationMode{
		backupasset.PublicationVersionedPrefix,
		backupasset.PublicationNativeObjectVersions,
	} {
		t.Run(string(mode), func(t *testing.T) {
			fixture := manualBackupRouterFixture(t)
			node := seedEmergencyBackupNode(t, fixture.db, 100)
			taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
			// Activation moves the target into the managed binding and leaves only
			// the versioned publication configuration on the Task.
			if err := fixture.db.Model(&taskEntity).Updates(map[string]any{
				"executor_type":   "rclone",
				"rsync_source":    "/source",
				"rsync_target":    "",
				"executor_config": fmt.Sprintf(`{"version":1,"publication_mode":%q}`, mode),
			}).Error; err != nil {
				t.Fatal(err)
			}
			resp := manualBackupTriggerRequest(t, fixture, taskEntity.ID, "?mode=backup", fixture.tokens["admin"], "")
			var payload struct {
				Data struct {
					RunID uint `json:"run_id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil || resp.Code != http.StatusAccepted || payload.Data.RunID == 0 {
				t.Fatalf("managed Rclone trigger: status=%d body=%s err=%v", resp.Code, resp.Body.String(), err)
			}
			var run model.TaskRun
			if err := fixture.db.First(&run, payload.Data.RunID).Error; err != nil || run.TaskID != taskEntity.ID || !run.ManualBackupOnly {
				t.Fatalf("managed Rclone run not restricted: %+v err=%v", run, err)
			}
			var grants int64
			if err := fixture.db.Model(&model.CredentialAccessGrant{}).Count(&grants).Error; err != nil || grants != 0 {
				t.Fatalf("expected no credential grants: count=%d err=%v", grants, err)
			}
		})
	}
}

func TestManualBackupTriggerRouterAdmissionQueryFailureIsSafe(t *testing.T) {
	fixture := manualBackupRouterFixture(t)
	node := seedEmergencyBackupNode(t, fixture.db, 100)
	taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
	if err := fixture.db.Model(&taskEntity).Updates(map[string]any{"rsync_source": "/source", "rsync_target": "/target"}).Error; err != nil {
		t.Fatal(err)
	}
	const privateError = "FAKE_PRIVATE_ADMISSION_QUERY_ERROR"
	const callback = "test:manual_backup_admission_query_failure"
	queryFailed := false
	if err := fixture.db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "tasks" && strings.Contains(tx.Statement.SQL.String(), "depends_on_task_id") {
			queryFailed = true
			_ = tx.AddError(errors.New(privateError))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fixture.db.Callback().Query().Remove(callback) })
	resp := manualBackupTriggerRequest(t, fixture, taskEntity.ID, "?mode=backup", fixture.tokens["admin"], "")
	if !queryFailed || resp.Code != http.StatusInternalServerError || strings.Contains(resp.Body.String(), privateError) {
		t.Fatalf("admission failure was not safely handled: queryFailed=%t status=%d body=%s", queryFailed, resp.Code, resp.Body.String())
	}
	var event model.CredentialAuditEvent
	if err := fixture.db.Where("action = ? AND task_id = ?", "task.manual_trigger", taskEntity.ID).Last(&event).Error; err != nil {
		t.Fatalf("load credential audit: %v", err)
	}
	if event.Outcome != "failure" || event.ErrorMessage != task.ErrManualBackupAdmissionUnavailable.Error() || strings.Contains(event.Metadata, privateError) {
		t.Fatalf("unsafe admission audit: %+v", event)
	}
	assertNoEmergencyBackupExecution(t, fixture, taskEntity.ID)
}

func TestManualBackupTriggerRouterChallengesProtectedTasks(t *testing.T) {
	for _, kind := range []string{"command", "pre_hook", "post_hook", "upstream_dependency", "downstream_dependency"} {
		t.Run(kind, func(t *testing.T) {
			fixture := manualBackupRouterFixture(t)
			node := seedEmergencyBackupNode(t, fixture.db, 100)
			taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
			if err := fixture.db.Model(&taskEntity).Updates(map[string]any{"rsync_source": "/source", "rsync_target": "/target"}).Error; err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "command":
				if err := fixture.db.Model(&taskEntity).Updates(map[string]any{"executor_type": "command", "command": "echo protected"}).Error; err != nil {
					t.Fatal(err)
				}
			case "pre_hook", "post_hook":
				policy := model.Policy{Name: "protected-hook", SourcePath: "/source", TargetPath: "/target", CronSpec: "0 * * * *", Enabled: true}
				if kind == "pre_hook" {
					policy.PreHook = "echo protected"
				} else {
					policy.PostHook = "echo protected"
				}
				if err := fixture.db.Create(&policy).Error; err != nil {
					t.Fatal(err)
				}
				if err := fixture.db.Model(&taskEntity).Update("policy_id", policy.ID).Error; err != nil {
					t.Fatal(err)
				}
			case "upstream_dependency":
				upstream := seedEmergencyBackupTask(t, fixture.db, 501, node.ID, true)
				if err := fixture.db.Model(&taskEntity).Update("depends_on_task_id", upstream.ID).Error; err != nil {
					t.Fatal(err)
				}
			case "downstream_dependency":
				downstream := seedEmergencyBackupTask(t, fixture.db, 501, node.ID, true)
				if err := fixture.db.Model(&downstream).Update("depends_on_task_id", taskEntity.ID).Error; err != nil {
					t.Fatal(err)
				}
			}
			resp := manualBackupTriggerRequest(t, fixture, taskEntity.ID, "?mode=backup", fixture.tokens["admin"], "")
			if kind == "upstream_dependency" {
				if resp.Code != http.StatusBadRequest || !strings.Contains(resp.Body.String(), "请从链头节点触发") {
					t.Fatalf("dependent child should be rejected: status=%d body=%s", resp.Code, resp.Body.String())
				}
			} else {
				assertManualBackupStepUpChallenge(t, resp)
			}
			assertNoEmergencyBackupExecution(t, fixture, taskEntity.ID, 501)
		})
	}
}

func TestManualBackupTriggerRouterPreservesProtectedModes(t *testing.T) {
	for _, query := range []string{"", "?mode=", "?mode=unknown", "?mode=BACKUP", "?mode=unknown&mode=backup"} {
		t.Run(query, func(t *testing.T) {
			fixture := newEmergencyBackupRouterFixture(t)
			node := seedEmergencyBackupNode(t, fixture.db, 100)
			taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
			resp := manualBackupTriggerRequest(t, fixture, taskEntity.ID, query, fixture.tokens["admin"], "")
			assertManualBackupStepUpChallenge(t, resp)
			proof := generateEmergencyBackupProof(t, fixture, "admin", auth.StepUpActionTaskManualTrigger)
			resp = manualBackupTriggerRequest(t, fixture, taskEntity.ID, query, fixture.tokens["admin"], proof)
			if resp.Code != http.StatusForbidden || !strings.Contains(resp.Body.String(), "CREDENTIAL_GRANT_REQUIRED") {
				t.Fatalf("missing grant should be rejected: status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertNoEmergencyBackupExecution(t, fixture, taskEntity.ID)
		})
	}
}

func TestManualBackupTriggerDoesNotRelaxEmergencyRoute(t *testing.T) {
	fixture := newEmergencyBackupRouterFixture(t)
	node := seedEmergencyBackupNode(t, fixture.db, 100)
	taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/nodes/%d/emergency-backup?mode=backup", node.ID), nil)
	req.Header.Set("Authorization", "Bearer "+fixture.tokens["admin"])
	resp := httptest.NewRecorder()
	fixture.router.ServeHTTP(resp, req)
	assertManualBackupStepUpChallenge(t, resp)
	assertNoEmergencyBackupExecution(t, fixture, taskEntity.ID)
}

func TestManualBackupTriggerRouterProtectedFallback(t *testing.T) {
	fixture := manualBackupRouterFixture(t)
	node := seedEmergencyBackupNode(t, fixture.db, 100)
	taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
	if err := fixture.db.Model(&taskEntity).Updates(map[string]any{"executor_type": "local", "command": "echo protected"}).Error; err != nil {
		t.Fatal(err)
	}
	resp := manualBackupTriggerRequest(t, fixture, taskEntity.ID, "?mode=backup", fixture.tokens["admin"], "")
	assertManualBackupStepUpChallenge(t, resp)
	assertNoEmergencyBackupExecution(t, fixture, taskEntity.ID)
	if err := fixture.db.Model(&model.User{}).Where("id = ?", fixture.users["admin"].ID).Update("totp_enabled", true).Error; err != nil {
		t.Fatalf("enable TOTP for protected fallback: %v", err)
	}

	proof := generateEmergencyBackupProof(t, fixture, "admin", auth.StepUpActionTaskManualTrigger)
	seedEmergencyBackupGrant(t, fixture.db, fixture.users["admin"], taskEntity.ID,
		handlers.CredentialGrantActionTaskManualTrigger, sshutil.PurposeTaskCommand,
		handlers.CredentialGrantStatusActive, time.Now().UTC().Add(10*time.Minute))
	resp = manualBackupTriggerRequest(t, fixture, taskEntity.ID, "", fixture.tokens["admin"], proof)
	if resp.Code != http.StatusAccepted {
		t.Fatalf("protected fallback status=%d body=%s", resp.Code, resp.Body.String())
	}
	if count := countTaskRuns(t, fixture.db, taskEntity.ID); count != 1 {
		t.Fatalf("protected fallback created %d task runs, want 1", count)
	}
}
