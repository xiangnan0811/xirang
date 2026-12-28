package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/api/handlers"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task"
)

func TestProtectedManualTriggerRevisionRouter(t *testing.T) {
	for _, tc := range []struct {
		name, user, query   string
		proof, grant, owned bool
		want                int
		body                string
	}{
		{"admin accepted", "admin", "current", true, true, false, http.StatusAccepted, ""},
		{"operator accepted", "operator", "current", true, true, true, http.StatusAccepted, ""},
		{"no session", "", "current", false, false, false, http.StatusUnauthorized, ""},
		{"viewer", "viewer", "current", false, false, false, http.StatusForbidden, ""},
		{"unowned operator", "operator", "current", false, false, false, http.StatusForbidden, ""},
		{"step up required", "admin", "current", false, false, false, http.StatusForbidden, "STEP_UP_REQUIRED"},
		{"grant required", "admin", "current", true, false, false, http.StatusForbidden, "CREDENTIAL_GRANT_REQUIRED"},
		{"stale", "admin", "1", true, true, false, http.StatusConflict, ""},
		{"empty", "admin", "", false, false, false, http.StatusBadRequest, ""},
		{"noncanonical", "admin", "01", false, false, false, http.StatusBadRequest, ""},
		{"negative", "admin", "-1", false, false, false, http.StatusBadRequest, ""},
		{"overflow", "admin", "9223372036854775808", false, false, false, http.StatusBadRequest, ""},
		{"duplicate", "admin", "1&expected_revision=1", false, false, false, http.StatusBadRequest, ""},
		{"mode backup", "admin", "1&mode=backup", false, false, false, http.StatusBadRequest, ""},
		{"mode empty", "admin", "1&mode=", false, false, false, http.StatusBadRequest, ""},
		{"linked revision", "admin", "1&mode=backup&expected_linked_revision=1", false, false, false, http.StatusBadRequest, ""},
		{"linked revision without mode", "admin", "1&expected_linked_revision=1", false, false, false, http.StatusBadRequest, ""},
		{"zero", "admin", "0", false, false, false, http.StatusBadRequest, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newEmergencyBackupRouterFixture(t)
			node := seedEmergencyBackupNode(t, fixture.db, 100)
			taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
			if err := fixture.db.Model(&taskEntity).Updates(map[string]any{"executor_type": "command", "command": "echo protected"}).Error; err != nil {
				t.Fatal(err)
			}
			if err := fixture.db.First(&taskEntity, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			if tc.owned {
				if err := fixture.db.Create(&model.NodeOwner{NodeID: node.ID, UserID: fixture.users[tc.user].ID}).Error; err != nil {
					t.Fatal(err)
				}
			}
			proof := ""
			if tc.proof {
				proof = generateEmergencyBackupProof(t, fixture, tc.user, auth.StepUpActionTaskManualTrigger)
			}
			if tc.grant {
				seedEmergencyBackupGrant(t, fixture.db, fixture.users[tc.user], taskEntity.ID, handlers.CredentialGrantActionTaskManualTrigger, sshutil.PurposeTaskCommand, handlers.CredentialGrantStatusActive, time.Now().UTC().Add(10*time.Minute))
			}
			revision := tc.query
			if revision == "current" {
				revision = task.TaskRevision(taskEntity)
			}
			resp := manualBackupTriggerRequest(t, fixture, taskEntity.ID, "?expected_revision="+revision, fixture.tokens[tc.user], proof)
			if resp.Code != tc.want || (tc.body != "" && !strings.Contains(resp.Body.String(), tc.body)) {
				t.Fatalf("status=%d want=%d body=%s", resp.Code, tc.want, resp.Body.String())
			}
			if tc.want != http.StatusAccepted {
				assertNoEmergencyBackupExecution(t, fixture, taskEntity.ID)
				return
			}
			var run model.TaskRun
			if err := fixture.db.Where("task_id = ?", taskEntity.ID).First(&run).Error; err != nil || run.ManualBackupOnly || run.TriggerType != "manual" {
				t.Fatalf("protected run=%+v err=%v", run, err)
			}
		})
	}
}

func TestManualTriggerRejectsMalformedQueryBeforeAdmission(t *testing.T) {
	for _, raw := range []string{"mode=backup&expected_linked_revision=%zz", "mode=%zz&expected_linked_revision=1", "mode=backup&other=%zz", "expected_revision=%zz", "mode=backup;expected_linked_revision=1"} {
		t.Run(raw, func(t *testing.T) {
			fixture := manualBackupRouterFixture(t)
			node := seedEmergencyBackupNode(t, fixture.db, 100)
			taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
			req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tasks/%d/trigger", taskEntity.ID), nil)
			req.URL.RawQuery = raw
			req.Header.Set("Authorization", "Bearer "+fixture.tokens["admin"])
			resp := httptest.NewRecorder()
			fixture.router.ServeHTTP(resp, req)
			if resp.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertNoEmergencyBackupExecution(t, fixture, taskEntity.ID)
		})
	}
}
