package alerting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/ga"
	"xirang/backend/internal/model"
)

func TestAssetAutomationTaskDelivery(t *testing.T) {
	db := setupTestDB(t)
	var mu sync.Mutex
	var received []payload
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body payload
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, body)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	previous := GetSharedGrouping()
	SetSharedGroupingForTest(NewGrouping(5 * time.Minute))
	t.Cleanup(func() { SetSharedGroupingForTest(previous) })
	channel := model.Integration{Name: "inventory", Type: "webhook", Endpoint: receiver.URL, Enabled: true, FailThreshold: 1}
	if err := db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	// GORM applies the five-minute default on insert. This receiver needs both transitions immediately.
	if err := db.Model(&channel).Update("cooldown_minutes", 0).Error; err != nil {
		t.Fatal(err)
	}
	check := func(state string, issues ...ga.Issue) {
		t.Helper()
		d := NewDispatcher(db, nil, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := d.ReconcileAssetAlerts(ctx, state, issues); err != nil {
			t.Fatal(err)
		}
		if err := d.DrainDeliveries(ctx); err != nil {
			t.Fatal(err)
		}
	}
	issue := ga.Issue{Code: "backup_blocked", TaskIDs: []uint{7}}
	check("partial", issue)
	var incident model.Alert
	if err := db.First(&incident).Error; err != nil {
		t.Fatal(err)
	}
	if incident.TaskID == nil || *incident.TaskID != 7 || incident.NodeID != 0 || incident.TaskRunID != nil || incident.Retryable {
		t.Fatalf("wrong task scope: %+v", incident)
	}
	// Simulate an acknowledged pre-upgrade record. The current issue, not the message, supplies the ID.
	if err := db.Model(&incident).Updates(map[string]any{"task_id": nil, "status": "acked", "message": "任务 #99"}).Error; err != nil {
		t.Fatal(err)
	}
	check("checking")
	check("partial", issue)
	var acked model.Alert
	if err := db.First(&acked, incident.ID).Error; err != nil || acked.TaskID == nil || *acked.TaskID != 7 || acked.Status != "acked" {
		t.Fatalf("acknowledgement or task link lost: %+v %v", acked, err)
	}
	check("running")
	check("running")
	mu.Lock()
	defer mu.Unlock()
	if len(received) != 2 {
		t.Fatalf("webhook requests = %d, want one incident and one recovery", len(received))
	}
	for i, code := range []string{"XR-ASSET-AUTO-TASK-7", "XR-ASSET-AUTO-TASK-7-END"} {
		body := received[i]
		if body.ErrorCode != code || body.TaskID == nil || *body.TaskID != 7 || body.Status != []string{"open", "resolved"}[i] {
			t.Fatalf("wrong delivery: %+v", body)
		}
		var alert model.Alert
		if err := db.Where("error_code = ?", code).First(&alert).Error; err != nil || alert.Status != "resolved" {
			t.Fatalf("unsettled alert %s: %v", code, err)
		}
		var delivery model.AlertDelivery
		if err := db.Where("alert_id = ?", alert.ID).First(&delivery).Error; err != nil || delivery.Status != model.AlertDeliveryStatusSent {
			t.Fatalf("missing delivery receipt for %s: %v", code, err)
		}
	}
}

func TestAssetAutomationTaskLinks(t *testing.T) {
	db := setupTestDB(t)
	d := NewDispatcher(db, nil, nil)
	issues := []ga.Issue{{Code: "backup_blocked", TaskIDs: []uint{5, 6, 7}}, {Code: "repository_mismatch", TaskIDs: []uint{6}}, {Code: "unlinked", TaskIDs: []uint{8}}}
	if err := d.ReconcileAssetAlerts(context.Background(), "partial", issues); err != nil {
		t.Fatal(err)
	}
	var alerts []model.Alert
	if err := db.Order("task_id").Find(&alerts).Error; err != nil || len(alerts) != 3 {
		t.Fatalf("expected one alert per affected task: %v %v", alerts, err)
	}
	for i, a := range alerts {
		id := uint(i + 5)
		if a.TaskID == nil || *a.TaskID != id || a.ErrorCode != fmt.Sprintf("XR-ASSET-AUTO-TASK-%d", id) {
			t.Fatalf("crossed task link: %+v", a)
		}
	}
	// Marking a record resolved cannot clear an inventory fault or emit an END notice.
	if err := db.Model(&alerts[0]).Update("status", "resolved").Error; err != nil {
		t.Fatal(err)
	}
	if err := d.ReconcileAssetAlerts(context.Background(), "partial", issues); err != nil {
		t.Fatal(err)
	}
	var history []model.Alert
	if err := db.Where("task_id = ?", 5).Order("id").Find(&history).Error; err != nil || len(history) != 2 ||
		history[0].Status != "resolved" || history[1].Status != "open" || history[1].ErrorCode != history[0].ErrorCode {
		t.Fatalf("manual resolution changed the inventory condition: %+v %v", history, err)
	}
}

func TestAssetAutomationIncidentRecovery(t *testing.T) {
	db := setupTestDB(t)
	d := NewDispatcher(db, nil, nil)
	for _, state := range []string{"partial", "partial", "blocked", "blocked", "running", "running"} {
		var issues []ga.Issue
		if state == "partial" {
			issues = []ga.Issue{{Code: "backup_blocked", TaskIDs: []uint{42}}}
		}
		if err := d.ReconcileAssetAlerts(context.Background(), state, issues); err != nil {
			t.Fatal(err)
		}
	}
	var alerts []model.Alert
	if err := db.Order("id").Find(&alerts).Error; err != nil {
		t.Fatal(err)
	}
	codes := map[string]int{}
	for _, a := range alerts {
		if a.Status != "resolved" {
			t.Errorf("unsettled alert %v", a)
		}
		if a.ErrorCode == "XR-ASSET-AUTO-SERVICE" || a.ErrorCode == "XR-ASSET-AUTO-SERVICE-END" {
			if a.TaskID != nil {
				t.Fatalf("service incident inherited task %d", *a.TaskID)
			}
		} else if a.TaskID == nil || *a.TaskID != 42 {
			t.Fatalf("missing task link for %s", a.ErrorCode)
		}
		codes[a.ErrorCode]++
	}
	for _, code := range []string{"XR-ASSET-AUTO-SERVICE", "XR-ASSET-AUTO-TASK-42"} {
		if codes[code] != 1 || codes[code+"-END"] != 1 {
			t.Fatalf("incident and recovery must be unique: %v", codes)
		}
	}
}
