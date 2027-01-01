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

func TestTaskAndRunLogsPreserveOnlyTrustedExportEvents(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskRun{}, &model.TaskLog{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatal(err)
	}
	entity := model.Task{Name: "task", NodeID: 1, ExecutorType: "rsync"}
	if err := db.Create(&entity).Error; err != nil {
		t.Fatal(err)
	}
	const event = "本次备份将纳入并核验数据库导出物 .xirang-postgres.sql"
	run := model.TaskRun{TaskID: entity.ID, TriggerType: "manual", Status: "failed", LastError: event}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	for _, message := range []string{event, event + ".example.com"} {
		if err := db.Create(&model.TaskLog{TaskID: entity.ID, TaskRunID: &run.ID, Level: "info", Message: message}).Error; err != nil {
			t.Fatal(err)
		}
	}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	r.GET("/tasks/:id/logs", NewTaskHandler(db, nil).Logs)
	h := NewTaskRunHandler(db)
	r.GET("/task-runs/:id", h.Get)
	r.GET("/task-runs/:id/logs", h.Logs)
	for _, path := range []string{fmt.Sprintf("/tasks/%d/logs", entity.ID), fmt.Sprintf("/task-runs/%d/logs", run.ID)} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var response struct {
			Data []model.TaskLog `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK || len(response.Data) != 2 {
			t.Fatalf("%s: %d %s err=%v", path, rec.Code, rec.Body.String(), err)
		}
		if response.Data[1].Message != event || strings.Contains(response.Data[0].Message, ".example.com") {
			t.Fatalf("%s: %+v", path, response.Data)
		}
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/task-runs/%d", run.ID), nil))
	var detail struct {
		Data struct {
			LastError string `json:"last_error"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil || rec.Code != http.StatusOK || detail.Data.LastError == event {
		t.Fatalf("detail: %d %s err=%v", rec.Code, rec.Body.String(), err)
	}
}

func TestNonBackupRunsNeverExposeExactBackupPoint(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatal(err)
	}
	entity := model.Task{Name: "task", NodeID: 1, ExecutorType: "rsync"}
	if err := db.Create(&entity).Error; err != nil {
		t.Fatal(err)
	}
	spy := &taskRunComposedLookupSpy{pointID: strings.Repeat("a", 32)}
	h := NewTaskRunHandler(db)
	h.SetComposedPointLookup(spy)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Set("userID", uint(33)); c.Next() })
	r.GET("/task-runs/:id", h.Get)
	for _, trigger := range []string{"restore", "drill", "migration"} {
		run := model.TaskRun{TaskID: entity.ID, TriggerType: trigger, Status: "success"}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/task-runs/%d", run.ID), nil))
		if rec.Code != http.StatusOK || spy.calls != 0 || strings.Contains(rec.Body.String(), "recovery_point_id") {
			t.Fatalf("trigger %s: status=%d calls=%d body=%s", trigger, rec.Code, spy.calls, rec.Body.String())
		}
	}
}

func TestDrillRunRejectsMissingOrMismatchedOwnershipEvidence(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.TaskRun{}, &model.TaskLog{}, &model.RestoreDrillEvidence{}, &model.NodeOwner{}, &model.TaskBackupSourceNode{}, &model.TaskRunSourceNode{}); err != nil {
		t.Fatal(err)
	}
	entity := model.Task{Name: "task", NodeID: 1, ExecutorType: "rsync"}
	if err := db.Create(&entity).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: 33, NodeID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	runs := []model.TaskRun{
		{TaskID: entity.ID, TriggerType: "drill", Status: "failed"},
		{TaskID: entity.ID, NodeIDSnapshot: 2, TriggerType: "drill", Status: "failed"},
		{TaskID: entity.ID, NodeIDSnapshot: 1, TriggerType: "drill", Status: "failed"},
	}
	for i := range runs {
		if i == 1 {
			if err := db.Model(&entity).Update("node_id", 2).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Create(&runs[i]).Error; err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			continue
		} // No sandbox evidence exists yet.
		if i == 1 {
			if err := db.Model(&entity).Update("node_id", 1).Error; err != nil {
				t.Fatal(err)
			}
		}
		evidenceTask := entity.ID
		if i == 2 {
			evidenceTask++
		}
		if err := db.Create(&model.RestoreDrillEvidence{TaskID: evidenceTask, TaskRunID: runs[i].ID, SandboxNodeID: 1, SandboxPath: "/sandbox", Status: "failed"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	h := NewTaskRunHandler(db)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "operator"); c.Set("userID", uint(33)); c.Next() })
	r.GET("/tasks/:id/runs", h.ListByTask)
	r.GET("/task-runs/:id", h.Get)
	r.GET("/task-runs/:id/logs", h.Logs)
	for _, run := range runs {
		for _, suffix := range []string{"", "/logs"} {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/task-runs/%d%s", run.ID, suffix), nil))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("run %d%s: %d %s", run.ID, suffix, rec.Code, rec.Body.String())
			}
		}
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d/runs", entity.ID), nil))
	var response struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK || response.Total != 0 {
		t.Fatalf("filtered history: %d %s err=%v", rec.Code, rec.Body.String(), err)
	}
}

