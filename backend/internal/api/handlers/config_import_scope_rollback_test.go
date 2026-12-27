package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"
)

func TestPolicyTaskImportRetainsExistingTarget(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) { testPolicyTaskImportRetainsExistingTarget(t, engine) })
	}
}

func testPolicyTaskImportRetainsExistingTarget(t *testing.T, engine string) {
	setConfigHandlerTestEncryption(t)
	db := openMigratedRetryTransactionDB(t, engine)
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
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) { testPolicySourceImportRollbackSnapshotSelectsAllNamedInputs(t, engine) })
	}
}

func testPolicySourceImportRollbackSnapshotSelectsAllNamedInputs(t *testing.T, engine string) {
	setConfigHandlerTestEncryption(t)
	db := openMigratedRetryTransactionDB(t, engine)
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

func TestPolicySourceImportCompensationPreservesConcurrentChanges(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		for _, scenario := range []string{"source", "policy"} {
			t.Run(engine+"/"+scenario, func(t *testing.T) {
				setConfigHandlerTestEncryption(t)
				db := openMigratedRetryTransactionDB(t, engine)
				node := model.Node{Name: "scope-conflict-node", Host: "127.0.0.1", Username: "root", BackupDir: "scope-conflict"}
				if err := db.Create(&node).Error; err != nil {
					t.Fatal(err)
				}
				policy := model.Policy{Name: "scope-conflict-policy", SourcePath: "/original", TargetPath: "/backup", CronSpec: "0 2 * * *"}
				otherPolicy := model.Policy{Name: "scope-conflict-other", SourcePath: "/other", TargetPath: "/backup-other", CronSpec: "0 2 * * *"}
				for _, row := range []*model.Policy{&policy, &otherPolicy} {
					if err := db.Create(row).Error; err != nil {
						t.Fatal(err)
					}
				}
				task := model.Task{Name: "scope-conflict-task", NodeID: node.ID, PolicyID: &policy.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: "/original", RsyncTarget: "/backup/history", Status: "pending"}
				if err := db.Create(&task).Error; err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC()
				repo := model.BackupRepository{ID: "11111111111111111111111111111111", ProviderKind: "rsync", VersionMode: "full_copy_tree", DisplayName: "scope-conflict-repository", Status: "online", ImmutabilityLevel: "xirang_managed", CreatedAt: now, UpdatedAt: now}
				if err := db.Create(&repo).Error; err != nil {
					t.Fatal(err)
				}
				link := model.TaskRepositoryLink{ID: "22222222222222222222222222222222", TaskID: &task.ID, RepositoryID: repo.ID, TaskNameSnapshot: task.Name, NodeIDSnapshot: node.ID, NodeNameSnapshot: node.Name, PublicationMode: "versioned_full_copy", LinkedAt: now, CreatedAt: now, UpdatedAt: now}
				if err := db.Create(&link).Error; err != nil {
					t.Fatal(err)
				}
				body := `{"policies":[{"name":"scope-conflict-policy","source_path":"/changed"}],"system_settings":[{"key":"backup_assets.content_preview_ttl","value":"3m"}]}`
				serveClassicRollbackFailure(t, db, body, func() error {
					var current model.Task
					if err := db.First(&current, task.ID).Error; err != nil {
						return err
					}
					if current.RsyncSource != "/changed" {
						return errors.New("generated task source was not synchronized")
					}
					if scenario == "source" {
						return db.Model(&model.Task{}).Where("id = ?", task.ID).Update("rsync_source", "/concurrent").Error
					}
					return db.Model(&model.Task{}).Where("id = ?", task.ID).Update("policy_id", otherPolicy.ID).Error
				})
				var storedTask model.Task
				var storedPolicy model.Policy
				var storedNode model.Node
				var storedLink model.TaskRepositoryLink
				if err := db.First(&storedTask, task.ID).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.First(&storedPolicy, policy.ID).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.First(&storedNode, node.ID).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.First(&storedLink, "id = ?", link.ID).Error; err != nil {
					t.Fatal(err)
				}
				wantSource, wantPolicyID := "/concurrent", policy.ID
				if scenario == "policy" {
					wantSource, wantPolicyID = "/changed", otherPolicy.ID
				}
				if storedPolicy.SourcePath != "/changed" || storedTask.RsyncSource != wantSource || storedTask.PolicyID == nil || *storedTask.PolicyID != wantPolicyID || storedTask.NodeID != node.ID || storedTask.RsyncTarget != "/backup/history" {
					t.Fatalf("conflict failed to preserve committed state: policy=%+v task=%+v", storedPolicy, storedTask)
				}
				if storedNode.Name != node.Name || storedLink.TaskID == nil || *storedLink.TaskID != task.ID || storedLink.RepositoryID != repo.ID || storedLink.NodeIDSnapshot != node.ID || storedLink.UnlinkedAt != nil {
					t.Fatalf("conflict changed node or repository link: node=%+v link=%+v", storedNode, storedLink)
				}
			})
		}
	}
}

func TestPolicySourceImportRestoresGeneratedTaskOnCompensation(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) { testPolicySourceImportRestoresGeneratedTaskOnCompensation(t, engine) })
	}
}

func testPolicySourceImportRestoresGeneratedTaskOnCompensation(t *testing.T, engine string) {
	setConfigHandlerTestEncryption(t)
	db := openMigratedRetryTransactionDB(t, engine)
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
	now := time.Now().UTC()
	repo := model.BackupRepository{ID: "11111111111111111111111111111111", ProviderKind: "rsync", VersionMode: "full_copy_tree", DisplayName: "scope-rollback-repository", Status: "online", ImmutabilityLevel: "xirang_managed", CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	link := model.TaskRepositoryLink{ID: "22222222222222222222222222222222", TaskID: &task.ID, RepositoryID: repo.ID, TaskNameSnapshot: task.Name, NodeIDSnapshot: node.ID, NodeNameSnapshot: node.Name, PublicationMode: "versioned_full_copy", LinkedAt: now, CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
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
	var storedLink model.TaskRepositoryLink
	if err := db.First(&storedLink, "id = ?", link.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.PolicyID == nil || *task.PolicyID != p.ID || task.NodeID != node.ID || storedLink.TaskID == nil || *storedLink.TaskID != task.ID || storedLink.RepositoryID != repo.ID || storedLink.NodeIDSnapshot != node.ID || storedLink.UnlinkedAt != nil {
		t.Fatalf("restored task associations changed: task=%+v link=%+v", task, storedLink)
	}
}
