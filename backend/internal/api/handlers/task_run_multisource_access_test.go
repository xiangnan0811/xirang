package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
)

func TestHistoricalRunSourcesProtectHTTPLogsAndHistory(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.TaskRun{}, &model.TaskLog{}, &model.RestoreDrillEvidence{}, &model.NodeOwner{}, &model.TaskBackupSourceNode{}, &model.TaskRunSourceNode{}); err != nil {
		t.Fatal(err)
	}
	entity := model.Task{ID: 1, Name: "edited", NodeID: 1, ExecutorType: "local"}
	if err := db.Create(&entity).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: 7, NodeID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	legacy := model.TaskRun{TaskID: entity.ID, TriggerType: "manual", Status: "success"}
	historical := model.TaskRun{TaskID: entity.ID, TriggerType: "manual", Status: "failed"}
	for _, run := range []*model.TaskRun{&legacy, &historical} {
		if err := db.Create(run).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, nodeID := range []uint{1, 2} {
		if err := db.Create(&model.TaskRunSourceNode{RunID: historical.ID, NodeID: nodeID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, log := range []model.TaskLog{{TaskID: entity.ID, TaskRunID: &legacy.ID, Level: "info", Message: "ordinary log"}, {TaskID: entity.ID, TaskRunID: &historical.ID, Level: "info", Message: "private log"}} {
		if err := db.Create(&log).Error; err != nil {
			t.Fatal(err)
		}
	}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "operator")
		c.Set(middleware.CtxUserID, uint(7))
		c.Next()
	})
	h := NewTaskRunHandler(db)
	r.GET("/tasks/:id/runs", h.ListByTask)
	r.GET("/tasks/:id/logs", NewTaskHandler(db, nil).Logs)
	r.GET("/task-runs/:id", h.Get)
	r.GET("/task-runs/:id/logs", h.Logs)
	get := func(path string, want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Fatalf("%s: status %d want %d: %s", path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.String()
	}
	check := func(visible bool) {
		t.Helper()
		body := get("/tasks/1/runs?page_size=1", http.StatusOK)
		var result struct {
			Total int             `json:"total"`
			Data  []model.TaskRun `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		wantTotal, wantID := 1, legacy.ID
		if visible {
			wantTotal, wantID = 2, historical.ID
		}
		if result.Total != wantTotal || len(result.Data) != 1 || result.Data[0].ID != wantID {
			t.Fatalf("history: %s", body)
		}
		logs := get("/tasks/1/logs?limit=1", http.StatusOK)
		if visible != strings.Contains(logs, "private log") || (!visible && !strings.Contains(logs, "ordinary log")) {
			t.Fatalf("logs: %s", logs)
		}
		want := http.StatusForbidden
		if visible {
			want = http.StatusOK
		}
		get(fmt.Sprintf("/task-runs/%d", historical.ID), want)
		get(fmt.Sprintf("/task-runs/%d/logs", historical.ID), want)
		get(fmt.Sprintf("/task-runs/%d", legacy.ID), http.StatusOK)
	}
	check(false)
	if err := db.Create(&model.NodeOwner{UserID: 7, NodeID: 2}).Error; err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := db.Where("user_id = ? AND node_id = ?", 7, 2).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := db.Create(&model.TaskBackupSourceNode{TaskID: entity.ID, NodeID: 2}).Error; err != nil {
		t.Fatal(err)
	}
	get("/tasks/1/logs", http.StatusForbidden)
	get(fmt.Sprintf("/task-runs/%d", legacy.ID), http.StatusForbidden)
}
