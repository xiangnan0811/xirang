package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
)

func TestTaskActivityDrillRequiresSandboxOwnership(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.NodeOwner{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatal(err)
	}
	source := model.Node{Name: "activity-source", Host: "source", Username: "root", AuthType: "key", BackupDir: "source"}
	sandbox := model.Node{Name: "activity-sandbox", Host: "sandbox", Username: "root", AuthType: "key", BackupDir: "sandbox"}
	for _, node := range []*model.Node{&source, &sandbox} {
		if err := db.Create(node).Error; err != nil {
			t.Fatal(err)
		}
	}
	task := model.Task{Name: "drill activity", NodeID: source.ID, ExecutorType: "rsync"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: source.ID, Status: "running", TriggerType: "drill", Progress: 51}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: source.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.RestoreDrillEvidence{TaskID: task.ID, TaskRunID: run.ID, SandboxNodeID: sandbox.ID}).Error; err != nil {
		t.Fatal(err)
	}
	role := "operator"
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(middleware.CtxRole, role); c.Set(middleware.CtxUserID, uint(42)); c.Next() })
	router.GET("/tasks/:id", NewTaskHandler(db, nil).Get)
	check := func(active bool, progress string) {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", task.ID), nil))
		var body struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil || string(body.Data["has_active_run"]) != fmt.Sprint(active) || string(body.Data["progress"]) != progress {
			t.Fatalf("activity response=%d %s", response.Code, response.Body.String())
		}
		wantStatus := ""
		if active {
			wantStatus = `"running"`
		}
		if string(body.Data["active_run_status"]) != wantStatus || len(body.Data["active_started_at"]) != 0 {
			t.Fatalf("activity metadata response=%d %s", response.Code, response.Body.String())
		}
	}
	check(false, "")
	role = "admin"
	check(true, "51")
	role = "operator"
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: sandbox.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check(true, "51")
}

func TestTaskRepairTimelineProjection(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testTaskRepairTimelineProjection(t, openTaskHandlerTestDB(t)) })
	t.Run("postgres", func(t *testing.T) { testTaskRepairTimelineProjection(t, openBackupHealthPostgresTestDB(t)) })
}

