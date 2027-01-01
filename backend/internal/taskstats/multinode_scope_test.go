package taskstats

import (
	"context"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestMultinodeScopeBeforeStatisticsAggregation(t *testing.T) {
	db := openTaskStatsTestDB(t)
	tasks := []model.Task{
		{ID: 1, Name: "visible", NodeID: 1, ExecutorType: "composed", BackupSourcesJSON: `{"version":2,"sources":[{"id":"files","kind":"files","node_id":2,"path":"/visible","output":"files"}]}`},
		{ID: 2, Name: "hidden", NodeID: 1, ExecutorType: "composed", BackupSourcesJSON: `{"version":2,"sources":[{"id":"files","kind":"files","node_id":3,"path":"/hidden","output":"files"}]}`},
		{ID: 3, Name: "corrupt", NodeID: 1, ExecutorType: "composed", BackupSourcesJSON: `{}`},
	}
	for i := range tasks {
		if err := db.Create(&tasks[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 4, 21, 10, 0, 0, 0, time.UTC)
	finished := base.Add(10 * time.Second)
	seedTaskStatsRun(t, db, 1, "success", &finished, 100)
	seedTaskStatsRun(t, db, 2, "failed", &finished, 100)
	seedTaskStatsRun(t, db, 3, "failed", &finished, 100)
	req := taskStatsRequest("task.success_rate", "avg", base, base.Add(time.Hour))
	req.RestrictToNodeIDs([]uint{1, 2})
	result, err := Query(context.Background(), db, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Series) != 1 || len(result.Series[0].Points) != 1 || result.Series[0].Points[0].Value != 1 {
		t.Fatalf("inaccessible tasks affected aggregate: %+v", result)
	}
}
