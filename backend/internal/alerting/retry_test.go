package alerting

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestBackoffSchedule(t *testing.T) {
	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{0, 30 * time.Second},
		{1, 2 * time.Minute},
		{2, 8 * time.Minute},
		{3, 30 * time.Minute},
	}
	for _, tc := range cases {
		got := backoffDuration(tc.attempt)
		if got != tc.want {
			t.Fatalf("attempt=%d: got %v, want %v", tc.attempt, got, tc.want)
		}
	}
}

func TestBackoffAboveMax(t *testing.T) {
	if got := backoffDuration(4); got != 30*time.Minute {
		t.Fatalf("attempt=4: got %v, want 30m (ceiling)", got)
	}
}

func TestRetryWorker_MarksFailedAfterMaxAttempts(t *testing.T) {
	db := setupTestDB(t)
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: "http://example.invalid"})
	db.Create(&model.Alert{NodeID: 1, ErrorCode: "probe_down"})
	past := time.Now().Add(-time.Second)
	d := model.AlertDelivery{
		AlertID:       1,
		IntegrationID: 1,
		Status:        "retrying",
		AttemptCount:  3,
		NextRetryAt:   &past,
	}
	db.Create(&d)

	w := NewRetryWorker(db)
	w.sendFn = func(integ model.Integration, alert model.Alert) error { return errors.New("boom") }
	w.tick(context.Background(), time.Now())

	var got model.AlertDelivery
	db.First(&got, d.ID)
	if got.Status != "failed" {
		t.Fatalf("expected failed, got %q", got.Status)
	}
	if got.AttemptCount != 4 {
		t.Fatalf("expected attempts=4, got %d", got.AttemptCount)
	}
}

func TestShutdownRecordsInFlightDelivery(t *testing.T) {
	for _, async := range []bool{false, true} {
		t.Run(map[bool]string{false: "retry", true: "background"}[async], func(t *testing.T) {
			db := setupTestDB(t)
			db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true})
			alert := model.Alert{NodeID: 1, ErrorCode: "probe_down"}
			db.Create(&alert)
			row := model.AlertDelivery{Status: "pending", IntegrationID: 1, AlertID: alert.ID}
			db.Create(&row)
			loop, cancel := context.WithCancel(context.Background())
			defer cancel()
			deadline, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			started, release := make(chan struct{}), make(chan struct{})
			worker := NewRetryWorker(db)
			worker.sendFn = func(model.Integration, model.Alert) error {
				close(started)
				select {
				case <-release:
					return nil
				case <-deadline.Done():
					return deadline.Err()
				}
			}
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				if async {
					_ = worker.dispatcher.dispatchDeliveryCandidates(loop, alert, []model.AlertDelivery{row}, worker.sendFn)
				} else {
					worker.attempt(loop, row)
				}
			}()
			select {
			case <-started:
			case <-deadline.Done():
				t.Fatal("delivery did not start")
			}
			cancel()
			if async {
				<-finished // the fast path returned while the sender was blocked
				if err := worker.dispatcher.DrainDeliveries(loop); !errors.Is(err, context.Canceled) {
					t.Fatalf("drain lost the pending sender: %v", err)
				}
			}
			close(release)
			<-finished
			if err := worker.dispatcher.DrainDeliveries(deadline); err != nil {
				t.Fatal(err)
			}
			var got model.AlertDelivery
			if err := db.First(&got, row.ID).Error; err != nil || got.Status != model.AlertDeliveryStatusSent {
				t.Fatalf("acknowledgement not recorded: status=%q err=%v", got.Status, err)
			}
		})
	}
}

func TestRetryWorker_SanitizesPersistedSenderErrors(t *testing.T) {
	db := setupTestDB(t)
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: "https://hooks.example.test/services/FAKE_RETRY_ENDPOINT_TOKEN?secret=FAKE_RETRY_QUERY"})
	db.Create(&model.Alert{NodeID: 1, ErrorCode: "probe_down"})
	past := time.Now().Add(-time.Second)
	d := model.AlertDelivery{Status: "retrying", AttemptCount: 0, NextRetryAt: &past, IntegrationID: 1, AlertID: 1}
	db.Create(&d)

	w := NewRetryWorker(db)
	w.sendFn = func(integ model.Integration, alert model.Alert) error {
		return errors.New(`Post "https://hooks.example.test/services/FAKE_RETRY_SEND_TOKEN?secret=FAKE_RETRY_SEND_QUERY": dial tcp: lookup hooks.example.test: no such host`)
	}
	w.tick(context.Background(), time.Now())

	var got model.AlertDelivery
	db.First(&got, d.ID)
	for _, forbidden := range []string{"hooks.example.test", "FAKE_RETRY_SEND_TOKEN", "FAKE_RETRY_SEND_QUERY", "/services/"} {
		if strings.Contains(got.LastError, forbidden) {
			t.Fatalf("expected sanitized LastError, leaked %q in %q", forbidden, got.LastError)
		}
	}
	if !strings.Contains(got.LastError, "https://***") || !strings.Contains(got.LastError, "lookup ***:") {
		t.Fatalf("expected safe sanitized error shape, got %q", got.LastError)
	}
}

