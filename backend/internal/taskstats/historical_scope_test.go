package taskstats

import (
	"context"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestHistoricalRunSourcesFilterStatisticsBeforeAggregation(t *testing.T) {
	db := openTaskStatsTestDB(t)
	seedTaskStatsTask(t, db, 1, 1, "edited")
	seedTaskStatsTask(t, db, 2, 1, "other")
	base := time.Date(2026, 4, 21, 10, 0, 0, 0, time.UTC)
	finished := base.Add(10 * time.Second)
	legacy := model.TaskRun{TaskID: 1, Status: "success", FinishedAt: &finished, DurationMs: 100}
	started := finished.Add(-time.Second)
	history := model.TaskRun{TaskID: 1, Status: "failed", StartedAt: &started, FinishedAt: &finished, DurationMs: 900}
	for _, run := range []*model.TaskRun{&legacy, &history} {
		if err := db.Create(run).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, nodeID := range []uint{1, 2} {
		if err := db.Create(&model.TaskRunSourceNode{RunID: history.ID, NodeID: nodeID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	seedTaskStatsTraffic(t, db, 1, finished, 10)
	seedTaskStatsTraffic(t, db, 1, started, 20)
	seedTaskStatsTraffic(t, db, 2, finished, 50)
	if err := db.Create(&model.TaskBackupSourceNode{TaskID: 2, NodeID: 3}).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		metric, aggregation string
		owners              []uint
		want                float64
	}{
		{"task.success_rate", "avg", []uint{1}, 1},
		{"task.success_rate", "avg", []uint{1, 2}, 0.5},
		{"task.duration", "p95", []uint{1}, 100},
		{"task.duration", "p95", []uint{1, 2}, 900},
		{"task.throughput", "sum", []uint{1}, 10},
		{"task.throughput", "sum", []uint{1, 2}, 30},
	} {
		req := taskStatsRequest(tc.metric, tc.aggregation, base, base.Add(time.Hour))
		req.RestrictToNodeIDs(tc.owners)
		result, err := Query(context.Background(), db, req)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Series) != 1 || len(result.Series[0].Points) != 1 || result.Series[0].Points[0].Value != tc.want {
			t.Fatalf("%s owners=%v: %+v, want %v", tc.metric, tc.owners, result, tc.want)
		}
	}
	var sample model.TaskTrafficSample
	if err := db.Where("task_id = ? AND run_started_at = ?", 1, started).First(&sample).Error; err != nil {
		t.Fatal(err)
	}
	for _, nodeID := range []uint{1, 2} {
		if err := db.Create(&model.TrafficSampleSourceNode{SampleID: sample.ID, NodeID: nodeID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Where("run_id = ?", history.ID).Delete(&model.TaskRunSourceNode{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&history).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		owners []uint
		want   float64
	}{{[]uint{1}, 10}, {[]uint{1, 2}, 30}} {
		req := taskStatsRequest("task.throughput", "sum", base, base.Add(time.Hour))
		req.RestrictToNodeIDs(tc.owners)
		result, err := Query(context.Background(), db, req)
		if err != nil || len(result.Series) != 1 || len(result.Series[0].Points) != 1 || result.Series[0].Points[0].Value != tc.want {
			t.Fatalf("retained traffic owners=%v: %+v err=%v want=%v", tc.owners, result, err, tc.want)
		}
	}
}
