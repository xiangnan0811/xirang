package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gorm.io/gorm"

	"xirang/backend/internal/model"
)

const composedTestSources = `{"version":1,"sources":[{"id":"files","kind":"files","path":"/srv/data","output":"files","excludes":["*.tmp"]},{"id":"db","kind":"sqlite","path":"/srv/db.sqlite","output":"db.sqlite"}]}`

func TestConfigComposedEnvelopeRejectsAmbiguousOrMissingSources(t *testing.T) {
	for name, body := range map[string]string{
		"missing":                  `{"version":"3.0","data":{"tasks":[{"executor_type":"composed"}]}}`,
		"legacy version":           `{"version":"2.0","data":{"tasks":[{"executor_type":"composed","backup_sources":` + composedTestSources + `}]}}`,
		"legacy executor":          `{"version":"3.0","data":{"tasks":[{"executor_type":"rsync","backup_sources":` + composedTestSources + `}]}}`,
		"unknown source field":     `{"version":"3.0","data":{"tasks":[{"executor_type":"composed","backup_sources":{"version":1,"sources":[{"id":"x","kind":"files","path":"/data","output":"data","unknown":true}]}}]}}`,
		"null optional field":      `{"version":"3.0","data":{"tasks":[{"executor_type":"composed","backup_sources":{"version":1,"sources":[{"id":"x","kind":"files","path":"/data","output":"data","excludes":null}]}}]}}`,
		"duplicate nested key":     `{"version":"3.0","data":{"tasks":[{"executor_type":"composed","backup_sources":{"version":1,"version":2,"sources":[]}}]}}`,
		"duplicate executor":       `{"version":"3.0","data":{"tasks":[{"executor_type":"composed","executor_type":"rsync"}]}}`,
		"unknown source container": `{"version":"3.0","data":{"tasks":[{"executor_type":"rsync","backup_sources_json":"{}"}]}}`,
		"duplicate tasks":          `{"version":"3.0","data":{"tasks":[{"executor_type":"composed"}],"tasks":[]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			envelope, err := decodeConfigImportEnvelope([]byte(body))
			if err == nil {
				err = validateConfigImportEnvelope(envelope)
			}
			if err == nil {
				t.Fatal("ambiguous composed document accepted")
			}
		})
	}
}

func TestConfigComposedExportPreviewApplyBothEngines(t *testing.T) {
	runConfigImportPreviewHTTPBothEngines(t, func(t *testing.T, db, _ *gorm.DB) {
		migrateConfigAssetGraphDB(t, db)
		node := model.Node{Name: "composed-node", Host: "127.0.0.1", Port: 22, Username: "root", AuthType: "key"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		source := model.Task{Name: "composed-original", NodeID: node.ID, ExecutorType: "composed", BackupSourcesJSON: composedTestSources, RsyncTarget: "/foreign/target", Status: "pending"}
		if err := db.Exec("CREATE TABLE IF NOT EXISTS task_backup_source_credentials (task_id bigint NOT NULL, credential_id bigint NOT NULL, PRIMARY KEY (task_id, credential_id))").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&source).Error; err != nil {
			t.Fatal(err)
		}
		for _, secrets := range []bool{false, true} {
			payload := parseConfigExportPayload(t, serveConfigExport(t, db, secrets))
			if payload["version"] != configExportVersion3 {
				t.Fatalf("version=%v", payload["version"])
			}
			data := payload["data"].(map[string]any)
			tasks := data["tasks"].([]any)
			task := tasks[0].(map[string]any)
			if _, ok := task["backup_sources"].(map[string]any); !ok {
				t.Fatal("backup sources missing")
			}
			if _, ok := task["executor_config"]; ok {
				t.Fatal("foreign executor config exported")
			}
			if secrets {
				continue
			}
			task["name"] = "composed-imported"
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			preview := serveConfigImportPreviewHTTP(t, db, nil, "skip", encoded, nil)
			if preview.Code != http.StatusOK {
				t.Fatalf("preview=%d %s", preview.Code, preview.Body.String())
			}
			projection := decodeConfigImportPreviewHTTP(t, preview)
			if entity := previewHTTPEntity(t, projection, "tasks"); entity.PendingValidation != 1 {
				t.Fatalf("preview task=%+v", entity)
			}
			if !strings.Contains(preview.Body.String(), configImportWarningComposedRebindRequired) {
				t.Fatalf("missing rebind warning: %s", preview.Body.String())
			}
			response := serveConfigImport(t, db, encoded)
			if response.Code != http.StatusOK {
				t.Fatalf("import=%d %s", response.Code, response.Body.String())
			}
			if !strings.Contains(response.Body.String(), configImportWarningComposedRebindRequired) {
				t.Fatalf("missing import rebind warning: %s", response.Body.String())
			}
			var imported model.Task
			if err := db.Where("name = ?", "composed-imported").First(&imported).Error; err != nil {
				t.Fatal(err)
			}
			if imported.Enabled || imported.ExecutorType != "composed" || imported.RsyncSource != "" || imported.RsyncTarget == "" || imported.RsyncTarget == "/foreign/target" || imported.ExecutorConfig != "" || imported.BackupSourcesJSON == "" {
				t.Fatalf("imported task not disconnected: %+v", imported)
			}
			var links int64
			if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ? AND unlinked_at IS NULL", imported.ID).Count(&links).Error; err != nil || links != 0 {
				t.Fatalf("active links=%d err=%v", links, err)
			}
		}
	})
}

func TestConfigComposedCredentialUnavailablePreviewApplyBothEngines(t *testing.T) {
	runConfigImportPreviewHTTPBothEngines(t, func(t *testing.T, db, _ *gorm.DB) {
		if err := db.AutoMigrate(&model.AppCredential{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.AppCredential{ID: 7, Name: "colliding-local", Type: "postgres", Config: `{}`}).Error; err != nil {
			t.Fatal(err)
		}
		migrateConfigAssetGraphDB(t, db)
		node := model.Node{Name: "local-node", Host: "127.0.0.1", Port: 22, Username: "root", AuthType: "key"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		body := []byte(`{"version":"3.0","document_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","data":{"tasks":[{"name":"postgres","node_name":"local-node","executor_type":"composed","backup_sources":{"version":1,"sources":[{"id":"pg","kind":"postgres","database":"app","output":"app.dump","credential_id":7}]}}]}}`)
		preview := serveConfigImportPreviewHTTP(t, db, nil, "skip", body, nil)
		if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), configImportWarningComposedCredentialUnavailable) {
			t.Fatalf("preview=%d %s", preview.Code, preview.Body.String())
		}
		response := serveConfigImport(t, db, body)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), configImportWarningComposedCredentialUnavailable) {
			t.Fatalf("import=%d %s", response.Code, response.Body.String())
		}
		var count int64
		if err := db.Model(&model.Task{}).Where("name = ?", "postgres").Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("tasks=%d err=%v", count, err)
		}
	})
}

func TestConfigComposedExportOmitsRepositoryLink(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openConfigHandlerTestDB(t)
	migrateConfigAssetGraphDB(t, db)
	first, _ := seedConfigV2SharedAssetGraph(t, db)
	if err := db.Model(&model.Task{}).Where("id = ?", first.ID).Updates(map[string]any{"executor_type": "composed", "backup_sources_json": composedTestSources}).Error; err != nil {
		t.Fatal(err)
	}
	payload := parseConfigExportPayload(t, serveConfigExport(t, db, false))
	data := payload["data"].(map[string]any)
	links := data["task_repository_links"].([]any)
	if payload["version"] != configExportVersion3 || len(links) != 1 {
		t.Fatalf("unexpected graph: %#v", data)
	}
	if links[0].(map[string]any)["task_name_snapshot"] == first.Name {
		t.Fatal("composed link exported")
	}
}

func TestConfigComposedOverwriteRejectedBothEngines(t *testing.T) {
	runConfigImportPreviewHTTPBothEngines(t, func(t *testing.T, db, _ *gorm.DB) {
		migrateConfigAssetGraphDB(t, db)
		node := model.Node{Name: "local-node", Host: "127.0.0.1", Port: 22, Username: "root", AuthType: "key"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		task := model.Task{Name: "existing", NodeID: node.ID, ExecutorType: "composed", BackupSourcesJSON: composedTestSources, RsyncTarget: "/local/target", Status: "pending"}
		if err := db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
		body := map[string]any{"version": "3.0", "document_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "data": map[string]any{"tasks": []any{map[string]any{"name": task.Name, "node_name": node.Name, "executor_type": "command", "command": "true"}}}}
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		preview := serveConfigImportPreviewHTTP(t, db, nil, "overwrite", encoded, nil)
		if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), configImportWarningComposedExistingBinding) {
			t.Fatalf("preview=%d %s", preview.Code, preview.Body.String())
		}
		response, result := serveP1ConfigImport(t, db, nil, "overwrite", body)
		if response.Code != http.StatusOK || !warningCodes(result)[configImportWarningComposedExistingBinding] {
			t.Fatalf("import=%d %s", response.Code, response.Body.String())
		}
		var current model.Task
		if err := db.First(&current, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if current.ExecutorType != "composed" || current.BackupSourcesJSON != composedTestSources || current.RsyncTarget != "/local/target" {
			t.Fatalf("existing task changed: %+v", current)
		}
	})
}

func TestConfigComposedExplicitCredentialBindingBothEngines(t *testing.T) {
	runConfigImportPreviewHTTPBothEngines(t, func(t *testing.T, db, _ *gorm.DB) {
		migrateConfigAssetGraphDB(t, db)
		if err := db.AutoMigrate(&model.AppCredential{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("CREATE TABLE IF NOT EXISTS task_backup_source_credentials (task_id bigint NOT NULL, credential_id bigint NOT NULL, PRIMARY KEY (task_id, credential_id))").Error; err != nil {
			t.Fatal(err)
		}
		node := model.Node{Name: "local-node", Host: "127.0.0.1", Port: 22, Username: "root", AuthType: "key"}
		credential := model.AppCredential{Name: "selected-local", Type: "postgres", Config: `{}`}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&credential).Error; err != nil {
			t.Fatal(err)
		}
		wrong := model.AppCredential{Name: "wrong-type", Type: "mysql", Config: `{}`}
		if err := db.Create(&wrong).Error; err != nil {
			t.Fatal(err)
		}
		wrongBody := []byte(fmt.Sprintf(`{"version":"3.0","document_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","backup_source_credential_bindings":{"777":%d},"data":{"tasks":[{"name":"postgres","node_name":"local-node","executor_type":"composed","backup_sources":{"version":1,"sources":[{"id":"pg","kind":"postgres","database":"app","output":"app.dump","credential_id":777}]}}]}}`, wrong.ID))
		wrongPreview := serveConfigImportPreviewHTTP(t, db, nil, "skip", wrongBody, nil)
		if wrongPreview.Code != http.StatusOK || !strings.Contains(wrongPreview.Body.String(), configImportWarningComposedCredentialUnavailable) {
			t.Fatalf("wrong-type preview=%d %s", wrongPreview.Code, wrongPreview.Body.String())
		}
		wrongResponse := serveConfigImport(t, db, wrongBody)
		if wrongResponse.Code != http.StatusOK || !strings.Contains(wrongResponse.Body.String(), configImportWarningComposedCredentialUnavailable) {
			t.Fatalf("wrong-type import=%d %s", wrongResponse.Code, wrongResponse.Body.String())
		}
		body := []byte(fmt.Sprintf(`{"version":"3.0","document_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","backup_source_credential_bindings":{"777":%d},"data":{"tasks":[{"name":"postgres","node_name":"local-node","executor_type":"composed","backup_sources":{"version":1,"sources":[{"id":"pg","kind":"postgres","database":"app","output":"app.dump","credential_id":777}]}}]}}`, credential.ID))
		preview := serveConfigImportPreviewHTTP(t, db, nil, "skip", body, nil)
		if preview.Code != http.StatusOK || strings.Contains(preview.Body.String(), configImportWarningComposedCredentialUnavailable) {
			t.Fatalf("preview=%d %s", preview.Code, preview.Body.String())
		}
		if entity := previewHTTPEntity(t, decodeConfigImportPreviewHTTP(t, preview), "tasks"); entity.PendingValidation != 1 {
			t.Fatalf("preview=%+v", entity)
		}
		response := serveConfigImport(t, db, body)
		if response.Code != http.StatusOK {
			t.Fatalf("import=%d %s", response.Code, response.Body.String())
		}
		var task model.Task
		if err := db.Where("name = ?", "postgres").First(&task).Error; err != nil {
			t.Fatal(err)
		}
		if task.Enabled || !strings.Contains(task.BackupSourcesJSON, fmt.Sprintf(`"credential_id":%d`, credential.ID)) {
			t.Fatalf("bound task=%+v", task)
		}
		var count int64
		if err := db.Table("task_backup_source_credentials").Where("task_id = ? AND credential_id = ?", task.ID, credential.ID).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("credential refs=%d err=%v", count, err)
		}
	})
}

func TestConfigComposedCredentialBindingsAreClosed(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{"01":2}`, `{"0":2}`, `{"1":0}`, `{"1":null}`, `{"1":2,"1":3}`} {
		if _, err := parseConfigSourceCredentialBindings([]byte(raw)); err == nil {
			t.Fatalf("accepted binding %s", raw)
		}
	}
	body := []byte(`{"version":"3.0","document_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","backup_source_credential_bindings":{"7":3},"data":{"tasks":[]}}`)
	envelope, err := decodeConfigImportEnvelope(body)
	if err == nil {
		err = validateConfigImportEnvelope(envelope)
	}
	if err == nil {
		t.Fatal("accepted unreferenced binding")
	}
}

func TestConfigComposedLargeCredentialIDPreserved(t *testing.T) {
	body := []byte(`{"version":"3.0","document_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","backup_source_credential_bindings":{"9007199254740993":1},"data":{"tasks":[{"executor_type":"composed","backup_sources":{"version":1,"sources":[{"id":"pg","kind":"postgres","database":"app","output":"app.dump","credential_id":9007199254740993}]}}]}}`)
	envelope, err := decodeConfigImportEnvelope(body)
	if err == nil {
		err = validateConfigImportEnvelope(envelope)
	}
	if err != nil {
		t.Fatalf("large credential identity was not preserved: %v", err)
	}
}
