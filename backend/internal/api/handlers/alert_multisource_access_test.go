package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func TestAlertMultisourceOwnershipSQLite(t *testing.T) {
	exerciseAlertMultisourceOwnership(t, openAlertHandlerTestDB(t))
}

func TestAlertMultisourceOwnershipPostgres(t *testing.T) {
	exerciseAlertMultisourceOwnership(t, openR306DB(t, "postgres"))
}

func exerciseAlertMultisourceOwnership(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.Alert{}, &model.AlertDelivery{}, &model.Integration{}, &model.NodeOwner{}, &model.Task{}, &model.TaskRun{}, &model.TaskBackupSourceNode{}, &model.TaskRunSourceNode{}, &model.AlertSourceNode{}, &model.RestoreDrillEvidence{}, &model.AlertEscalationEvent{}); err != nil {
		t.Fatal(err)
	}
	const userID, primary, historic, current, moved = uint(42), uint(101), uint(102), uint(103), uint(104)
	if err := db.Create(&model.User{ID: userID, Username: "alert-operator", PasswordHash: "fixture", Role: "operator"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint{primary, historic, current, moved} {
		if err := db.Create(&model.Node{ID: id, Name: fmt.Sprintf("alert-node-%d", id), Host: fmt.Sprintf("host-%d", id), Username: "root", AuthType: "key", BackupDir: fmt.Sprintf("backup-%d", id)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.Integration{ID: 1, Name: "fixture", Type: "webhook"}).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "alert-source-task", NodeID: primary, ExecutorType: "rsync"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: primary, TriggerType: "manual", Status: "failed"}
	legacyRun := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: primary, TriggerType: "manual", Status: "failed"}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&legacyRun).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []model.NodeOwner{{UserID: userID, NodeID: primary}, {UserID: userID, NodeID: historic}, {UserID: userID, NodeID: current}} {
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.TaskBackupSourceNode{TaskID: task.ID, NodeID: current}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskRunSourceNode{RunID: run.ID, NodeID: historic}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	linked := model.Alert{NodeID: primary, TaskID: &task.ID, TaskRunID: &run.ID, Status: "open", Severity: "critical", ErrorCode: "XR-MULTI", Message: "multisource secret", TriggeredAt: now}
	legacy := model.Alert{NodeID: primary, TaskID: &task.ID, TaskRunID: &legacyRun.ID, Status: "open", Severity: "warning", ErrorCode: "XR-LEGACY", Message: "legacy run", TriggeredAt: now}
	node := model.Alert{NodeID: primary, Status: "open", Severity: "warning", ErrorCode: "XR-NODE", Message: "node only", TriggeredAt: now}
	for _, alert := range []*model.Alert{&linked, &legacy, &node} {
		if err := db.Create(alert).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.AlertDelivery{AlertID: alert.ID, IntegrationID: 1, Status: "failed", CreatedAt: now}).Error; err != nil {
			t.Fatal(err)
		}
	}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "operator")
		c.Set(middleware.CtxUserID, userID)
		c.Next()
	})
	h := NewAlertHandler(db)
	r.GET("/alerts", h.List)
	r.GET("/alerts/unread-count", h.UnreadCount)
	r.GET("/alerts/delivery-stats", h.DeliveryStats)
	r.GET("/alerts/failed-deliveries", h.FailedDeliveries)
	r.GET("/alerts/:id", h.Get)
	r.GET("/alerts/:id/group-info", h.GroupInfo)
	r.GET("/alerts/:id/deliveries", h.Deliveries)
	r.GET("/alerts/:id/escalation-events", h.EscalationEvents)
	r.POST("/alerts/:id/ack", h.Ack)
	r.POST("/alerts/:id/resolve", h.Resolve)
	r.POST("/alerts/:id/retry-delivery", h.RetryDelivery)
	r.POST("/alerts/:id/retry-failed-deliveries", h.RetryFailedDeliveries)
	r.POST("/alerts/bulk-resolve", h.BulkResolve)
	request := func(method, path, body string, want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: status %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.String()
	}
	idPath := fmt.Sprintf("/alerts/%d", linked.ID)
	request("GET", idPath, "", http.StatusOK)
	// Reproduce the persisted state after retention has detached and removed the run.
	if err := db.Create(&model.AlertSourceNode{AlertID: linked.ID, NodeID: historic}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&linked).Update("task_run_id", nil).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("run_id = ?", run.ID).Delete(&model.TaskRunSourceNode{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&run).Error; err != nil {
		t.Fatal(err)
	}
	request("GET", idPath, "", http.StatusOK)
	if err := db.Where("user_id = ? AND node_id = ?", userID, historic).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "/group-info", "/deliveries", "/escalation-events"} {
		request("GET", idPath+suffix, "", http.StatusForbidden)
	}
	for _, action := range []string{"ack", "resolve", "retry-delivery", "retry-failed-deliveries"} {
		request("POST", idPath+"/"+action, `{"integration_id":1}`, http.StatusForbidden)
	}
	request("POST", "/alerts/bulk-resolve", fmt.Sprintf(`{"alert_ids":[%d,%d]}`, node.ID, linked.ID), http.StatusForbidden)
	if body := request("GET", "/alerts", "", http.StatusOK); strings.Contains(body, "multisource secret") || !strings.Contains(body, "legacy run") || !strings.Contains(body, "node only") {
		t.Fatalf("alert list: %s", body)
	}
	if body := request("GET", "/alerts/unread-count", "", http.StatusOK); !strings.Contains(body, `"total":2`) {
		t.Fatalf("unread: %s", body)
	}
	incident := NewHealthIncidentTimelineHandler(db)
	owned := []uint{primary, current}
	if alerts, err := incident.recentAlerts(db, now.Add(-time.Hour), owned, true, userID); err != nil || len(alerts) != 2 {
		t.Fatalf("timeline alerts=%+v err=%v", alerts, err)
	}
	if rows, err := incident.recentDeliveryFailures(db, now.Add(-time.Hour), owned, true, userID); err != nil || len(rows) != 2 {
		t.Fatalf("timeline deliveries=%+v err=%v", rows, err)
	}
	r.GET("/nodes/:id/summary", NewNodeSummaryHandler(db).Get)
	if body := request("GET", fmt.Sprintf("/nodes/%d/summary", primary), "", http.StatusOK); !strings.Contains(body, `"open_alerts":2`) {
		t.Fatalf("node summary: %s", body)
	}
	if body := request("GET", "/alerts/delivery-stats", "", http.StatusOK); !strings.Contains(body, `"total_failed":2`) {
		t.Fatalf("stats: %s", body)
	}
	var deliveries struct {
		Data failedDeliveryPage `json:"data"`
	}
	body := request("GET", "/alerts/failed-deliveries", "", http.StatusOK)
	if err := json.Unmarshal([]byte(body), &deliveries); err != nil || len(deliveries.Data.Items) != 2 {
		t.Fatalf("deliveries: %s (%v)", body, err)
	}
	if err := db.Where("user_id = ? AND node_id = ?", userID, current).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	request("GET", fmt.Sprintf("/alerts/%d", legacy.ID), "", http.StatusForbidden)
	if body := request("GET", "/alerts/unread-count", "", http.StatusOK); !strings.Contains(body, `"total":1`) {
		t.Fatalf("live source leak: %s", body)
	}
	if err := db.Create(&model.NodeOwner{UserID: userID, NodeID: current}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Update("node_id", moved).Error; err != nil {
		t.Fatal(err)
	}
	request("GET", fmt.Sprintf("/alerts/%d", legacy.ID), "", http.StatusForbidden)
	if err := db.Create(&model.NodeOwner{UserID: userID, NodeID: moved}).Error; err != nil {
		t.Fatal(err)
	}
	request("GET", fmt.Sprintf("/alerts/%d", legacy.ID), "", http.StatusOK)
	bulk := request("POST", "/alerts/bulk-resolve", fmt.Sprintf(`{"node_id":%d}`, primary), http.StatusOK)
	if !strings.Contains(bulk, `"resolved_count":2`) || !strings.Contains(bulk, `"skipped_count":0`) {
		t.Fatalf("bulk node: %s", bulk)
	}
	var stored model.Alert
	if err := db.First(&stored, linked.ID).Error; err != nil || stored.Status != "open" {
		t.Fatalf("hidden alert modified: %+v %v", stored, err)
	}
	if err := db.Create(&model.NodeOwner{UserID: userID, NodeID: historic}).Error; err != nil {
		t.Fatal(err)
	}
	request("POST", idPath+"/ack", "", http.StatusOK)
	const callback = "test:revoke-before-alert-resolution"
	if err := db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "alerts" {
			err := tx.Session(&gorm.Session{NewDB: true}).Exec("DELETE FROM node_owners WHERE user_id = ? AND node_id = ?", userID, historic).Error
			if err != nil {
				_ = tx.AddError(err)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callback) })
	request("POST", idPath+"/resolve", "", http.StatusForbidden)
	if err := db.First(&stored, linked.ID).Error; err != nil || stored.Status != "acked" {
		t.Fatalf("ownership changed before alert mutation: %+v %v", stored, err)
	}
}