func testTaskRepairTimelineProjection(t *testing.T, db *gorm.DB) {
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.DatabaseBackupRepair{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "timeline", Host: "timeline", Username: "root", AuthType: "key", BackupDir: "timeline"}
	policy := model.Policy{Name: "timeline", Enabled: true}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatal(err)
	}
	ready := time.Date(2025, 1, 2, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name                                           string
		created, finished                              time.Time
		want                                           string
		status                                         string
		active, newer, foreign, newerForeign, retarget bool
	}{
		{name: "old failure", created: ready.Add(-2 * time.Hour), finished: ready.Add(-time.Hour), want: "before_repair"},
		{name: "new failure", created: ready.Add(time.Hour), finished: ready.Add(2 * time.Hour), want: "after_repair"},
		{name: "new success", created: ready.Add(time.Hour), finished: ready.Add(2 * time.Hour), status: "success", want: "after_repair"},
		{name: "finish ties", created: ready.Add(-time.Hour), finished: ready, want: "unknown"},
		{name: "start ties", created: ready, finished: ready.Add(time.Hour), want: "unknown"},
		{name: "crosses boundary", created: ready.Add(-time.Hour), finished: ready.Add(time.Hour), want: "unknown"},
		{name: "contradictory times", created: ready.Add(-time.Hour), finished: ready.Add(-2 * time.Hour), want: "unknown"},
		{name: "active restore", created: ready.Add(-2 * time.Hour), finished: ready.Add(-time.Hour), active: true, want: "unknown"},
		{name: "newer incomplete backup", created: ready.Add(-2 * time.Hour), finished: ready.Add(-time.Hour), newer: true, want: "unknown"},
		{name: "different node", created: ready.Add(-2 * time.Hour), finished: ready.Add(-time.Hour), foreign: true, want: "unknown"},
		{name: "newer different node", created: ready.Add(-2 * time.Hour), finished: ready.Add(-time.Hour), newerForeign: true, want: "unknown"},
		{name: "changed target", created: ready.Add(-2 * time.Hour), finished: ready.Add(-time.Hour), retarget: true, want: ""},
	}
	router := withAdminRole(gin.New())
	handler := NewTaskHandler(db, nil)
	router.GET("/tasks", handler.List)
	router.GET("/tasks/:id", handler.Get)
	expected := map[uint]struct {
		relation string
		status   string
		runID    uint
	}{}
	for i, tc := range tests {
		target := fmt.Sprintf("/backup/%d", i)
		entity := model.Task{Name: tc.name, NodeID: node.ID, PolicyID: &policy.ID, Source: "policy", ExecutorType: "rsync", RsyncTarget: target, Status: "failed", LastError: "original failure"}
		if err := db.Create(&entity).Error; err != nil {
			t.Fatal(err)
		}
		repair := model.DatabaseBackupRepair{TaskID: entity.ID, NodeID: node.ID, PolicyID: policy.ID, NewTarget: target, State: "ready", CreatedAt: ready.Add(-time.Minute), UpdatedAt: ready}
		if err := db.Create(&repair).Error; err != nil {
			t.Fatal(err)
		}
		status := tc.status
		if status == "" {
			status = "failed"
		}
		run := model.TaskRun{TaskID: entity.ID, NodeIDSnapshot: node.ID, TriggerType: "manual", Status: status, CreatedAt: tc.created, FinishedAt: &tc.finished, LastError: "original failure"}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		if tc.foreign {
			if err := db.Model(&run).UpdateColumn("node_id_snapshot", node.ID+1).Error; err != nil {
				t.Fatal(err)
			}
		}
		if tc.active || tc.newer {
			trigger, status := "restore", "running"
			if tc.newer {
				trigger, status = "manual", "pending"
			}
			later := model.TaskRun{TaskID: entity.ID, NodeIDSnapshot: node.ID, TriggerType: trigger, Status: status, CreatedAt: ready.Add(time.Hour)}
			if err := db.Create(&later).Error; err != nil {
				t.Fatal(err)
			}
		}
		if tc.newerForeign {
			later := model.TaskRun{TaskID: entity.ID, NodeIDSnapshot: node.ID, TriggerType: "manual", Status: "failed", CreatedAt: ready.Add(time.Hour)}
			if err := db.Create(&later).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&later).UpdateColumn("node_id_snapshot", node.ID+1).Error; err != nil {
				t.Fatal(err)
			}
		}
		if tc.retarget {
			if err := db.Model(&entity).UpdateColumn("rsync_target", target+"-changed").Error; err != nil {
				t.Fatal(err)
			}
		}
		runID := run.ID
		if tc.foreign {
			runID = 0
		}
		expected[entity.ID] = struct {
			relation string
			status   string
			runID    uint
		}{tc.want, status, runID}
	}
	check := func(row map[string]json.RawMessage) {
		t.Helper()
		var id, runID uint
		if err := json.Unmarshal(row["id"], &id); err != nil {
			t.Fatal(err)
		}
		want := expected[id]
		if len(row["last_finished_run_id"]) > 0 {
			if err := json.Unmarshal(row["last_finished_run_id"], &runID); err != nil {
				t.Fatal(err)
			}
		}
		if runID != want.runID {
			t.Fatalf("task %d: last run %d want %d", id, runID, want.runID)
		}
		if want.runID != 0 && string(row["last_finished_status"]) != fmt.Sprintf("%q", want.status) {
			t.Fatalf("task %d lost terminal status: %s", id, row["last_finished_status"])
		}
		if string(row["last_error"]) != `"original failure"` {
			t.Fatalf("task %d lost original error: %s", id, row["last_error"])
		}
		var repair struct {
			Relation string    `json:"last_finished_relation"`
			State    string    `json:"state"`
			ReadyAt  time.Time `json:"ready_at"`
		}
		if want.relation == "" {
			if len(row["database_repair"]) != 0 {
				t.Fatalf("task %d exposed stale repair: %s", id, row["database_repair"])
			}
			return
		}
		if err := json.Unmarshal(row["database_repair"], &repair); err != nil {
			t.Fatal(err)
		}
		if repair.Relation != want.relation || repair.State != "ready" || !repair.ReadyAt.Equal(ready) {
			t.Fatalf("task %d repair=%+v want %s", id, repair, want.relation)
		}
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/tasks?page_size=100", nil))
	var list struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &list) != nil || len(list.Data) != len(tests) {
		t.Fatalf("list %d %s", response.Code, response.Body.String())
	}
	for _, row := range list.Data {
		check(row)
	}
	for id := range expected {
		response = httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", id), nil))
		var detail struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &detail) != nil {
			t.Fatalf("detail %d %s", response.Code, response.Body.String())
		}
		check(detail.Data)
	}
}
