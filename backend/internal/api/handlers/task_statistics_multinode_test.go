package handlers

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestStatisticsExplicitMultinodeTaskRequiresEveryNode(t *testing.T) {
	db := openTaskStatisticsHandlerDB(t)
	task := model.Task{ID: 1, Name: "multi", NodeID: 1, ExecutorType: "composed", BackupSourcesJSON: `{"version":2,"sources":[{"id":"files","kind":"files","node_id":2,"path":"/srv/data","output":"files"}]}`}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: 1, UserID: 7}).Error; err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 4, 21, 10, 0, 0, 0, time.UTC)
	body := fmt.Sprintf(`{"metric":"task.success_rate","filters":{"task_ids":[1]},"aggregation":"avg","start":"%s","end":"%s"}`, base.Format(time.RFC3339), base.Add(time.Hour).Format(time.RFC3339))
	router := newTaskStatisticsHandlerRouter(t, db, 7, "operator")
	response := performTaskStatisticsRequest(t, router, body)
	if response.Code != http.StatusForbidden {
		t.Fatalf("partial ownership: status=%d body=%s", response.Code, response.Body.String())
	}
	if err := db.Create(&model.NodeOwner{NodeID: 2, UserID: 7}).Error; err != nil {
		t.Fatal(err)
	}
	response = performTaskStatisticsRequest(t, router, body)
	if response.Code != http.StatusOK {
		t.Fatalf("full ownership: status=%d body=%s", response.Code, response.Body.String())
	}
}
