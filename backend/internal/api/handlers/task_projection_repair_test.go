package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	taskPkg "xirang/backend/internal/task"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func TestTaskActivityProjectionUsesCurrentNodeAndAllActiveStatuses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "activity-node", Host: "activity", Username: "root", AuthType: "key", BackupDir: "activity"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	tasks := []model.Task{
		{Name: "pending restore", NodeID: node.ID, ExecutorType: "command", Command: "true", Status: "success"},
		{Name: "running zero", NodeID: node.ID, ExecutorType: "command", Command: "true", Status: "success"},
		{Name: "retrying", NodeID: node.ID, ExecutorType: "command", Command: "true", Status: "success"},
		{Name: "inactive", NodeID: node.ID, ExecutorType: "command", Command: "true", Status: "running"},
	}
	for i := range tasks {
		if err := db.Create(&tasks[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	runs := []model.TaskRun{
		{TaskID: tasks[0].ID, Status: model.TaskRunStatusPending, TriggerType: "restore", Progress: 77},
		{TaskID: tasks[1].ID, Status: model.TaskRunStatusRunning, TriggerType: "restore", Progress: 0, StartedAt: &started},
		{TaskID: tasks[2].ID, Status: model.TaskRunStatusRetrying, TriggerType: "manual"},
		{TaskID: tasks[3].ID, Status: model.TaskRunStatusRunning, TriggerType: "manual", Progress: 99},
	}
	for i := range runs {
		if err := db.Create(&runs[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", runs[3].ID).UpdateColumn("node_id_snapshot", node.ID+1).Error; err != nil {
		t.Fatal(err)
	}
	// A later queued attempt must not steal the running attempt's status or progress.
	if err := db.Create(&model.TaskRun{TaskID: tasks[1].ID, Status: model.TaskRunStatusPending, TriggerType: "manual", Progress: 90}).Error; err != nil {
		t.Fatal(err)
	}
	handler := NewTaskHandler(db, nil)
	router := withAdminRole(gin.New())
	router.GET("/tasks", handler.List)
	router.GET("/tasks/:id", handler.Get)
	check := func(data map[string]json.RawMessage, active bool, progress, status string, hasStarted bool) {
		t.Helper()
		if string(data["has_active_run"]) != fmt.Sprint(active) || string(data["progress"]) != progress || string(data["active_run_status"]) != status {
			t.Fatalf("activity=%s progress=%s status=%s, want %v %s %s", data["has_active_run"], data["progress"], data["active_run_status"], active, progress, status)
		}
		var got time.Time
		if hasStarted {
			if err := json.Unmarshal(data["active_started_at"], &got); err != nil || !got.Equal(started) {
				t.Fatalf("start=%s err=%v", data["active_started_at"], err)
			}
		} else if len(data["active_started_at"]) != 0 {
			t.Fatalf("unexpected start=%s", data["active_started_at"])
		}
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/tasks?page_size=100", nil))
	var list struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &list) != nil || len(list.Data) != len(tasks) {
		t.Fatalf("list status=%d body=%s", response.Code, response.Body.String())
	}
	byID := make(map[uint]map[string]json.RawMessage)
	for _, row := range list.Data {
		var id uint
		if err := json.Unmarshal(row["id"], &id); err != nil {
			t.Fatal(err)
		}
		byID[id] = row
	}
	for i, entity := range tasks {
		wantProgress := ""
		if i == 1 {
			wantProgress = "0"
		}
		statuses := []string{`"pending"`, `"running"`, `"retrying"`, ""}
		check(byID[entity.ID], i < 3, wantProgress, statuses[i], i == 1)
		response = httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", entity.ID), nil))
		var detail struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &detail) != nil {
			t.Fatalf("detail status=%d body=%s", response.Code, response.Body.String())
		}
		check(detail.Data, i < 3, wantProgress, statuses[i], i == 1)
	}
}

func TestTaskPreviewRequiresAdminAndLiveFeature(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.NodeOwner{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "preview-node", Host: "preview", Username: "root", AuthType: "key", BackupDir: "preview"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: node.ID, UserID: 42}).Error; err != nil {
		t.Fatal(err)
	}
	entity := model.Task{Name: "preview", NodeID: node.ID, ExecutorType: "rsync", RsyncSource: "/source", RsyncTarget: "/target"}
	if err := db.Create(&entity).Error; err != nil {
		t.Fatal(err)
	}
	service := &taskRsyncVersioningServiceStub{summaryResult: backupasset.RsyncVersioningSummary{
		Mode: backupasset.PublicationLegacyMutable, State: backupasset.RsyncVersioningLegacy,
		ReasonCode: backupasset.RsyncVersioningReasonLegacy, CapabilityRevision: 2, TaskRevision: "1",
		PreviewRecoveryPointID: strings.Repeat("a", 32), PreviewBrowseState: "browsable",
	}}
	for _, tc := range []struct {
		name, role string
		live       bool
		err        error
		want       bool
	}{
		{"admin live", "admin", true, nil, true},
		{"admin disabled", "admin", false, nil, false},
		{"admin unavailable", "admin", true, errors.New("private"), false},
		{"operator live", "operator", true, nil, false},
		{"viewer live", "viewer", true, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := NewTaskHandler(db, nil).WithRsyncVersioningService(service).WithPreviewFeatureLive(func() (bool, error) { return tc.live, tc.err })
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Set(middleware.CtxRole, tc.role)
				c.Set(middleware.CtxUserID, uint(42))
				c.Next()
			})
			router.GET("/tasks", handler.List)
			router.GET("/tasks/:id", handler.Get)
			for _, path := range []string{"/tasks", fmt.Sprintf("/tasks/%d", entity.ID)} {
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
				if response.Code != http.StatusOK {
					t.Fatalf("path=%s status=%d body=%s", path, response.Code, response.Body.String())
				}
				for _, field := range []string{"preview_recovery_point_id", "preview_browse_state"} {
					if strings.Contains(response.Body.String(), field) != tc.want {
						t.Errorf("path=%s field=%s body=%s", path, field, response.Body.String())
					}
				}
			}
		})
	}
}

