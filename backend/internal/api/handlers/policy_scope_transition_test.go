package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"xirang/backend/internal/model"
)

func TestPolicyScopeTransitionAllowsUnchangedLinkedScopeAndTemplate(t *testing.T) {
	for _, template := range []bool{false, true} {
		t.Run(fmt.Sprintf("template=%t", template), func(t *testing.T) {
			db := openPolicyHandlerTestDB(t)
			if err := db.AutoMigrate(&model.AppCredential{}); err != nil {
				t.Fatal(err)
			}
			credential := model.AppCredential{Name: "safe-scope-credential", Type: "postgres", Config: `{}`}
			if err := db.Create(&credential).Error; err != nil {
				t.Fatal(err)
			}
			node := model.Node{Name: "safe-scope-node", Host: "127.0.0.1", Username: "root"}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			p := model.Policy{Name: "safe-scope-policy", SourcePath: "/data", BackupScope: "database_and_files", TargetPath: "/backup", CronSpec: "0 2 * * *", AppProfile: "postgres", AppCredentialID: &credential.ID, IsTemplate: template}
			if err := db.Create(&p).Error; err != nil {
				t.Fatal(err)
			}
			if template {
				if err := db.Create(&model.PolicyNode{PolicyID: p.ID, NodeID: node.ID}).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				task := model.Task{Name: "safe-scope-task", NodeID: node.ID, PolicyID: &p.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: "/data", RsyncTarget: "/backup/safe", Status: "pending"}
				if err := db.Create(&task).Error; err != nil {
					t.Fatal(err)
				}
			}
			body := map[string]any{"name": p.Name, "cron_spec": p.CronSpec}
			if template {
				body["backup_scope"] = "database_only"
				body["source_path"] = ""
			}
			payload, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			router := gin.New()
			router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
			router.PUT("/policies/:id", NewPolicyHandler(db, nil).Update)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", p.ID), bytes.NewReader(payload)))
			if response.Code != http.StatusOK {
				t.Fatalf("safe update failed %d: %s", response.Code, response.Body.String())
			}
			if err := db.First(&p, p.ID).Error; err != nil {
				t.Fatal(err)
			}
			if template && (p.BackupScope != "database_only" || p.SourcePath != "") {
				t.Fatalf("template update lost: %+v", p)
			}
			if !template && p.BackupScope != "database_and_files" {
				t.Fatalf("unchanged scope lost: %+v", p)
			}
		})
	}
}

func TestPolicyScopeTransitionRejectsExistingDestinations(t *testing.T) {
	cases := []struct {
		name, from, to, executorConfig       string
		task, linkedNode, repair, repository bool
	}{
		{name: "populated files", from: "database_and_files", to: "database_only", task: true},
		{name: "legacy directory", from: "", to: "database_only", task: true},
		{name: "versioned files", from: "database_and_files", to: "database_only", task: true, executorConfig: `{"version":1,"publication_mode":"versioned_hardlink"}`},
		{name: "repository linked", from: "database_and_files", to: "database_only", task: true, repository: true},
		{name: "repaired to files", from: "database_only", to: "database_and_files", task: true, repair: true},
		{name: "repaired to legacy", from: "database_only", to: "", task: true, repair: true},
		{name: "stored node", from: "database_and_files", to: "database_only", linkedNode: true},
		{name: "retained repair without task", from: "database_only", to: "database_and_files", repair: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openPolicyHandlerTestDB(t)
			if err := db.AutoMigrate(&model.AppCredential{}, &model.DatabaseBackupRepair{}, &model.TaskRepositoryLink{}); err != nil {
				t.Fatal(err)
			}
			credential := model.AppCredential{Name: "scope-transition-credential", Type: "postgres", Config: `{}`}
			if err := db.Create(&credential).Error; err != nil {
				t.Fatal(err)
			}
			node := model.Node{Name: "scope-transition-node", Host: "127.0.0.1", Username: "root"}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			source := "/data"
			if tc.from == "database_only" {
				source = ""
			}
			p := model.Policy{Name: "scope-transition", SourcePath: source, BackupScope: tc.from, TargetPath: "/backup", CronSpec: "0 2 * * *", AppProfile: "postgres", AppCredentialID: &credential.ID}
			if err := db.Create(&p).Error; err != nil {
				t.Fatal(err)
			}
			target := t.TempDir()
			marker := filepath.Join(target, "existing-backup")
			if err := os.WriteFile(marker, []byte("preserve backup"), 0600); err != nil {
				t.Fatal(err)
			}
			task := model.Task{Name: "scope-transition-task", NodeID: node.ID, PolicyID: &p.ID, Source: "policy", ExecutorType: "rsync", ExecutorConfig: tc.executorConfig, RsyncSource: source, RsyncTarget: target, Status: "pending"}
			if tc.task {
				if err := db.Create(&task).Error; err != nil {
					t.Fatal(err)
				}
			}
			if tc.linkedNode {
				if err := db.Create(&model.PolicyNode{PolicyID: p.ID, NodeID: node.ID}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if tc.repository {
				if err := db.Create(&model.TaskRepositoryLink{ID: "scope-link", TaskID: &task.ID, RepositoryID: "scope-repo", PublicationMode: "legacy_mutable"}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if tc.repair {
				taskID := task.ID
				if taskID == 0 {
					taskID = 999
				}
				repair := model.DatabaseBackupRepair{TaskID: taskID, PolicyID: p.ID, NodeID: node.ID, NewTarget: target, State: "ready", DirectoryIdentity: "fixture"}
				if err := db.Create(&repair).Error; err != nil {
					t.Fatal(err)
				}
			}
			nextSource := "/data"
			if tc.to == "database_only" {
				nextSource = ""
			}
			body, err := json.Marshal(map[string]any{"name": p.Name, "cron_spec": p.CronSpec, "backup_scope": tc.to, "source_path": nextSource, "app_profile": "postgres", "app_credential_id": credential.ID})
			if err != nil {
				t.Fatal(err)
			}
			router := gin.New()
			router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
			router.PUT("/policies/:id", NewPolicyHandler(db, nil).Update)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", p.ID), bytes.NewReader(body)))
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "backup_scope_change_blocked") {
				t.Fatalf("expected scope conflict, got %d: %s", response.Code, response.Body.String())
			}
			if err := db.First(&p, p.ID).Error; err != nil {
				t.Fatal(err)
			}
			if p.BackupScope != tc.from || p.SourcePath != source {
				t.Fatalf("policy changed: %+v", p)
			}
			if tc.task {
				if err := db.First(&task, task.ID).Error; err != nil {
					t.Fatal(err)
				}
				if task.RsyncSource != source || task.RsyncTarget != target {
					t.Fatalf("task changed: %+v", task)
				}
			}
			if b, err := os.ReadFile(marker); err != nil || string(b) != "preserve backup" {
				t.Fatalf("backup contents changed: %q, %v", b, err)
			}
		})
	}
}
