package handlers

import (
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestIncidentMultinodeEvidenceRequiresEverySourceNode(t *testing.T) {
	db := openHealthIncidentTimelineTestDB(t)
	migrateHealthIncidentTimelineTables(t, db)
	task := model.Task{ID: 1, Name: "multi", NodeID: 1, ExecutorType: "composed", BackupSourcesJSON: `{"version":2,"sources":[{"id":"files","kind":"files","node_id":2,"path":"/srv/data","output":"files"}]}`}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: 1, Status: "failed", LastError: "source failure"}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	alert := model.Alert{NodeID: 1, TaskID: &task.ID, Status: "open", Severity: "warning", Message: "source alert", TriggeredAt: now}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatal(err)
	}
	completion := model.BackupCompletion{TaskID: &task.ID, NodeID: 1, EvidenceStatus: model.BackupCompletionEvidenceVerified, CompletedAt: now}
	if err := db.Create(&completion).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHealthIncidentTimelineHandler(db)
	for _, tc := range []struct {
		owned []uint
		want  int
	}{{[]uint{1}, 0}, {[]uint{1, 2}, 1}} {
		failures, err := h.recentTaskFailures(db, now.Add(-time.Hour), tc.owned, true, 7)
		if err != nil || len(failures) != tc.want {
			t.Fatalf("owned=%v failures=%+v err=%v", tc.owned, failures, err)
		}
		alerts, err := h.recentAlerts(db, now.Add(-time.Hour), tc.owned, true, 7)
		if err != nil || len(alerts) != tc.want {
			t.Fatalf("owned=%v alerts=%+v err=%v", tc.owned, alerts, err)
		}
		facts, err := latestVisibleCompletions(db, []uint{1}, tc.owned)
		if err != nil || len(facts) != tc.want {
			t.Fatalf("owned=%v facts=%+v err=%v", tc.owned, facts, err)
		}
	}
}