func TestRetryWorker_ReenqueuesOnFailure(t *testing.T) {
	db := setupTestDB(t)
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: "http://example.invalid"})
	db.Create(&model.Alert{NodeID: 1, ErrorCode: "probe_down"})
	past := time.Now().Add(-time.Second)
	d := model.AlertDelivery{Status: "retrying", AttemptCount: 0, NextRetryAt: &past, IntegrationID: 1, AlertID: 1}
	db.Create(&d)

	w := NewRetryWorker(db)
	w.sendFn = func(integ model.Integration, alert model.Alert) error { return errors.New("boom") }
	w.tick(context.Background(), time.Now())

	var got model.AlertDelivery
	db.First(&got, d.ID)
	if got.Status != "retrying" {
		t.Fatalf("expected retrying, got %q", got.Status)
	}
	if got.AttemptCount != 1 {
		t.Fatalf("expected attempts=1, got %d", got.AttemptCount)
	}
	if got.NextRetryAt == nil || !got.NextRetryAt.After(time.Now()) {
		t.Fatalf("expected NextRetryAt in the future, got %v", got.NextRetryAt)
	}
}

func TestRetryWorker_ManualRetryBypassesSchedule(t *testing.T) {
	db := setupTestDB(t)
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: "http://example.invalid"})
	db.Create(&model.Alert{NodeID: 1, ErrorCode: "probe_down"})
	future := time.Now().Add(20 * time.Minute)
	d := model.AlertDelivery{Status: "retrying", AttemptCount: 1, NextRetryAt: &future, IntegrationID: 1, AlertID: 1}
	db.Create(&d)

	w := NewRetryWorker(db)
	w.sendFn = func(integ model.Integration, alert model.Alert) error { return nil }
	if err := w.ManualRetry(d.ID); err != nil {
		t.Fatal(err)
	}

	var got model.AlertDelivery
	db.First(&got, d.ID)
	if got.Status != "sent" {
		t.Fatalf("expected sent, got %q", got.Status)
	}
	if got.NextRetryAt != nil {
		t.Fatalf("ManualRetry 成功后 NextRetryAt 应为 nil，实际 %v", got.NextRetryAt)
	}
}

func TestRetryWorker_MarksFailedWhenIntegrationDeleted(t *testing.T) {
	db := setupTestDB(t)
	// 不创建 Integration，使 IntegrationID=999 不存在
	db.Create(&model.Alert{NodeID: 1, ErrorCode: "probe_down"})
	past := time.Now().Add(-time.Second)
	d := model.AlertDelivery{
		AlertID:       1,
		IntegrationID: 999,
		Status:        "retrying",
		AttemptCount:  0,
		NextRetryAt:   &past,
	}
	db.Create(&d)

	w := NewRetryWorker(db)
	w.sendFn = func(integ model.Integration, alert model.Alert) error { return nil }
	w.tick(context.Background(), time.Now())

	var got model.AlertDelivery
	db.First(&got, d.ID)
	if got.Status != "failed" {
		t.Fatalf("expected failed, got %q", got.Status)
	}
	if got.LastError != "integration deleted" {
		t.Fatalf("expected LastError 'integration deleted', got %q", got.LastError)
	}
}

func TestRetryWorker_MarksFailedWhenAlertDeleted(t *testing.T) {
	db := setupTestDB(t)
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: "http://example.invalid"})
	// 不创建 Alert，使 AlertID=999 不存在
	past := time.Now().Add(-time.Second)
	d := model.AlertDelivery{
		AlertID:       999,
		IntegrationID: 1,
		Status:        "retrying",
		AttemptCount:  0,
		NextRetryAt:   &past,
	}
	db.Create(&d)

	w := NewRetryWorker(db)
	w.sendFn = func(integ model.Integration, alert model.Alert) error { return nil }
	w.tick(context.Background(), time.Now())

	var got model.AlertDelivery
	db.First(&got, d.ID)
	if got.Status != "failed" {
		t.Fatalf("expected failed, got %q", got.Status)
	}
	if got.LastError != "alert deleted" {
		t.Fatalf("expected LastError 'alert deleted', got %q", got.LastError)
	}
}
