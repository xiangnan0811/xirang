package alerting

import (
	"context"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestBundledDefinitionsAlertLifecycle(t *testing.T) {
	db := setupTestDB(t)
	d := NewDispatcher(db, nil, nil)
	ctx := context.Background()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	observe := func(enabled bool, age time.Duration, valid bool) {
		t.Helper()
		if err := d.ReconcileBundledDefinitions(ctx, enabled, now.Add(-age), valid, now); err != nil {
			t.Fatal(err)
		}
	}
	alerts := func() []model.Alert {
		t.Helper()
		var got []model.Alert
		if err := db.Order("id").Find(&got).Error; err != nil {
			t.Fatal(err)
		}
		return got
	}
	observe(false, 8*24*time.Hour, false)
	observe(true, 5*24*time.Hour-time.Second, true)
	if got := alerts(); len(got) != 0 {
		t.Fatalf("fresh or disabled definitions produced alerts: %+v", got)
	}
	observe(true, 5*24*time.Hour, true)
	got := alerts()
	if len(got) != 1 || got[0].ErrorCode != bundledDefinitionsWarningCode || got[0].Status != "open" || got[0].Severity != "warning" || got[0].DeliveryDecision != model.AlertDeliveryDecisionNoChannel {
		t.Fatalf("warning = %+v", got)
	}
	if err := db.Model(&got[0]).Update("status", "acked").Error; err != nil {
		t.Fatal(err)
	}
	// A new Dispatcher models restart and the repeated observation is beyond
	// the ordinary notification deduplication window.
	d = NewDispatcher(db, nil, nil)
	now = now.Add(25 * time.Hour)
	observe(true, 6*24*time.Hour, true)
	if got = alerts(); len(got) != 1 || got[0].Status != "acked" {
		t.Fatalf("repeated warning = %+v", got)
	}
	observe(true, 7*24*time.Hour-time.Second, true)
	observe(true, 7*24*time.Hour, true)
	got = alerts()
	if len(got) != 2 || got[0].Status != "resolved" || got[1].ErrorCode != bundledDefinitionsStaleCode || got[1].Severity != "critical" || got[1].Status != "open" {
		t.Fatalf("expired transition = %+v", got)
	}
	observe(true, 8*24*time.Hour, true)
	observe(true, 0, false)
	if got = alerts(); len(got) != 2 {
		t.Fatalf("repeated stale = %+v", got)
	}
	observe(true, time.Hour, true)
	got = alerts()
	if len(got) != 2 || got[1].Status != "resolved" {
		t.Fatalf("recovery = %+v", got)
	}
	observe(true, 0, false)
	got = alerts()
	if len(got) != 3 || got[2].ErrorCode != bundledDefinitionsStaleCode || got[2].Status != "open" {
		t.Fatalf("unverified definitions = %+v", got)
	}
	observe(false, 0, false)
	if got = alerts(); len(got) != 3 || got[2].Status != "resolved" {
		t.Fatalf("disabled = %+v", got)
	}
	observe(true, -time.Second, true)
	if got = alerts(); len(got) != 4 || got[3].ErrorCode != bundledDefinitionsStaleCode {
		t.Fatalf("future timestamp = %+v", got)
	}
}

func TestBundledDefinitionsAlertUsesSilence(t *testing.T) {
	db := setupTestDB(t)
	// Dispatcher queries active silences with time.Now() in local time. Use
	// the same SQLite timestamp representation for this persisted fixture.
	now := time.Now()
	if err := db.Create(&model.Integration{Name: "test", Type: "webhook", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Silence{Name: "definitions", MatchCategory: bundledDefinitionsWarningCode, StartsAt: now.Add(-time.Hour), EndsAt: now.Add(time.Hour), CreatedBy: 1}).Error; err != nil {
		t.Fatal(err)
	}
	silences, err := ActiveSilences(db, time.Now())
	if err != nil || MatchSilence(model.Alert{NodeID: 0, ErrorCode: bundledDefinitionsWarningCode}, model.Node{}, silences, time.Now()) == nil {
		t.Fatalf("persisted silence did not match: silences=%+v error=%v", silences, err)
	}
	d := NewDispatcher(db, nil, nil)
	if err := d.ReconcileBundledDefinitions(context.Background(), true, now.Add(-6*24*time.Hour), true, now); err != nil {
		t.Fatal(err)
	}
	var alert model.Alert
	if err := db.Where("error_code = ?", bundledDefinitionsWarningCode).First(&alert).Error; err != nil {
		t.Fatal(err)
	}
	if alert.DeliveryDecision != model.AlertDeliveryDecisionSuppressed || alert.DeliveryReason != model.AlertDeliveryReasonSilence {
		t.Fatalf("silence decision = %q / %q", alert.DeliveryDecision, alert.DeliveryReason)
	}
	var count int64
	if err := db.Model(&model.AlertDelivery{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("silenced delivery count = %d, error = %v", count, err)
	}
}
