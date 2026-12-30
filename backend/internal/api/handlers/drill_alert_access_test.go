package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
)

func TestDrillAlertAndTimelineRequireProvenOwnership(t *testing.T) {
	db := openHealthIncidentTimelineTestDB(t)
	migrateHealthIncidentTimelineTables(t, db)
	if err := db.AutoMigrate(&model.Integration{}, &model.AlertEscalationEvent{}); err != nil {
		t.Fatal(err)
	}
	nodes := []model.Node{
		{Name: "source", Host: "source", Username: "root", AuthType: "key", BackupDir: "source"},
		{Name: "sandbox", Host: "sandbox", Username: "root", AuthType: "key", BackupDir: "sandbox"},
		{Name: "current", Host: "current", Username: "root", AuthType: "key", BackupDir: "current"},
	}
	for i := range nodes {
		if err := db.Create(&nodes[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	task := model.Task{Name: "drill-sensitive-task", NodeID: nodes[0].ID, ExecutorType: "rsync"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: nodes[0].ID, TriggerType: "drill", Status: "failed", LastError: "sensitive drill run"}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.RestoreDrillEvidence{TaskID: task.ID, TaskRunID: run.ID, SandboxNodeID: nodes[1].ID, SandboxPath: "/sandbox", Status: "failed"}).Error; err != nil {
		t.Fatal(err)
	}
	active := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: nodes[0].ID, TriggerType: "drill", Status: "running"}
	if err := db.Create(&active).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.RestoreDrillEvidence{TaskID: task.ID, TaskRunID: active.ID, SandboxNodeID: nodes[1].ID, SandboxPath: "/sandbox", Status: "running"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, owner := range []model.NodeOwner{
		{NodeID: nodes[0].ID, UserID: 11}, {NodeID: nodes[1].ID, UserID: 12},
		{NodeID: nodes[0].ID, UserID: 13}, {NodeID: nodes[1].ID, UserID: 13},
	} {
		if err := db.Create(&owner).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	linked := model.Alert{NodeID: nodes[1].ID, NodeName: "sandbox", TaskID: &task.ID, TaskRunID: &run.ID, PolicyName: "sensitive-policy", ErrorCode: "XR-DRILL-drill_verify_failed-1", Message: "linked drill alert", Status: "open", Severity: "critical", TriggeredAt: now}
	legacy := model.Alert{NodeID: nodes[1].ID, NodeName: "sandbox", PolicyName: "legacy-sensitive-policy", ErrorCode: "XR-DRILL-drill_restore_failed-1", Message: "legacy drill alert", Status: "open", Severity: "critical", TriggeredAt: now}
	ordinary := model.Alert{NodeID: nodes[1].ID, NodeName: "sandbox", ErrorCode: "XR-ORDINARY", Message: "ordinary alert", Status: "open", Severity: "warning", TriggeredAt: now}
	for _, alert := range []*model.Alert{&linked, &legacy, &ordinary} {
		if err := db.Create(alert).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, alert := range []*model.Alert{&linked, &legacy, &ordinary} {
		if err := db.Create(&model.AlertDelivery{AlertID: alert.ID, Status: "failed", LastError: fmt.Sprintf("delivery %d", alert.ID), CreatedAt: now}).Error; err != nil {
			t.Fatal(err)
		}
	}
	router := func(role string, userID uint) *gin.Engine {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set(middleware.CtxRole, role); c.Set(middleware.CtxUserID, userID); c.Next() })
		h := NewAlertHandler(db)
		r.GET("/alerts", h.List)
		r.GET("/alerts/unread-count", h.UnreadCount)
		r.GET("/alerts/:id", h.Get)
		r.GET("/alerts/:id/deliveries", h.Deliveries)
		r.GET("/alerts/delivery-stats", h.DeliveryStats)
		r.GET("/alerts/failed-deliveries", h.FailedDeliveries)
		r.POST("/alerts/:id/ack", h.Ack)
		r.POST("/alerts/bulk-resolve", h.BulkResolve)
		r.GET("/nodes/:id/summary", NewNodeSummaryHandler(db).Get)
		r.GET("/overview/health-incident-timeline", NewHealthIncidentTimelineHandler(db).Get)
		return r
	}
	get := func(r *gin.Engine, path string, code int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != code {
			t.Fatalf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	sourceOnly, sandboxOnly, both, admin := router("operator", 11), router("operator", 12), router("operator", 13), router("admin", 1)
	if body := get(sourceOnly, fmt.Sprintf("/nodes/%d/summary", nodes[0].ID), http.StatusOK); !strings.Contains(body, `"running_tasks":0`) {
		t.Fatalf("source-only count: %s", body)
	}
	if body := get(both, fmt.Sprintf("/nodes/%d/summary", nodes[0].ID), http.StatusOK); !strings.Contains(body, `"running_tasks":1`) {
		t.Fatalf("both-owned count: %s", body)
	}
	if body := get(sandboxOnly, fmt.Sprintf("/nodes/%d/summary", nodes[1].ID), http.StatusOK); !strings.Contains(body, `"open_alerts":1`) {
		t.Fatalf("sandbox-only alert count: %s", body)
	}
	for _, r := range []*gin.Engine{sourceOnly, sandboxOnly} {
		body := get(r, "/overview/health-incident-timeline", http.StatusOK)
		for _, forbidden := range []string{"linked drill alert", "legacy drill alert", "sensitive drill run", "sensitive-policy", fmt.Sprintf("delivery %d", linked.ID), fmt.Sprintf("delivery %d", legacy.ID)} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("timeline exposed %q: %s", forbidden, body)
			}
		}
	}
	for _, path := range []string{"/alerts", "/alerts/unread-count", "/overview/health-incident-timeline"} {
		body := get(sandboxOnly, path, http.StatusOK)
		if strings.Contains(body, "drill alert") || strings.Contains(body, "sensitive-policy") {
			t.Fatalf("%s exposed drill: %s", path, body)
		}
	}
	get(sandboxOnly, fmt.Sprintf("/alerts/%d", linked.ID), http.StatusForbidden)
	get(sandboxOnly, fmt.Sprintf("/alerts/%d/deliveries", linked.ID), http.StatusForbidden)
	if body := get(sandboxOnly, "/alerts/delivery-stats", http.StatusOK); !strings.Contains(body, `"total_failed":1`) {
		t.Fatalf("delivery statistics counted hidden drills: %s", body)
	}
	get(both, fmt.Sprintf("/alerts/%d", linked.ID), http.StatusOK)
	get(both, fmt.Sprintf("/alerts/%d/deliveries", linked.ID), http.StatusOK)
	for _, tc := range []struct {
		router *gin.Engine
		want   int
	}{{sourceOnly, 0}, {sandboxOnly, 1}, {both, 2}, {admin, 3}} {
		body := get(tc.router, "/alerts/failed-deliveries", http.StatusOK)
		if strings.Count(body, `"alert_id":`) != tc.want {
			t.Fatalf("unexpected drill delivery visibility: %s", body)
		}
	}
	get(both, fmt.Sprintf("/alerts/%d", legacy.ID), http.StatusForbidden)
	if body := get(both, "/overview/health-incident-timeline", http.StatusOK); !strings.Contains(body, "linked drill alert") || strings.Contains(body, "legacy drill alert") {
		t.Fatalf("both-owned timeline: %s", body)
	}
	if body := get(admin, "/overview/health-incident-timeline", http.StatusOK); !strings.Contains(body, "legacy drill alert") {
		t.Fatalf("admin lost legacy alert: %s", body)
	}

	// A task moved away after the drill requires ownership of its current node too.
	if err := db.Model(&task).Update("node_id", nodes[2].ID).Error; err != nil {
		t.Fatal(err)
	}
	get(both, fmt.Sprintf("/alerts/%d", linked.ID), http.StatusForbidden)
	if body := get(both, "/alerts/failed-deliveries", http.StatusOK); strings.Count(body, `"alert_id":`) != 1 {
		t.Fatalf("moved task still visible in failed deliveries: %s", body)
	}
	if body := get(both, "/overview/health-incident-timeline", http.StatusOK); strings.Contains(body, "linked drill alert") || strings.Contains(body, "sensitive drill run") {
		t.Fatalf("migrated task leaked: %s", body)
	}
	if err := db.Create(&model.NodeOwner{NodeID: nodes[2].ID, UserID: 13}).Error; err != nil {
		t.Fatal(err)
	}
	get(both, fmt.Sprintf("/alerts/%d", linked.ID), http.StatusOK)

	ack := httptest.NewRecorder()
	sandboxOnly.ServeHTTP(ack, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/alerts/%d/ack", linked.ID), nil))
	if ack.Code != http.StatusForbidden {
		t.Fatalf("ack status=%d body=%s", ack.Code, ack.Body.String())
	}
	bulk := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/alerts/bulk-resolve", strings.NewReader(fmt.Sprintf(`{"node_id":%d}`, nodes[1].ID)))
	req.Header.Set("Content-Type", "application/json")
	sandboxOnly.ServeHTTP(bulk, req)
	if bulk.Code != http.StatusOK || !strings.Contains(bulk.Body.String(), `"resolved_count":1`) || !strings.Contains(bulk.Body.String(), `"skipped_count":0`) {
		t.Fatalf("bulk: %d %s", bulk.Code, bulk.Body.String())
	}
	var stored []model.Alert
	if err := db.Where("id IN ?", []uint{linked.ID, legacy.ID}).Find(&stored).Error; err != nil || len(stored) != 2 || stored[0].Status != "open" || stored[1].Status != "open" {
		t.Fatalf("bulk touched hidden drill alerts: %+v err=%v", stored, err)
	}
}
