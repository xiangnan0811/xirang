package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
)

func TestTaskRunDiagnosticResponsesPreserveFactsAndRedactUnknownValues(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "diagnostic-node", Host: "localhost", Username: "root", AuthType: "key", BackupDir: "diagnostic-node"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	taskEntity := model.Task{Name: "diagnostic-task", NodeID: node.ID, ExecutorType: "rsync", Status: "failed"}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatal(err)
	}
	old := model.TaskRun{TaskID: taskEntity.ID, Status: "failed", TriggerType: "manual", LastError: "backup asset operation forbidden: legacy_fallback_blocked"}
	retry := model.TaskRun{TaskID: taskEntity.ID, Status: "failed", TriggerType: "retry", DiagnosticJSON: `{"stage":"admission","reason":"legacy_fallback_blocked","protection_reason":"installation_managed_history","write_started":false,"app_profile":"/private/secret","extra":"secret-token"}`}
	for _, run := range []*model.TaskRun{&old, &retry} {
		if err := db.Create(run).Error; err != nil {
			t.Fatal(err)
		}
	}
	handler := NewTaskRunHandler(db)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	router.GET("/tasks/:id/runs", handler.ListByTask)
	router.GET("/task-runs/:id", handler.Get)

	request := func(path string) map[string]any {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d: %s", path, response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "secret") || strings.Contains(response.Body.String(), "diagnostic_json") {
			t.Fatalf("unfiltered diagnostic: %s", response.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	list := request(fmt.Sprintf("/tasks/%d/runs?page_size=100", taskEntity.ID))
	runs := list["data"].([]any)
	if len(runs) != 2 {
		t.Fatalf("expected both attempts, got %v", runs)
	}
	for _, item := range runs {
		run := item.(map[string]any)
		if run["trigger_type"] == "manual" {
			if _, ok := run["diagnostic"]; ok {
				t.Fatalf("historical run invented a diagnostic: %v", run)
			}
			if run["legacy_reason"] != "legacy_fallback_blocked" {
				t.Fatalf("historical reason missing: %v", run)
			}
			continue
		}
		diagnostic := run["diagnostic"].(map[string]any)
		if run["trigger_type"] != "retry" || diagnostic["protection_reason"] != "installation_managed_history" || diagnostic["write_started"] != false {
			t.Fatalf("retry facts missing: %v", run)
		}
		if _, ok := diagnostic["verified"]; ok {
			t.Fatalf("unobserved verification was invented: %v", diagnostic)
		}
	}
	detail := request(fmt.Sprintf("/task-runs/%d", retry.ID))["data"].(map[string]any)
	if detail["diagnostic"].(map[string]any)["stage"] != "admission" {
		t.Fatalf("detail diagnostic missing: %v", detail)
	}
	oldDetail := request(fmt.Sprintf("/task-runs/%d", old.ID))["data"].(map[string]any)
	if oldDetail["legacy_reason"] != "legacy_fallback_blocked" {
		t.Fatalf("detail historical reason missing: %v", oldDetail)
	}
	var stored model.TaskRun
	if err := db.First(&stored, old.ID).Error; err != nil || stored.DiagnosticJSON != "" || stored.LastError != old.LastError {
		t.Fatalf("historical classification changed stored row: %+v, %v", stored, err)
	}
}

func TestHistoricalTaskRunReasonMatchesOnlyKnownUnambiguousErrors(t *testing.T) {
	for _, test := range []struct {
		name, raw, diagnostic, want string
	}{
		{"fallback", "backup asset operation forbidden: legacy_fallback_blocked", "", "legacy_fallback_blocked"},
		{"directory", "数据库导出物未能纳入备份，已停止传输。Rsync 捕获证据生成失败: rsync export requires a directory source", "", "rsync_export_requires_directory"},
		{"unrelated text", "remote says: backup asset operation forbidden: legacy_fallback_blocked", "", ""},
		{"suffix", "rsync export requires a directory source: /private/file", "", ""},
		{"snapshot", "backup asset operation forbidden: legacy_fallback_blocked", `{"stage":"admission"}`, ""},
		{"malformed snapshot", "backup asset operation forbidden: legacy_fallback_blocked", "invalid", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := model.TaskRun{LastError: test.raw, DiagnosticJSON: test.diagnostic}
			if got := sanitizeTaskRunForResponse(run).LegacyReason; got != test.want {
				t.Fatalf("reason=%q, want %q", got, test.want)
			}
		})
	}
}
