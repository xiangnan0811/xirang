package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"xirang/backend/internal/database"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"
)

func TestConfigImportRevokesSecondarySourceGrants(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		for _, change := range []string{"node", "key"} {
			t.Run(engine+"/"+change, func(t *testing.T) {
				setConfigHandlerTestEncryption(t)
				db, _ := openConfigHandlerTestDBPairForEngine(t, engine)
				if err := database.RunMigrations(db, engine); err != nil {
					t.Fatal(err)
				}
				key := model.SSHKey{Name: "source-key", Username: "old", KeyType: "auto", Disabled: true}
				if err := db.Create(&key).Error; err != nil {
					t.Fatal(err)
				}
				primary := model.Node{Name: "primary", Host: "primary", Username: "root", AuthType: "password", BackupDir: "primary"}
				secondary := model.Node{Name: "secondary", Host: "secondary", Username: "root", AuthType: "key", BackupDir: "secondary", SSHKeyID: &key.ID}
				if err := db.Create(&primary).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Create(&secondary).Error; err != nil {
					t.Fatal(err)
				}
				sources := fmt.Sprintf(`{"version":2,"sources":[{"id":"files","kind":"files","node_id":%d,"path":"/srv/data","output":"files"}]}`, secondary.ID)
				task := model.Task{Name: "multi", NodeID: primary.ID, ExecutorType: "composed", BackupSourcesJSON: sources}
				if err := db.Create(&task).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Exec("INSERT INTO task_backup_source_nodes (task_id, node_id) VALUES (?, ?)", task.ID, secondary.ID).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Exec("INSERT INTO backup_asset_auto_links (task_id, fingerprint, actor_id) VALUES (?, ?, ?)", task.ID, strings.Repeat("a", 64), 1).Error; err != nil {
					t.Fatal(err)
				}
				body := `{"nodes":[{"name":"secondary","host":"changed","port":22,"username":"root","auth_type":"key"}]}`
				if change == "key" {
					body = `{"ssh_keys":[{"name":"source-key","username":"new","key_type":"auto"}]}`
				}
				router := gin.New()
				router.POST("/config/import", NewConfigHandler(db, settings.NewService(db)).Import)
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/config/import?conflict=overwrite", strings.NewReader(body)))
				if response.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
				}
				var count int64
				if err := db.Table("backup_asset_auto_links").Where("task_id = ?", task.ID).Count(&count).Error; err != nil || count != 0 {
					t.Fatalf("grant count=%d err=%v body=%s", count, err, response.Body.String())
				}
			})
		}
	}
}
