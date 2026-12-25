package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"
)

func TestPolicyTaskImportRetainsExistingTarget(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openMigratedRetryTransactionDB(t, "sqlite")
	node := model.Node{Name: "scope-import-node", Host: "127.0.0.1", Username: "root", BackupDir: "scope-import"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	p := model.Policy{Name: "scope-import-policy", SourcePath: "/data", TargetPath: "/backup", CronSpec: "0 2 * * *"}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "scope-import-task", NodeID: node.ID, PolicyID: &p.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: "/data", RsyncTarget: "/backup/historical", Status: "pending"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.POST("/config/import", NewConfigHandler(db, settings.NewService(db)).Import)
	body := `{"tasks":[{"name":"scope-import-task","node_name":"scope-import-node","policy_name":"scope-import-policy","executor_type":"rsync","source":"policy","cron_spec":"0 3 * * *"}]}`
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/config/import?conflict=overwrite", strings.NewReader(body)))
	if response.Code != http.StatusOK {
		t.Fatalf("import status %d: %s", response.Code, response.Body.String())
	}
	if err := db.First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.RsyncTarget != "/backup/historical" || task.CronSpec != "0 3 * * *" {
		t.Fatalf("import failed or changed target: %+v", task)
	}
}

func TestPolicySourceImportRollbackSnapshotSelectsAllNamedInputs(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openMigratedRetryTransactionDB(t, "sqlite")
	node := model.Node{Name: "snapshot-node", Host: "127.0.0.1", Username: "root", BackupDir: "snapshot"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	p := model.Policy{Name: "snapshot-policy", SourcePath: "/data", TargetPath: "/backup", CronSpec: "0 2 * * *"}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	generated := model.Task{Name: "snapshot-generated", NodeID: node.ID, PolicyID: &p.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: "/data", RsyncTarget: "/backup/snapshot-generated", Status: "pending"}
	manual := model.Task{Name: "snapshot-manual", NodeID: node.ID, Source: "manual", ExecutorType: "rsync", RsyncSource: "/data", RsyncTarget: "/backup/snapshot-manual", Status: "pending"}
	for _, task := range []*model.Task{&generated, &manual} {
		if err := db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name              string
		data              configImportData
		generated, manual bool
	}{
		{"policy only", configImportData{Policies: []map[string]interface{}{{"name": p.Name}}}, true, false},
		{"task only", configImportData{Tasks: []map[string]interface{}{{"name": manual.Name}}}, false, true},
		{"both", configImportData{Policies: []map[string]interface{}{{"name": p.Name}}, Tasks: []map[string]interface{}{{"name": manual.Name}}}, true, true},
		{"neither", configImportData{}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, err := captureConfigImportRollbackSnapshot(context.Background(), db, tc.data, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, gotGenerated := snapshot.tasks.prior[rawConfigImportKey(generated.ID)]
			_, gotManual := snapshot.tasks.prior[rawConfigImportKey(manual.ID)]
			if gotGenerated != tc.generated || gotManual != tc.manual {
				t.Fatalf("captured generated=%t manual=%t", gotGenerated, gotManual)
			}
		})
	}
}

func TestPolicySourceImportRestoresGeneratedTaskOnCompensation(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openMigratedRetryTransactionDB(t, "sqlite")
	node := model.Node{Name: "scope-rollback-node", Host: "127.0.0.1", Username: "root", BackupDir: "scope-rollback"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	p := model.Policy{Name: "scope-rollback-policy", SourcePath: "/original", TargetPath: "/backup", CronSpec: "0 2 * * *"}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "scope-rollback-task", NodeID: node.ID, PolicyID: &p.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: p.SourcePath, RsyncTarget: "/backup/scope-rollback", Status: "pending"}
	sibling := model.Task{Name: "scope-rollback-sibling", NodeID: node.ID, PolicyID: &p.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: p.SourcePath, RsyncTarget: "/backup/scope-rollback-sibling", Status: "pending"}
	unrelated := model.Task{Name: "scope-rollback-unrelated", NodeID: node.ID, Source: "manual", ExecutorType: "rsync", RsyncSource: "/unrelated", RsyncTarget: "/backup/scope-rollback-unrelated", Status: "pending"}
	for _, row := range []*model.Task{&task, &sibling, &unrelated} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	body := `{"policies":[{"name":"scope-rollback-policy","source_path":"/changed"}],"system_settings":[{"key":"backup_assets.content_preview_ttl","value":"3m"}]}`
	serveClassicRollbackFailure(t, db, body, func() error {
		var current model.Task
		if err := db.First(&current, task.ID).Error; err != nil {
			return err
		}
		if current.RsyncSource != "/changed" {
			return errors.New("generated task source was not synchronized")
		}
		current = model.Task{}
		if err := db.First(&current, sibling.ID).Error; err != nil {
			return err
		}
		if current.RsyncSource != "/changed" {
			return errors.New("sibling task source was not synchronized")
		}
		return nil
	})
	if err := db.First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&sibling, sibling.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&unrelated, unrelated.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&p, p.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.RsyncSource != "/original" || sibling.RsyncSource != "/original" || p.SourcePath != "/original" || unrelated.RsyncSource != "/unrelated" {
		t.Fatalf("policy/task source not restored: policy=%q task=%q sibling=%q unrelated=%q", p.SourcePath, task.RsyncSource, sibling.RsyncSource, unrelated.RsyncSource)
	}
}
