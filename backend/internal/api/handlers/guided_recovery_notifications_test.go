package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func TestGuidedNotificationsEmptyWithoutRecoveryQueries(t *testing.T) {
	db := openAlertHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(middleware.CtxUserID, uint(1)); c.Next() })
	router.GET("/api/v1/recovery-jobs/notifications", NewAlertHandler(db).GuidedRecoveryNotifications)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/recovery-jobs/notifications", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"unread_count":0`) || !strings.Contains(response.Body.String(), `"items":[]`) {
		t.Fatalf("empty notifications: %d %s", response.Code, response.Body.String())
	}
}

func TestGuidedNotificationsMoreThanOneQueryBatch(t *testing.T) {
	db := openAlertHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, plan_id TEXT, state TEXT)`,
		`CREATE TABLE backup_asset_recovery_plans (id TEXT PRIMARY KEY, requester_id INTEGER, endpoint TEXT)`,
		`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT PRIMARY KEY, requester_id INTEGER, phase TEXT, published_at DATETIME, launch_manifest_digest TEXT, intent_digest TEXT, encrypted_execution_receipts TEXT)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		for i := range 401 {
			jobID, planID := fmt.Sprintf("%032x", i+1), fmt.Sprintf("%032x", i+1000)
			if err := tx.Exec(`INSERT INTO backup_asset_recovery_plans VALUES (?, 1, ?)`, planID, "/api/v1/recovery-plans/guided").Error; err != nil {
				return err
			}
			if err := tx.Exec(`INSERT INTO backup_asset_recovery_jobs VALUES (?, ?, 'succeeded')`, jobID, planID).Error; err != nil {
				return err
			}
			if err := tx.Exec(`INSERT INTO backup_asset_recovery_deliveries VALUES (?, 1, 'succeeded', NULL, '', '', '')`, jobID).Error; err != nil {
				return err
			}
			if err := tx.Create(&model.Alert{NodeID: 0, NodeName: "", Severity: "warning", Status: "resolved", ErrorCode: alerting.GuidedRecoveryNotificationCode(jobID), Message: "generic", Tags: "[]", TriggeredAt: time.Now()}).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(middleware.CtxUserID, uint(1)); c.Next() })
	router.GET("/api/v1/recovery-jobs/notifications", NewAlertHandler(db).GuidedRecoveryNotifications)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/recovery-jobs/notifications", nil))
	var result struct {
		Data guidedRecoveryNotificationsResponse `json:"data"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Data.UnreadCount != 401 || len(result.Data.Items) != 401 {
		t.Fatalf("batched notifications: status=%d count=%d items=%d", response.Code, result.Data.UnreadCount, len(result.Data.Items))
	}
}

func TestGuidedNotificationOutcome(t *testing.T) {
	published := time.Now()
	for _, tc := range []struct {
		row  guidedRecoveryNotificationRow
		want string
	}{
		{guidedRecoveryNotificationRow{State: "succeeded", Phase: "succeeded", LaunchManifestDigest: "launch"}, "success"},
		{guidedRecoveryNotificationRow{State: "succeeded", Phase: "succeeded"}, "files_success"},
		{guidedRecoveryNotificationRow{State: "needs_attention", Phase: "failed", PublishedAt: &published}, "partial"},
		{guidedRecoveryNotificationRow{State: "needs_attention", Phase: "unknown", PublishedAt: &published}, "unknown"},
		{guidedRecoveryNotificationRow{State: "failed", Phase: "failed"}, "failed"},
		{guidedRecoveryNotificationRow{State: "canceled", Phase: "failed"}, "canceled"},
	} {
		if got := guidedNotificationOutcome(tc.row); got != tc.want {
			t.Fatalf("outcome for %+v = %s, want %s", tc.row, got, tc.want)
		}
	}
}

func TestGuidedNotificationExcludedFromSharedTimeline(t *testing.T) {
	db := openAlertHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}, &model.AlertDelivery{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	alerts := []model.Alert{
		{Severity: "warning", Status: "resolved", ErrorCode: alerting.GuidedRecoveryNotificationCode(strings.Repeat("a", 32)), Message: "private", TriggeredAt: now},
		{NodeID: 1, NodeName: "ordinary", Severity: "warning", Status: "open", ErrorCode: "XR-ORDINARY", Message: "ordinary", TriggeredAt: now},
	}
	if err := db.Create(&alerts).Error; err != nil {
		t.Fatal(err)
	}
	for _, alert := range alerts {
		if err := db.Create(&model.AlertDelivery{AlertID: alert.ID, IntegrationID: 1, Status: "failed"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows, err := NewHealthIncidentTimelineHandler(db).recentDeliveryFailures(db, now.Add(-time.Hour), nil, false)
	if err != nil || len(rows) != 1 || rows[0].AlertID != alerts[1].ID {
		t.Fatalf("shared delivery failures: %+v, %v", rows, err)
	}
}

func TestGuidedRecoveryNotificationsOwnerAndRead(t *testing.T) {
	db := openAlertHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, plan_id TEXT, state TEXT, workspace_phase TEXT)`,
		`CREATE TABLE backup_asset_recovery_plans (id TEXT PRIMARY KEY, requester_id INTEGER, endpoint TEXT)`,
		`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT PRIMARY KEY, requester_id INTEGER, phase TEXT, published_at DATETIME, launch_manifest_digest TEXT, intent_digest TEXT, encrypted_execution_receipts TEXT, failure_code TEXT)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	jobID, planID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	if err := db.Exec(`INSERT INTO backup_asset_recovery_plans VALUES (?, 1, ?)`, planID, "/api/v1/recovery-plans/guided").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_jobs VALUES (?, ?, 'succeeded', 'sealed')`, jobID, planID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_deliveries VALUES (?, 1, 'succeeded', ?, '', '', '', '')`, jobID, time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	receipt := model.Alert{NodeID: 0, NodeName: "", Severity: "warning", Status: "resolved", ErrorCode: alerting.GuidedRecoveryNotificationCode(jobID), Message: "generic", Tags: "[]", TriggeredAt: time.Now()}
	if err := db.Create(&receipt).Error; err != nil {
		t.Fatal(err)
	}
	var userID uint = 1
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.CtxUserID, userID)
		c.Set(middleware.CtxRole, "admin")
		c.Next()
	})
	handler := NewAlertHandler(db)
	router.GET("/api/v1/recovery-jobs/notifications", handler.GuidedRecoveryNotifications)
	router.POST("/api/v1/recovery-jobs/:id/notification-read", handler.ReadGuidedRecoveryNotification)
	router.GET("/alerts", handler.List)
	router.GET("/alerts/:id", handler.Get)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		result := httptest.NewRecorder()
		router.ServeHTTP(result, req)
		return result
	}
	var result struct {
		Data struct {
			UnreadCount int                              `json:"unread_count"`
			Items       []guidedRecoveryNotificationItem `json:"items"`
		} `json:"data"`
	}
	got := request(http.MethodGet, "/api/v1/recovery-jobs/notifications", "")
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &result) != nil || result.Data.UnreadCount != 1 || len(result.Data.Items) != 1 || result.Data.Items[0].JobID != jobID || result.Data.Items[0].PlanID != planID || result.Data.Items[0].Outcome != "files_success" {
		t.Fatalf("owner view: %d %s", got.Code, got.Body.String())
	}
	userID = 2
	got = request(http.MethodGet, "/api/v1/recovery-jobs/notifications", "")
	if got.Code != http.StatusOK || strings.Contains(got.Body.String(), jobID) || strings.Contains(got.Body.String(), planID) {
		t.Fatalf("other owner view: %d %s", got.Code, got.Body.String())
	}
	got = request(http.MethodPost, "/api/v1/recovery-jobs/"+jobID+"/notification-read", `{}`)
	if got.Code != http.StatusNotFound {
		t.Fatalf("other owner read: %d %s", got.Code, got.Body.String())
	}
	userID = 1
	for range 2 {
		got = request(http.MethodPost, "/api/v1/recovery-jobs/"+jobID+"/notification-read", `{}`)
		if got.Code != http.StatusOK {
			t.Fatalf("owner read: %d %s", got.Code, got.Body.String())
		}
	}
	got = request(http.MethodGet, "/api/v1/recovery-jobs/notifications", "")
	if got.Code != http.StatusOK || strings.Contains(got.Body.String(), jobID) {
		t.Fatalf("read notice still visible: %d %s", got.Code, got.Body.String())
	}
	got = request(http.MethodGet, "/alerts", "")
	if got.Code != http.StatusOK || strings.Contains(got.Body.String(), receipt.ErrorCode) {
		t.Fatalf("receipt leaked through alerts: %d %s", got.Code, got.Body.String())
	}
}
