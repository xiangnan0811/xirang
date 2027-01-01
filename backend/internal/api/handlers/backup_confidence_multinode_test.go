package handlers

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func TestConfidenceHidesHistoricalRunSources(t *testing.T) {
	exerciseConfidenceHidesHistoricalRunSources(t, openBackupConfidenceTestDB(t))
}

func TestConfidenceHidesHistoricalRunSourcesPostgres(t *testing.T) {
	db := openR306DB(t, "postgres", &model.User{}, &model.Node{}, &model.Policy{}, &model.PolicyNode{}, &model.NodeOwner{}, &model.Task{}, &model.TaskRun{}, &model.TaskBackupSourceNode{}, &model.TaskCacheSourceNode{}, &model.TaskRunSourceNode{}, &model.AlertSourceNode{}, &model.BackupCompletion{}, &model.RestoreDrillEvidence{}, &model.Alert{}, &model.DatabaseBackupRepair{}, &model.TaskRepositoryLink{}, &model.RecoveryPoint{}, &model.BackupRepository{}, &model.RepositoryAccessBinding{})
	exerciseConfidenceHidesHistoricalRunSources(t, db)
}

func exerciseConfidenceHidesHistoricalRunSources(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Create(&model.User{ID: 42, Username: "confidence-operator", PasswordHash: "fixture", Role: "operator"}).Error; err != nil {
		t.Fatal(err)
	}
	policy, node, task := seedConfidencePolicy(t, db, "historical-multisource")
	other := model.Node{Name: "historical-source", Host: "history", Username: "root", AuthType: "password", BackupDir: "history"}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	old := addRun(t, db, task.ID, "failed", "manual", now.Add(-2*time.Hour), "failed")
	source := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	drill := addRun(t, db, task.ID, "failed", "drill", now, "failed")
	evidence := addDrillEvidence(t, db, policy, task, drill, "failed", false, "restore")
	if err := db.Model(&evidence).Update("source_task_run_id", source.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskRunSourceNode{RunID: source.ID, NodeID: other.ID}).Error; err != nil {
		t.Fatal(err)
	}
	alert := model.Alert{NodeID: node.ID, TaskID: &task.ID, TaskRunID: &source.ID, PolicyName: policy.Name, Status: "open", Severity: "warning", ErrorCode: "XR-VRFY-001", TriggeredAt: now}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatal(err)
	}
	check := func(wantVisible bool) {
		t.Helper()
		resp, result := callBackupConfidenceWithUser(t, db, "operator", 42)
		if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
			t.Fatalf("confidence: %s", resp.Body.String())
		}
		item := result.Data.Items[0]
		seenSource, seenDrill, seenOld := false, false, false
		for _, row := range item.Evidence {
			seenSource = seenSource || row.TaskRunID == source.ID
			seenDrill = seenDrill || row.TaskRunID == drill.ID
			seenOld = seenOld || row.TaskRunID == old.ID
		}
		if seenSource != wantVisible || seenDrill != wantVisible || reasonCodes(item)["verification_alert"] != wantVisible || (!wantVisible && !seenOld) {
			t.Fatalf("historical source visibility=%v: %s", wantVisible, resp.Body.String())
		}
	}
	check(false)
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: other.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := db.Where("user_id = ? AND node_id = ?", 42, other.ID).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestConfidenceHidesRetainedAlertSources(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "retained-alert")
	other := model.Node{Name: "retained-source", Host: "retained", Username: "root", AuthType: "password", BackupDir: "retained"}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	alert := model.Alert{NodeID: node.ID, TaskID: &task.ID, PolicyName: policy.Name, Status: "open", Severity: "warning", ErrorCode: "XR-VRFY-001", TriggeredAt: time.Now().UTC()}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.AlertSourceNode{AlertID: alert.ID, NodeID: other.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		response, result := callBackupConfidenceWithUser(t, db, "operator", 42)
		if response.Code != http.StatusOK || len(result.Data.Items) != 1 || reasonCodes(result.Data.Items[0])["verification_alert"] != want {
			t.Fatalf("retained alert visibility=%v: %s", want, response.Body.String())
		}
	}
	check(false)
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: other.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestConfidenceHidesMultinodeTaskAlertsWithoutFullOwnership(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "multi-confidence")
	other := model.Node{Name: "other-source", Host: "other", Username: "root", AuthType: "password", BackupDir: "other"}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	sources := fmt.Sprintf(`{"version":2,"sources":[{"id":"files","kind":"files","node_id":%d,"path":"/srv/data","output":"files"}]}`, other.ID)
	if err := db.Model(&task).Updates(map[string]any{"executor_type": "composed", "backup_sources_json": sources}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	alert := model.Alert{NodeID: node.ID, TaskID: &task.ID, PolicyName: policy.Name, Status: "open", Severity: "warning", ErrorCode: "XR-VRFY-001", TriggeredAt: time.Now().UTC()}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatal(err)
	}
	response, result := callBackupConfidenceWithUser(t, db, "operator", 42)
	if response.Code != http.StatusOK || len(result.Data.Items) != 1 || reasonCodes(result.Data.Items[0])["verification_alert"] {
		t.Fatalf("partial ownership disclosed alert: %s", response.Body.String())
	}
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: other.ID}).Error; err != nil {
		t.Fatal(err)
	}
	response, result = callBackupConfidenceWithUser(t, db, "operator", 42)
	if response.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["verification_alert"] {
		t.Fatalf("full ownership omitted alert: %s", response.Body.String())
	}
	indexedOnly := model.Node{Name: "indexed-only", Host: "indexed-only", Username: "root", AuthType: "password", BackupDir: "indexed-only"}
	if err := db.Create(&indexedOnly).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskBackupSourceNode{TaskID: task.ID, NodeID: indexedOnly.ID}).Error; err != nil {
		t.Fatal(err)
	}
	response, result = callBackupConfidenceWithUser(t, db, "operator", 42)
	if response.Code != http.StatusOK || len(result.Data.Items) != 1 || reasonCodes(result.Data.Items[0])["verification_alert"] {
		t.Fatalf("unsynchronized indexed source disclosed alert: %s", response.Body.String())
	}
}
