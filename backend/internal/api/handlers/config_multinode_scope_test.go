package handlers

import (
	"net/http"
	"strings"
	"testing"

	"gorm.io/gorm"

	"xirang/backend/internal/model"
)

func TestConfigMultinodeImportRejectsUnmappedNodeIDs(t *testing.T) {
	runConfigImportPreviewHTTPBothEngines(t, func(t *testing.T, db, _ *gorm.DB) {
		migrateConfigAssetGraphDB(t, db)
		node := model.Node{Name: "local-node", Host: "127.0.0.1", Port: 22, Username: "root", AuthType: "key"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		body := []byte(`{"version":"3.0","document_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","data":{"tasks":[{"name":"multinode","node_name":"local-node","executor_type":"composed","backup_sources":{"version":2,"sources":[{"id":"files","kind":"files","node_id":1,"path":"/srv/data","output":"files"}]}}]}}`)
		preview := serveConfigImportPreviewHTTP(t, db, nil, "skip", body, nil)
		if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), configImportWarningComposedNodeMappingUnavailable) {
			t.Fatalf("preview=%d %s", preview.Code, preview.Body.String())
		}
		response := serveConfigImport(t, db, body)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), configImportWarningComposedNodeMappingUnavailable) {
			t.Fatalf("import=%d %s", response.Code, response.Body.String())
		}
		var count int64
		if err := db.Model(&model.Task{}).Where("name = ?", "multinode").Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("tasks=%d err=%v", count, err)
		}
	})
}
