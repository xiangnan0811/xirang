package slo

import (
	"encoding/json"
	"math"
	"strconv"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestQuietHourEvidence(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		previous, success, failed int
		status                    Status
		alerts                    int
		rate                      string
	}{
		{"quiet", 200, 0, 0, StatusHealthy, 0, "null"},
		{"real_failures", 199, 0, 1, StatusHealthy, 1, "positive"},
		{"all_failed", 0, 0, 200, StatusBreached, 1, "positive"},
		{"insufficient", 49, 0, 1, StatusInsufficient, 0, "positive"},
		{"successful_hour", 199, 1, 0, StatusHealthy, 0, "0"},
		{"no_runs", 0, 0, 0, StatusInsufficient, 0, "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openSLOTestDB(t)
			now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
			def := model.SLODefinition{ID: 93, Name: "nightly", MetricType: "success_rate", Threshold: .99, WindowDays: 28, Enabled: true, CreatedBy: 1}
			t.Cleanup(func() { ClearPromMetricsForSLO(def.ID) })
			for _, row := range []any{&model.Node{ID: 1, Name: "storage"}, &model.Task{ID: 1, Name: "backup", NodeID: 1}, &def} {
				if err := db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < tc.previous+tc.success+tc.failed; i++ {
				stamp, status := now.Add(-2*time.Hour), "success"
				if i >= tc.previous {
					stamp = now.Add(-time.Minute)
				}
				if i >= tc.previous+tc.success {
					status = "failed"
				}
				if err := db.Create(&model.TaskRun{TaskID: 1, Status: status, CreatedAt: stamp}).Error; err != nil {
					t.Fatal(err)
				}
			}
			c, err := Compute(db, &def, now)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			rate := string(fields["burn_rate_1h"])
			if tc.rate == "positive" && (c.BurnRate1h == nil || math.Abs(*c.BurnRate1h-100) > 1e-6) {
				t.Fatalf("all hourly samples failed, expected burn 100, got %s", rate)
			}
			// Simulate an earlier poll with a high burn. The next empty hour
			// must withdraw that sample without dropping a valid long window.
			id := strconv.Itoa(int(def.ID))
			sloBurnRate.WithLabelValues(id).Set(100)
			sink := &recordingSink{}
			NewEvaluator(db, sink).evaluateAll(now)
			if published := sloBurnRate.DeleteLabelValues(id); published != (tc.status != StatusInsufficient && tc.rate != "null") {
				t.Errorf("unexpected hourly metric presence: %t", published)
			}
			if published := sloObserved.DeleteLabelValues(id, def.MetricType); published != (tc.status != StatusInsufficient) {
				t.Errorf("unexpected long-window metric presence: %t", published)
			}
			t.Logf("long=%d status=%s observed=%v burn=%s alerts=%d", c.SampleCount, c.Status, c.Observed, rate, len(sink.raised))
			if c.Status != tc.status || len(sink.raised) != tc.alerts || tc.rate != "positive" && rate != tc.rate {
				t.Errorf("want status=%s burn=%s alerts=%d", tc.status, tc.rate, tc.alerts)
			}
		})
	}
}