func TestDrillRunAndTaskLogsRequireBothOwners(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.TaskRun{}, &model.TaskLog{}, &model.RestoreDrillEvidence{}, &model.NodeOwner{}, &model.TaskBackupSourceNode{}, &model.TaskRunSourceNode{}); err != nil {
		t.Fatal(err)
	}
	source := model.Node{Name: "source", Host: "source", Username: "root", AuthType: "key", BackupDir: "source"}
	sandbox := model.Node{Name: "sandbox", Host: "sandbox", Username: "root", AuthType: "key", BackupDir: "sandbox"}
	for _, node := range []*model.Node{&source, &sandbox} {
		if err := db.Create(node).Error; err != nil {
			t.Fatal(err)
		}
	}
	taskEntity := model.Task{Name: "task", NodeID: source.ID, ExecutorType: "rsync"}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatal(err)
	}
	ordinary := model.TaskRun{TaskID: taskEntity.ID, NodeIDSnapshot: source.ID, TriggerType: "manual", Status: "failed", LastError: "ordinary failure"}
	drill := model.TaskRun{TaskID: taskEntity.ID, NodeIDSnapshot: source.ID, TriggerType: "drill", Status: "failed", LastError: "sandbox-sensitive-failure"}
	missing := model.TaskRun{TaskID: taskEntity.ID, NodeIDSnapshot: source.ID, TriggerType: "drill", Status: "success"}
	for _, run := range []*model.TaskRun{&ordinary, &drill, &missing} {
		if err := db.Create(run).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.RestoreDrillEvidence{TaskID: taskEntity.ID, TaskRunID: drill.ID, SandboxNodeID: sandbox.ID, SandboxPath: "/sandbox", Status: "failed"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, log := range []model.TaskLog{
		{TaskID: taskEntity.ID, TaskRunID: &ordinary.ID, Level: "error", Message: "ordinary log"},
		{TaskID: taskEntity.ID, TaskRunID: &drill.ID, Level: "error", Message: "drill private log"},
		{TaskID: taskEntity.ID, TaskRunID: &missing.ID, Level: "error", Message: "missing evidence log"},
	} {
		if err := db.Create(&log).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, owner := range []model.NodeOwner{{UserID: 11, NodeID: source.ID}, {UserID: 12, NodeID: sandbox.ID}, {UserID: 13, NodeID: source.ID}, {UserID: 13, NodeID: sandbox.ID}} {
		if err := db.Create(&owner).Error; err != nil {
			t.Fatal(err)
		}
	}
	h := NewTaskRunHandler(db)
	for _, tc := range []struct {
		name, role                              string
		user                                    uint
		listStatus, detailStatus, missingStatus int
		visibleDrill                            bool
	}{
		{"source only", "operator", 11, 200, 403, 403, false},
		{"sandbox only", "operator", 12, 403, 403, 403, false},
		{"both", "operator", 13, 200, 200, 403, true},
		{"admin", "admin", 0, 200, 200, 200, true},
		{"viewer", "viewer", 0, 200, 200, 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Use(func(c *gin.Context) { c.Set("role", tc.role); c.Set("userID", tc.user); c.Next() })
			r.GET("/tasks/:id/runs", middleware.OwnershipTaskCheck(db), h.ListByTask)
			r.GET("/tasks/:id/logs", middleware.OwnershipTaskCheck(db), NewTaskHandler(db, nil).Logs)
			r.GET("/task-runs/:id", h.Get)
			r.GET("/task-runs/:id/logs", h.Logs)
			get := func(path string, want int) string {
				t.Helper()
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				if rec.Code != want {
					t.Fatalf("%s: got %d want %d: %s", path, rec.Code, want, rec.Body.String())
				}
				return rec.Body.String()
			}
			body := get(fmt.Sprintf("/tasks/%d/runs?status=failed&page_size=1", taskEntity.ID), tc.listStatus)
			if tc.listStatus == 200 {
				var envelope struct {
					Data  []model.TaskRun `json:"data"`
					Total int             `json:"total"`
				}
				if err := json.Unmarshal([]byte(body), &envelope); err != nil {
					t.Fatal(err)
				}
				wantTotal := 1
				if tc.visibleDrill {
					wantTotal = 2
				}
				if envelope.Total != wantTotal || len(envelope.Data) != 1 {
					t.Fatalf("filtered pagination: %s", body)
				}
			}
			logs := get(fmt.Sprintf("/tasks/%d/logs?level=error&limit=1", taskEntity.ID), tc.listStatus)
			if tc.role == "operator" && tc.user == 11 && (!strings.Contains(logs, "ordinary log") || strings.Contains(logs, "drill")) {
				t.Fatalf("task logs: %s", logs)
			}
			get(fmt.Sprintf("/task-runs/%d", drill.ID), tc.detailStatus)
			get(fmt.Sprintf("/task-runs/%d/logs", drill.ID), tc.detailStatus)
			get(fmt.Sprintf("/task-runs/%d", missing.ID), tc.missingStatus)
			get(fmt.Sprintf("/task-runs/%d/logs", missing.ID), tc.missingStatus)
		})
	}
}
