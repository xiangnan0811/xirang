package alerting

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestGuidedNotificationEnrollmentAndReplay(t *testing.T) {
	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}, &model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, plan_id TEXT, state TEXT, updated_at DATETIME)`,
		`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT PRIMARY KEY, requester_id INTEGER)`,
		`CREATE TABLE backup_asset_recovery_plans (id TEXT PRIMARY KEY, requester_id INTEGER, endpoint TEXT, target_node_id INTEGER)`,
		`CREATE TABLE backup_asset_recovery_attempts (job_id TEXT, created_at DATETIME, closed_at DATETIME)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	oldID, newID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	oldTime := time.Now().UTC().Add(-time.Hour)
	for _, row := range []struct {
		id, plan, state string
		updated         time.Time
	}{
		{oldID, "old", "succeeded", oldTime}, {newID, "new", "running", oldTime},
	} {
		if err := db.Exec(`INSERT INTO backup_asset_recovery_plans VALUES (?, 1, ?, 1)`, row.plan, "/api/v1/recovery-plans/guided").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`INSERT INTO backup_asset_recovery_jobs VALUES (?, ?, ?, ?)`, row.id, row.plan, row.state, row.updated).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`INSERT INTO backup_asset_recovery_deliveries VALUES (?, 1)`, row.id).Error; err != nil {
			t.Fatal(err)
		}
	}
	worker := NewGuidedRecoveryNotificationWorker(db)
	if err := worker.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE backup_asset_recovery_jobs SET state = ?, updated_at = ? WHERE id = ?`, "succeeded", time.Now().UTC(), newID).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := worker.reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	var old, recent model.Alert
	if err := db.Where("error_code = ?", GuidedRecoveryNotificationCode(oldID)).First(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("error_code = ?", GuidedRecoveryNotificationCode(newID)).First(&recent).Error; err != nil {
		t.Fatal(err)
	}
	if old.Tags != `["read"]` || old.DeliveryDecision != model.AlertDeliveryDecisionNoChannel || recent.Tags != "[]" || recent.DeliveryDecision != model.AlertDeliveryDecisionPending {
		t.Fatalf("unexpected receipts: old=%+v recent=%+v", old, recent)
	}
	var count int64
	if err := db.Model(&model.Alert{}).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("replay count=%d err=%v", count, err)
	}
	// A transaction can commit after a scan while retaining an earlier update
	// timestamp. The next full pass must still create its notification.
	lateID := strings.Repeat("e", 32)
	if err := db.Exec(`INSERT INTO backup_asset_recovery_plans VALUES ('late', 1, ?, 1)`, "/api/v1/recovery-plans/guided").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_jobs VALUES (?, 'late', 'failed', ?)`, lateID, worker.lastScan.Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_deliveries VALUES (?, 1)`, lateID).Error; err != nil {
		t.Fatal(err)
	}
	worker.lastFullScan = time.Now().Add(-time.Minute)
	if err := worker.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	var late model.Alert
	if err := db.Where("error_code = ?", GuidedRecoveryNotificationCode(lateID)).First(&late).Error; err != nil || late.DeliveryDecision != model.AlertDeliveryDecisionPending {
		t.Fatalf("late terminal notification: %+v, %v", late, err)
	}
}

func TestGuidedNotificationEnrollmentRetryKeepsCutoff(t *testing.T) {
	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}, &model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, plan_id TEXT, state TEXT, updated_at DATETIME)`,
		`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT PRIMARY KEY, requester_id INTEGER)`,
		`CREATE TABLE backup_asset_recovery_plans (id TEXT PRIMARY KEY, requester_id INTEGER, endpoint TEXT, target_node_id INTEGER)`,
		`CREATE TABLE backup_asset_recovery_attempts (job_id TEXT, created_at DATETIME, closed_at DATETIME)`,
		`CREATE TRIGGER reject_enrollment BEFORE INSERT ON system_settings BEGIN SELECT RAISE(FAIL, 'injected failure'); END`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	worker := NewGuidedRecoveryNotificationWorker(db)
	if err := worker.Initialize(context.Background()); err == nil {
		t.Fatal("expected enrollment failure")
	}
	jobID := strings.Repeat("d", 32)
	if err := db.Exec(`INSERT INTO backup_asset_recovery_plans VALUES ('plan', 1, ?, 1)`, "/api/v1/recovery-plans/guided").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_deliveries VALUES (?, 1)`, jobID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_jobs VALUES (?, 'plan', 'failed', ?)`, jobID, worker.enrolledAt.Add(time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_attempts VALUES (?, ?, ?)`, jobID, worker.enrolledAt.Add(-2*time.Minute), worker.enrolledAt.Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`DROP TRIGGER reject_enrollment`).Error; err != nil {
		t.Fatal(err)
	}
	if err := worker.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	var receipt model.Alert
	if err := db.Where("error_code = ?", GuidedRecoveryNotificationCode(jobID)).First(&receipt).Error; err != nil {
		t.Fatal(err)
	}
	if receipt.Tags != "[]" || receipt.DeliveryDecision != model.AlertDeliveryDecisionPending {
		t.Fatalf("new terminal job was treated as historical: %+v", receipt)
	}
}

func TestGuidedNotificationDeliveryFailureDoesNotAlterReceipt(t *testing.T) {
	db := setupTestDB(t)
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, plan_id TEXT)`,
		`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT PRIMARY KEY, requester_id INTEGER)`,
		`CREATE TABLE backup_asset_recovery_plans (id TEXT PRIMARY KEY, requester_id INTEGER, endpoint TEXT, target_node_id INTEGER)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	jobID := strings.Repeat("c", 32)
	if err := db.Exec(`INSERT INTO backup_asset_recovery_jobs VALUES (?, 'plan')`, jobID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_deliveries VALUES (?, 1)`, jobID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_asset_recovery_plans VALUES ('plan', 1, ?, 1)`, "/api/v1/recovery-plans/guided").Error; err != nil {
		t.Fatal(err)
	}
	channel := model.Integration{Name: "failing", Type: "webhook", Endpoint: "https://example.invalid", Enabled: true}
	if err := db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	alert := model.Alert{NodeName: "", Severity: "warning", Status: "resolved", ErrorCode: GuidedRecoveryNotificationCode(jobID), Message: guidedRecoveryNoticeText, TriggeredAt: time.Now(), Tags: "[]", DeliveryDecision: model.AlertDeliveryDecisionPending}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatal(err)
	}
	dispatcher := NewDispatcher(db, nil, nil)
	if err := dispatcher.dispatchCreatedAlertWithSender(&alert, func(model.Integration, model.Alert) error {
		if err := db.Model(&model.Alert{}).Where("id = ?", alert.ID).Update("tags", `["read"]`).Error; err != nil {
			return err
		}
		return errors.New("injected delivery failure")
	}); err != nil {
		t.Fatal(err)
	}
	var receipt model.Alert
	if err := db.First(&receipt, alert.ID).Error; err != nil {
		t.Fatal(err)
	}
	var delivery model.AlertDelivery
	if err := db.Where("alert_id = ?", alert.ID).First(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if receipt.Tags != `["read"]` || receipt.Status != "resolved" || delivery.Status != model.AlertDeliveryStatusRetrying {
		t.Fatalf("receipt=%+v delivery=%+v", receipt, delivery)
	}
	nodeID := uint(1)
	silence := model.Silence{Name: "target", MatchNodeID: &nodeID, StartsAt: time.Now().Add(-time.Minute), EndsAt: time.Now().Add(time.Minute)}
	if err := db.Create(&silence).Error; err != nil {
		t.Fatal(err)
	}
	alert.ID = 0
	alert.DeliveryDecision = model.AlertDeliveryDecisionPending
	if err := db.Create(&alert).Error; err != nil {
		t.Fatal(err)
	}
	sent := false
	if err := dispatcher.dispatchCreatedAlertWithSender(&alert, func(model.Integration, model.Alert) error { sent = true; return nil }); err != nil {
		t.Fatal(err)
	}
	receipt = model.Alert{}
	if err := db.First(&receipt, alert.ID).Error; err != nil {
		t.Fatal(err)
	}
	if sent || receipt.DeliveryDecision != model.AlertDeliveryDecisionSuppressed || receipt.DeliveryReason != model.AlertDeliveryReasonSilence {
		t.Fatalf("node silence not applied: sent=%v receipt=%+v", sent, receipt)
	}
}

func TestGuidedNotificationExternalPayloadIsGeneric(t *testing.T) {
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		body = string(content)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	secret := strings.Repeat("a", 32)
	alert := model.Alert{ErrorCode: GuidedRecoveryNotificationCode(secret), Message: secret, NodeName: secret, PolicyName: secret, Status: "failed", Severity: "critical", TriggeredAt: time.Now()}
	if err := (&Dispatcher{}).send(model.Integration{Type: "webhook", Endpoint: server.URL}, alert); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, guidedRecoveryNoticeText) || strings.Contains(body, secret) || strings.Contains(body, alert.ErrorCode) || strings.Contains(body, "failed") {
		t.Fatalf("unexpected external payload %s", body)
	}
}
