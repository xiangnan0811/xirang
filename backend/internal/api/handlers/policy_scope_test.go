package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"xirang/backend/internal/model"
)

func TestPolicyRequestScopeAndSourcePresence(t *testing.T) {
	var omitted, cleared policyRequest
	if err := json.Unmarshal([]byte(`{"name":"p","cron_spec":"0 2 * * *"}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if omitted.sourceSet || omitted.scopeSet || omitted.profileSet || omitted.preHookSet {
		t.Fatal("omitted fields must retain their current values")
	}
	if err := json.Unmarshal([]byte(`{"source_path":"","backup_scope":"database_only","pre_hook":""}`), &cleared); err != nil {
		t.Fatal(err)
	}
	if !cleared.sourceSet || !cleared.scopeSet || !cleared.preHookSet || cleared.SourcePath != "" || cleared.BackupScope != "database_only" {
		t.Fatalf("explicit clear lost: %+v", cleared)
	}
	if err := json.Unmarshal([]byte(`{"source_path":null}`), &cleared); err == nil {
		t.Fatal("null must not silently act as an omitted source")
	}
}

func TestPolicyScopeUpdateClearsSourceAndPreservesTarget(t *testing.T) {
	db := openPolicyHandlerTestDB(t)
	if err := db.AutoMigrate(&model.AppCredential{}); err != nil {
		t.Fatal(err)
	}
	credential := model.AppCredential{Name: "scope-credential", Type: "postgres", Config: `{}`}
	if err := db.Create(&credential).Error; err != nil {
		t.Fatal(err)
	}
	p := model.Policy{Name: "scope-policy", SourcePath: "/data", TargetPath: "/existing-target", CronSpec: "0 2 * * *", AppProfile: "postgres", AppCredentialID: &credential.ID}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	router.PUT("/policies/:id", NewPolicyHandler(db, nil).Update)
	body := `{"name":"scope-policy","cron_spec":"0 2 * * *","backup_scope":"database_only","source_path":""}`
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", p.ID), strings.NewReader(body)))
	if response.Code != http.StatusOK {
		t.Fatalf("update status %d: %s", response.Code, response.Body.String())
	}
	if err := db.First(&p, p.ID).Error; err != nil {
		t.Fatal(err)
	}
	if p.SourcePath != "" || p.BackupScope != "database_only" || p.TargetPath != "/existing-target" {
		t.Fatalf("incorrect persisted policy: %+v", p)
	}
}

func TestLegacyPolicyRequiresRepairForSourceChange(t *testing.T) {
	db := openPolicyHandlerTestDB(t)
	p := model.Policy{Name: "legacy-database", SourcePath: "/tmp/xirang-docker-pg-backup.sql", TargetPath: "/backup", CronSpec: "0 2 * * *", AppProfile: "docker-postgres"}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "legacy-task", NodeID: 1, PolicyID: &p.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: p.SourcePath, RsyncTarget: "/backup/old-file", Status: "pending"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	router.PUT("/policies/:id", NewPolicyHandler(db, nil).Update)
	body := `{"name":"legacy-database","cron_spec":"0 2 * * *","source_path":"/data","app_profile":""}`
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", p.ID), strings.NewReader(body)))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "database_repair_required") {
		t.Fatalf("expected repair conflict, got %d: %s", response.Code, response.Body.String())
	}
	if err := db.First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.RsyncSource != p.SourcePath || task.RsyncTarget != "/backup/old-file" {
		t.Fatalf("legacy task was changed: %+v", task)
	}
}

func TestClonePreservesDatabaseScope(t *testing.T) {
	db := openPolicyHandlerTestDB(t)
	credentialID := uint(7)
	p := model.Policy{Name: "database-template", BackupScope: "database_only", TargetPath: "/backup", CronSpec: "0 2 * * *", AppProfile: "postgres", AppCredentialID: &credentialID, IsTemplate: true}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	router.POST("/policies/from-template/:id", NewPolicyHandler(db, nil).CloneFromTemplate)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/policies/from-template/%d", p.ID), nil))
	if response.Code != http.StatusCreated {
		t.Fatalf("clone status %d: %s", response.Code, response.Body.String())
	}
	var clone model.Policy
	if err := db.Where("name = ?", p.Name+" (副本)").First(&clone).Error; err != nil {
		t.Fatal(err)
	}
	if clone.BackupScope != p.BackupScope || clone.SourcePath != "" {
		t.Fatalf("clone lost database scope: %+v", clone)
	}
}

func TestImportedPolicyScopePresenceAndExplicitClear(t *testing.T) {
	p := model.Policy{SourcePath: "/data", BackupScope: "database_and_files"}
	if err := applyImportedPolicyFields(&p, map[string]interface{}{"description": "edited"}); err != nil {
		t.Fatal(err)
	}
	if p.SourcePath != "/data" || p.BackupScope != "database_and_files" {
		t.Fatalf("omission changed scope: %+v", p)
	}
	if err := applyImportedPolicyFields(&p, map[string]interface{}{"source_path": "", "backup_scope": "database_only"}); err != nil {
		t.Fatal(err)
	}
	if p.SourcePath != "" || p.BackupScope != "database_only" {
		t.Fatalf("explicit clear lost: %+v", p)
	}
	if err := applyImportedPolicyFields(&p, map[string]interface{}{"backup_scope": nil}); err == nil {
		t.Fatal("null scope accepted")
	}
}

func TestPolicyResponseReportsLegacyFileOnlyForNonTemplates(t *testing.T) {
	p := model.Policy{SourcePath: "/tmp/xirang-docker-pg-backup.sql", AppProfile: "docker-postgres"}
	if got := buildPolicyResponse(p, nil, nil, false)["legacy_export_source"]; got != true {
		t.Fatalf("legacy source = %v", got)
	}
	p.IsTemplate = true
	if got := buildPolicyResponse(p, nil, nil, false)["legacy_export_source"]; got != false {
		t.Fatalf("template legacy source = %v", got)
	}
}