func TestTaskPauseClassifiesPartialOutcomesSafely(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name    string
		err     error
		status  int
		message string
	}{
		{"conflict", fmt.Errorf("secret: %w", taskPkg.ErrPauseCancellationConflict), http.StatusConflict, "任务已暂停"},
		{"unavailable", fmt.Errorf("secret: %w", taskPkg.ErrPauseCancellationUnavailable), http.StatusServiceUnavailable, "任务已暂停"},
		{"not found", fmt.Errorf("secret: %w", gorm.ErrRecordNotFound), http.StatusNotFound, "任务不存在"},
		{"internal", errors.New("secret"), http.StatusInternalServerError, ""},
		{"empty body", nil, http.StatusOK, "paused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			router.POST("/tasks/:id/pause", NewTaskHandler(nil, &pauseRestoreMockRunner{pauseErr: tc.err}).Pause)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/tasks/1/pause", nil))
			if response.Code != tc.status || strings.Contains(response.Body.String(), "secret") || !strings.Contains(response.Body.String(), tc.message) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestTaskRestoreRejectsInvalidUnicodeWithoutLosingValidReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, body, target string
		valid              bool
	}{
		{"invalid UTF8", "{\"target_path\":\"/" + string([]byte{0xff}) + "\"}", "", false},
		{"lone high", `{"target_path":"/\ud800"}`, "", false},
		{"lone low", `{"target_path":"/\udc00"}`, "", false},
		{"wrong pair", `{"target_path":"/\ud800\u0041"}`, "", false},
		{"literal replacement", `{"target_path":"/�"}`, "/�", true},
		{"escaped replacement", `{"target_path":"/\ufffd"}`, "/�", true},
		{"valid pair", `{"target_path":"/\ud83d\ude00"}`, "/😀", true},
		{"literal escape", `{"target_path":"/\\ud800"}`, `/\ud800`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseRestoreTargetPath([]byte(tc.body))
			if ok != tc.valid || got != tc.target {
				t.Fatalf("got %q valid=%v", got, ok)
			}
		})
	}
}

func TestTaskWritesRedactPreviewAndOmitActivity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name string
		role string
		live bool
	}{
		{"admin disabled", "admin", false},
		{"operator live", "operator", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openTaskHandlerTestDB(t)
			if err := db.AutoMigrate(&model.Node{}, &model.NodeOwner{}, &model.Task{}); err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&model.User{ID: 42, Username: "write-preview-user", Role: tc.role, PasswordHash: "fixture"}).Error; err != nil {
				t.Fatal(err)
			}
			node := model.Node{Name: "write-preview", Host: "write-preview", Username: "root", AuthType: "key", BackupDir: "write-preview"}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&model.NodeOwner{NodeID: node.ID, UserID: 42}).Error; err != nil {
				t.Fatal(err)
			}
			service := &taskRsyncVersioningServiceStub{summaryResult: backupasset.RsyncVersioningSummary{
				Mode: backupasset.PublicationLegacyMutable, State: backupasset.RsyncVersioningLegacy,
				ReasonCode: backupasset.RsyncVersioningReasonLegacy, CapabilityRevision: 2, TaskRevision: "1",
				PreviewRecoveryPointID: strings.Repeat("a", 32), PreviewBrowseState: "browsable",
			}}
			handler := NewTaskHandler(db, &mockTaskRunner{}).WithRsyncVersioningService(service).WithPreviewFeatureLive(func() (bool, error) { return tc.live, nil })
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Set(middleware.CtxRole, tc.role)
				c.Set(middleware.CtxUserID, uint(42))
				c.Next()
			})
			router.POST("/tasks", handler.Create)
			router.PUT("/tasks/:id", handler.Update)
			body := fmt.Sprintf(`{"name":"write-preview","node_id":%d,"executor_type":"rsync","rsync_source":"/data/src","rsync_target":"/backup/dst","cron_spec":""}`, node.ID)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(body)))
			if response.Code != http.StatusCreated {
				t.Fatalf("create status=%d body=%s", response.Code, response.Body.String())
			}
			var created struct {
				Data struct {
					ID       uint   `json:"id"`
					Revision string `json:"revision"`
				} `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
				t.Fatal(err)
			}
			check := func(body string) {
				t.Helper()
				if !strings.Contains(body, `"rsync_publication"`) || strings.Contains(body, "preview_recovery_point_id") || strings.Contains(body, "preview_browse_state") || strings.Contains(body, "has_active_run") {
					t.Errorf("unsafe partial response: %s", body)
				}
			}
			check(response.Body.String())
			response = httptest.NewRecorder()
			body = fmt.Sprintf(`{"expected_revision":%q,"name":"write-preview-updated"}`, created.Data.Revision)
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/tasks/%d", created.Data.ID), strings.NewReader(body)))
			if response.Code != http.StatusOK {
				t.Fatalf("update status=%d body=%s", response.Code, response.Body.String())
			}
			check(response.Body.String())
		})
	}
}
