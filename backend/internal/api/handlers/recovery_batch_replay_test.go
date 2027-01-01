package handlers

import (
	"encoding/json"
	"github.com/gin-gonic/gin"
	"net/http/httptest"
	"strings"
	"testing"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/task"
)

func TestRecoveryBatchDirectoryOnlyReason(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/", nil)
	respondGuidedRecoveryError(c, recovery.ErrEmptyRecoveryTree)
	var reply struct {
		Data struct {
			Reason struct {
				Code string `json:"code"`
			} `json:"reason"`
		} `json:"data"`
	}
	if w.Code != 409 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Data.Reason.Code != "empty_recovery_tree" {
		t.Fatalf("wrong empty tree response: %s", w.Body.String())
	}
}
func TestRecoveryFollowupInterleavedReceipt(t *testing.T) {
	db := openAlertHandlerTestDB(t)
	if err := db.AutoMigrate(&task.RecoveryFollowup{}); err != nil {
		t.Fatal(err)
	}
	job := strings.Repeat("f", 32)
	h := NewRecoveryBatchHandler(db, nil, nil)
	check := func(owner uint, action string, read bool, status int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/", nil)
		handled := h.respondExistingFollowup(c, owner, job, action, read, false)
		if handled != (status != 0) {
			t.Fatalf("handled=%t", handled)
		}
		if status == 0 {
			return
		}
		if w.Code != status {
			t.Fatalf("status %d", w.Code)
		}
		if status == 200 {
			var envelope struct {
				Data task.RecoveryFollowupView `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.Data.Action != want || want == "migrate" && (!envelope.Data.Replay || envelope.Data.TaskID != 8 || !envelope.Data.SchedulePending) {
				t.Fatalf("receipt %+v", envelope.Data)
			}
		}
	}
	check(1, "migrate", false, 0, "")
	if err := db.Create(&task.RecoveryFollowup{JobID: job, RequesterID: 1, SourceTaskID: 4, TaskID: 8, Action: "migrate"}).Error; err != nil {
		t.Fatal(err)
	}
	check(1, "migrate", false, 200, "migrate")
	check(1, "create", false, 409, "")
	check(1, "", true, 200, "migrate")
	check(2, "", true, 200, "unconfirmed")
}
