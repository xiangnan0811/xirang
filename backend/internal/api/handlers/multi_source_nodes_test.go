package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
)

func TestMultiSourceNodesTaskVisibility(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.TaskLog{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatal(err)
	}
	nodes := []model.Node{
		{Name: "one", Host: "127.0.0.1", Username: "root", AuthType: "key", BackupDir: "one"},
		{Name: "two", Host: "127.0.0.2", Username: "root", AuthType: "key", BackupDir: "two"},
	}
	for i := range nodes {
		if err := db.Create(&nodes[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec("INSERT INTO node_owners(node_id, user_id) VALUES (?, ?)", nodes[0].ID, 7).Error; err != nil {
		t.Fatal(err)
	}
	encode := func(version int, sourceNode uint) string {
		t.Helper()
		raw, err := backupsource.Encode(backupsource.Config{Version: version, Sources: []backupsource.Source{{ID: "files", Kind: backupsource.KindFiles, NodeID: sourceNode, Path: "/srv/data", Output: "data"}}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	legacy := model.Task{Name: "legacy", NodeID: nodes[0].ID, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: encode(1, 0)}
	multi := model.Task{Name: "multi", NodeID: nodes[0].ID, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: encode(2, nodes[1].ID)}
	for _, entity := range []*model.Task{&legacy, &multi} {
		if err := db.Create(entity).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, node := range nodes {
		if err := db.Create(&model.TaskBackupSourceNode{TaskID: multi.ID, NodeID: node.ID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	run := model.TaskRun{TaskID: multi.ID, TriggerType: "manual", Status: "failed"}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		if err := db.Create(&model.TaskRunSourceNode{RunID: run.ID, NodeID: node.ID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "operator")
		c.Set(middleware.CtxUserID, uint(7))
		c.Next()
	})
	h := NewTaskHandler(db, nil)
	router.GET("/tasks", h.List)
	router.GET("/tasks/:id", middleware.OwnershipTaskCheck(db), h.Get)
	router.GET("/tasks/:id/logs", h.Logs)
	router.POST("/tasks/batch-trigger", h.BatchTrigger)
	runs := NewTaskRunHandler(db)
	router.GET("/tasks/:id/runs", runs.ListByTask)
	router.GET("/task-runs/:id", runs.Get)
	router.GET("/task-runs/:id/logs", runs.Logs)
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		out := httptest.NewRecorder()
		router.ServeHTTP(out, httptest.NewRequest(http.MethodGet, path, nil))
		return out
	}
	response := get(fmt.Sprintf("/tasks/%d", multi.ID))
	if response.Code != http.StatusForbidden {
		t.Fatalf("partial owner detail: %d %s", response.Code, response.Body.String())
	}
	response = get(fmt.Sprintf("/tasks/%d/logs", multi.ID))
	if response.Code != http.StatusForbidden {
		t.Fatalf("partial owner logs: %d %s", response.Code, response.Body.String())
	}
	for _, path := range []string{fmt.Sprintf("/tasks/%d/runs", multi.ID), fmt.Sprintf("/task-runs/%d", run.ID), fmt.Sprintf("/task-runs/%d/logs", run.ID)} {
		response = get(path)
		if response.Code != http.StatusForbidden {
			t.Fatalf("partial owner %s: %d %s", path, response.Code, response.Body.String())
		}
	}
	batch := httptest.NewRecorder()
	batchBody := fmt.Sprintf(`{"task_ids":[%d]}`, multi.ID)
	router.ServeHTTP(batch, httptest.NewRequest(http.MethodPost, "/tasks/batch-trigger", strings.NewReader(batchBody)))
	var batchResponse struct {
		Data struct {
			Results []struct {
				Error string `json:"error"`
			} `json:"results"`
		} `json:"data"`
	}
	if batch.Code != http.StatusOK || json.Unmarshal(batch.Body.Bytes(), &batchResponse) != nil || len(batchResponse.Data.Results) != 1 || batchResponse.Data.Results[0].Error != "无权操作该任务" {
		t.Fatalf("partial owner batch: %d %s", batch.Code, batch.Body.String())
	}
	response = get("/tasks")
	var page struct {
		Data []struct {
			ID uint `json:"id"`
		} `json:"data"`
		Total int `json:"total"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil || len(page.Data) != 1 || page.Data[0].ID != legacy.ID {
		t.Fatalf("partial owner list: %d %s", response.Code, response.Body.String())
	}
	if err := db.Exec("INSERT INTO node_owners(node_id, user_id) VALUES (?, ?)", nodes[1].ID, 7).Error; err != nil {
		t.Fatal(err)
	}
	response = get(fmt.Sprintf("/tasks/%d", multi.ID))
	if response.Code != http.StatusOK {
		t.Fatalf("complete owner detail: %d %s", response.Code, response.Body.String())
	}
	for _, path := range []string{fmt.Sprintf("/tasks/%d/runs", multi.ID), fmt.Sprintf("/task-runs/%d", run.ID), fmt.Sprintf("/task-runs/%d/logs", run.ID)} {
		response = get(path)
		if response.Code != http.StatusOK {
			t.Fatalf("complete owner %s: %d %s", path, response.Code, response.Body.String())
		}
	}
	response = get("/tasks")
	page.Data = nil
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil || len(page.Data) != 2 {
		t.Fatalf("complete owner list: %d %s", response.Code, response.Body.String())
	}
}
