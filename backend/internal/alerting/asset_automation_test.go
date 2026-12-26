package alerting

import (
	"context"
	"testing"

	"xirang/backend/internal/backupasset/ga"
	"xirang/backend/internal/model"
)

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
		codes[a.ErrorCode]++
	}
	for _, code := range []string{"XR-ASSET-AUTO-SERVICE", "XR-ASSET-AUTO-TASK-42"} {
		if codes[code] != 1 || codes[code+"-END"] != 1 {
			t.Fatalf("incident and recovery must be unique: %v", codes)
		}
	}
}
