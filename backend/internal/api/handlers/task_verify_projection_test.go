package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
)

func TestTaskVerificationProjectsLatestBackupRun(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "verification-node", Host: "verification", Username: "root", AuthType: "key", BackupDir: "verification"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	type runSpec struct{ trigger, status, verify string }
	cases := []struct {
		name, stored, want string
		runs               []runSpec
	}{
		{"failed after success", "passed", "none", []runSpec{{"manual", "success", "passed"}, {"manual", "failed", "none"}, {"restore", "success", "passed"}, {"drill", "success", "passed"}}},
		{"failed cannot claim passed", "passed", "none", []runSpec{{"manual", "failed", "passed"}}},
		{"new success", "none", "passed", []runSpec{{"manual", "failed", "none"}, {"manual", "success", "passed"}, {"restore", "failed", "failed"}}},
		{"verification warning", "passed", "warning", []runSpec{{"manual", "warning", "warning"}}},
		{"running backup", "passed", "none", []runSpec{{"manual", "success", "passed"}, {"manual", "running", "none"}}},
		{"migration preserves backup check", "none", "passed", []runSpec{{"manual", "success", "passed"}, {"migration", "success", "none"}}},
		{"legacy failure without runs", "passed", "none", nil},
	}
	tasks := make([]model.Task, len(cases))
	var restoreID uint
	completed := time.Date(2026, 11, 30, 13, 23, 15, 0, time.UTC)
	var migratedID uint
	for i, tc := range cases {
		tasks[i] = model.Task{Name: tc.name, NodeID: node.ID, ExecutorType: "command", Status: "failed", VerifyStatus: tc.stored}
		if err := db.Create(&tasks[i]).Error; err != nil {
			t.Fatal(err)
		}
		for _, spec := range tc.runs {
			run := model.TaskRun{TaskID: tasks[i].ID, NodeIDSnapshot: node.ID, TriggerType: spec.trigger, Status: spec.status, VerifyStatus: spec.verify}
			if tc.name == "migration preserves backup check" {
				migratedID = tasks[i].ID
				run.FinishedAt = &completed
				run.DurationMs = 4200
				if spec.trigger == "migration" {
					later := completed.Add(time.Hour)
					run.FinishedAt = &later
					run.DurationMs = 75
				}
			}
			if err := db.Create(&run).Error; err != nil {
				t.Fatal(err)
			}
			if i == 0 && spec.trigger == "restore" {
				restoreID = run.ID
			}
		}
	}
	handler := NewTaskHandler(db, nil)
	router := withAdminRole(gin.New())
	router.GET("/tasks", handler.List)
	router.GET("/tasks/:id", handler.Get)
	router.GET("/task-runs/:id", NewTaskRunHandler(db).Get)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/tasks?page_size=100", nil))
	type projected struct {
		model.Task
		Finished time.Time `json:"last_finished_at"`
		Duration int64     `json:"last_duration_ms"`
	}
	checkTime := func(row projected) {
		if row.ID == migratedID && (!row.Finished.Equal(completed) || row.Duration != 4200) {
			t.Errorf("migration replaced backup time: %v / %d", row.Finished, row.Duration)
		}
	}
	var list struct {
		Data []projected `json:"data"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &list) != nil {
		t.Fatalf("list status=%d body=%s", response.Code, response.Body.String())
	}
	byID := make(map[uint]model.Task, len(list.Data))
	for _, row := range list.Data {
		checkTime(row)
		byID[row.ID] = row.Task
	}
	for i, tc := range cases {
		if got := byID[tasks[i].ID].VerifyStatus; got != tc.want {
			t.Errorf("%s list verification=%q, want %q", tc.name, got, tc.want)
		}
		response = httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", tasks[i].ID), nil))
		var detail struct {
			Data projected `json:"data"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &detail) != nil || detail.Data.VerifyStatus != tc.want {
			t.Errorf("%s detail status=%d body=%s, want verification %q", tc.name, response.Code, response.Body.String(), tc.want)
		}
		checkTime(detail.Data)
	}
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/task-runs/%d", restoreID), nil))
	var restore struct {
		Data model.TaskRun `json:"data"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &restore) != nil || restore.Data.VerifyStatus != "passed" {
		t.Fatalf("restore detail status=%d body=%s", response.Code, response.Body.String())
	}
	var prior model.TaskRun
	if err := db.Where("task_id = ? AND status = ?", tasks[0].ID, "success").Order("id").First(&prior).Error; err != nil || prior.VerifyStatus != "passed" {
		t.Fatalf("prior success changed: run=%+v err=%v", prior, err)
	}
}
