package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"
)

func TestConfigImportRejectsUnsafePolicyScopeTransitions(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) { testConfigImportRejectsUnsafePolicyScopeTransitions(t, engine) })
	}
}

func testConfigImportRejectsUnsafePolicyScopeTransitions(t *testing.T, engine string) {
	for _, tc := range []struct{ name, from, to string }{
		{"files to database", "database_and_files", "database_only"},
		{"legacy directory to database", "", "database_only"},
		{"database to files", "database_only", "database_and_files"},
		{"database to legacy", "database_only", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setConfigHandlerTestEncryption(t)
			db := openMigratedRetryTransactionDB(t, engine)
			credential := model.AppCredential{Name: "import-scope-credential", Type: "postgres", Config: `{}`}
			if err := db.Create(&credential).Error; err != nil {
				t.Fatal(err)
			}
			node := model.Node{Name: "import-scope-node", Host: "127.0.0.1", Username: "root"}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			source := "/data"
			if tc.from == "database_only" {
				source = ""
			}
			p := model.Policy{Name: "import-scope-policy", SourcePath: source, BackupScope: tc.from, TargetPath: "/backup", CronSpec: "0 2 * * *", AppProfile: "postgres", AppCredentialID: &credential.ID}
			if err := db.Create(&p).Error; err != nil {
				t.Fatal(err)
			}
			target := t.TempDir()
			marker := filepath.Join(target, "existing-backup")
			if err := os.WriteFile(marker, []byte("preserve backup"), 0600); err != nil {
				t.Fatal(err)
			}
			task := model.Task{Name: "import-scope-task", NodeID: node.ID, PolicyID: &p.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: source, RsyncTarget: target, Status: "pending"}
			if err := db.Create(&task).Error; err != nil {
				t.Fatal(err)
			}
			nextSource := "/data"
			if tc.to == "database_only" {
				nextSource = ""
			}
			body := map[string]any{"policies": []any{map[string]any{"name": p.Name, "backup_scope": tc.to, "source_path": nextSource}}}
			decision := previewConfigImportDecision(t, db, "overwrite", body, nil)
			if len(decision.policyCandidates) != 1 || !decision.policyCandidates[0].rejected || !configImportPreviewHasWarning(decision, configImportWarningBackupScopeChangeBlocked) {
				t.Fatalf("preview did not explain rejection: %+v", decision.warnings)
			}
			payload, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			router := gin.New()
			router.POST("/config/import", NewConfigHandler(db, settings.NewService(db)).Import)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/config/import?conflict=overwrite", bytes.NewReader(payload)))
			if response.Code != http.StatusOK {
				t.Fatalf("import status %d: %s", response.Code, response.Body.String())
			}
			var envelope struct {
				Data configImportResult `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.Data.Rejected != 1 || len(envelope.Data.Warnings) != 1 || envelope.Data.Warnings[0].Code != configImportWarningBackupScopeChangeBlocked {
				t.Fatalf("import did not explain rejection: %+v", envelope.Data)
			}
			if err := db.First(&p, p.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.First(&task, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if p.BackupScope != tc.from || p.SourcePath != source || task.RsyncSource != source || task.RsyncTarget != target {
				t.Fatalf("import changed backup: policy=%+v task=%+v", p, task)
			}
			if data, err := os.ReadFile(marker); err != nil || string(data) != "preserve backup" {
				t.Fatalf("backup contents changed: %q %v", data, err)
			}
		})
	}
}
