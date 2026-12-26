package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/ga"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/repository"
	assetruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/database"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"

	"gorm.io/gorm"
)

// The existing three-entrypoint fixture deliberately supplies synthetic readiness.
// Its gate test delegates the older settings seam; transaction tests below use real evidence.
type fixedReadinessImportTransitioner struct {
	publication.FeatureTransitioner
	runtime *assetruntime.Runtime
}

func (f fixedReadinessImportTransitioner) TransitionBackupAssetSettingsContextWithRestore(ctx context.Context, current, overlay, effective map[string]string, config backupasset.ExportConfig, persist, restore func(context.Context) error) error {
	return f.runtime.TransitionBackupAssetSettingsContextWithRestore(ctx, current, overlay, effective, config, persist, restore)
}

func TestConfigImportProtectsLegacyTasksWithoutSettingImport(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	source := openConfigHandlerTestDB(t)
	migrateConfigAssetGraphDB(t, source)
	seedConfigV2SharedAssetGraph(t, source)
	payload := parseConfigExportPayload(t, serveConfigExport(t, source, false))
	data := payload["data"].(map[string]any)
	delete(data, "system_settings")
	data["recovery_point_holds"] = []any{}
	data["backup_retention_policies"] = []any{}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			db, _ := openConfigHandlerTestDBPairForEngine(t, engine)
			if err := database.RunMigrations(db, engine); err != nil {
				t.Fatal(err)
			}
			node := model.Node{Name: "asset-node", Host: "10.80.0.40", Port: 22, Username: "root", AuthType: "key", BackupDir: "asset-node"}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"asset-task-a", "asset-task-b"} {
				if err := db.Create(&model.Task{Name: name, NodeID: node.ID, ExecutorType: "restic", Status: "pending"}).Error; err != nil {
					t.Fatal(err)
				}
			}
			service := settings.NewService(db)
			router := gin.New()
			router.POST("/config/import", NewConfigHandler(db, service).Import)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(string(body))))
			var result struct {
				Data struct {
					Reason  string `json:"reason"`
					TaskIDs []uint `json:"task_ids"`
				} `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusConflict || result.Data.Reason != "task_impact" || len(result.Data.TaskIDs) != 2 {
				t.Fatalf("status=%d response=%s", response.Code, response.Body.String())
			}
			var count int64
			if err := db.Model(&model.TaskRepositoryLink{}).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("links=%d err=%v", count, err)
			}
			select {
			case <-service.BackupAssetChanges():
				t.Fatal("rolled-back import notified reconciler")
			default:
			}
		})
	}
}

func TestConfigImportSettingsActivationProtectsLegacyTasks(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			t.Setenv("BACKUP_ASSETS_ENABLED", "true")
			db, _ := openConfigHandlerTestDBPairForEngine(t, engine)
			if err := database.RunMigrations(db, engine); err != nil {
				t.Fatal(err)
			}
			node := model.Node{Name: "legacy", Host: "10.0.0.3", Port: 22, Username: "root", AuthType: "password", BackupDir: "legacy"}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			task := model.Task{Name: "legacy", NodeID: node.ID, ExecutorType: "restic", Status: "pending"}
			if err := db.Create(&task).Error; err != nil {
				t.Fatal(err)
			}
			svc := settings.NewService(db)
			h := NewSettingsHandler(db, svc).WithBackupAssetTransitioner(&settingsTransitionSpy{})
			if err := svc.UpdateContext(context.Background(), "backup_assets.enabled", "false"); err != nil {
				t.Fatal(err)
			}
			if err := h.persistSettingsMutation(context.Background(), map[string]string{"backup_assets.enabled": "true"}); !errors.Is(err, ga.ErrEnablementBlocked) {
				t.Fatalf("enabling error=%v", err)
			}
			if err := h.deleteSettingOverride(context.Background(), "backup_assets.enabled"); !errors.Is(err, ga.ErrEnablementBlocked) {
				t.Fatalf("reset error=%v", err)
			}
			if got := svc.GetEffective("backup_assets.enabled"); got != "false" {
				t.Fatalf("blocked activation changed intent to %q", got)
			}
			router := gin.New()
			router.POST("/config/import", NewConfigHandler(db, svc).WithBackupAssetTransitioner(&settingsTransitionSpy{}).Import)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(`{"system_settings":[{"key":"backup_assets.enabled","value":"true"}]}`)))
			var result struct {
				Data struct {
					Reason  string `json:"reason"`
					TaskIDs []uint `json:"task_ids"`
				} `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusConflict || result.Data.Reason != "task_impact" || len(result.Data.TaskIDs) != 1 || result.Data.TaskIDs[0] != task.ID {
				t.Fatalf("import status=%d body=%s", response.Code, response.Body.String())
			}
			if got := svc.GetEffective("backup_assets.enabled"); got != "false" {
				t.Fatalf("blocked import changed intent to %q", got)
			}
			if err := svc.UpdateContext(context.Background(), "backup_assets.enabled", "true"); err != nil {
				t.Fatal(err)
			}
			if err := h.persistSettingsMutation(context.Background(), map[string]string{"backup_assets.enabled": "true"}); !errors.Is(err, ga.ErrEnablementBlocked) {
				t.Fatalf("same-value activation error=%v", err)
			}
		})
	}
}

func TestConfigImportRevokesAffectedTaskGrant(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) { testConfigImportRevokesAffectedTaskGrant(t, engine) })
	}
}

func testConfigImportRevokesAffectedTaskGrant(t *testing.T, engine string) {
	t.Helper()
	setConfigHandlerTestEncryption(t)
	db, _ := openConfigHandlerTestDBPairForEngine(t, engine)
	if err := database.RunMigrations(db, engine); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"changed", "unrelated"} {
		node := model.Node{Name: name, Host: "10.0.0.1", Port: 22, Username: "root", AuthType: "password", BackupDir: name}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		task := model.Task{Name: name, NodeID: node.ID, ExecutorType: "restic", Status: "pending"}
		if err := db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("INSERT INTO backup_asset_auto_links (task_id, fingerprint, actor_id) VALUES (?, ?, ?)", task.ID, strings.Repeat("a", 64), 1).Error; err != nil {
			t.Fatal(err)
		}
	}
	service := settings.NewService(db)
	router := gin.New()
	router.POST("/config/import", NewConfigHandler(db, service).Import)
	response := httptest.NewRecorder()
	body := `{"nodes":[{"name":"changed","host":"10.0.0.2","port":22,"username":"root","auth_type":"password"}]}`
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/config/import?conflict=overwrite", strings.NewReader(body)))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var names []string
	if err := db.Table("backup_asset_auto_links").Joins("JOIN tasks ON tasks.id = backup_asset_auto_links.task_id").Order("tasks.name").Pluck("tasks.name", &names).Error; err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "unrelated" {
		t.Fatalf("remaining grants=%v", names)
	}
	select {
	case <-service.BackupAssetChanges():
	default:
		t.Fatal("committed import did not notify reconciler")
	}
}

func TestConfigImportRevokesSSHKeyTaskGrant(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			setConfigHandlerTestEncryption(t)
			db, _ := openConfigHandlerTestDBPairForEngine(t, engine)
			if err := database.RunMigrations(db, engine); err != nil {
				t.Fatal(err)
			}
			key := model.SSHKey{Name: "shared-key", Username: "old", KeyType: "auto", Disabled: true}
			if err := db.Create(&key).Error; err != nil {
				t.Fatal(err)
			}
			node := model.Node{Name: "key-node", Host: "10.0.0.1", Port: 22, Username: "root", AuthType: "key", BackupDir: "key-node", SSHKeyID: &key.ID}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			task := model.Task{Name: "key-task", NodeID: node.ID, ExecutorType: "restic", Status: "pending"}
			if err := db.Create(&task).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec("INSERT INTO backup_asset_auto_links (task_id, fingerprint, actor_id) VALUES (?, ?, ?)", task.ID, strings.Repeat("a", 64), 1).Error; err != nil {
				t.Fatal(err)
			}
			router := gin.New()
			router.POST("/config/import", NewConfigHandler(db, settings.NewService(db)).Import)
			body := `{"ssh_keys":[{"name":"shared-key","username":"new","key_type":"auto"}]}`
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/config/import?conflict=overwrite", strings.NewReader(body)))
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var count int64
			if err := db.Table("backup_asset_auto_links").Where("task_id = ?", task.ID).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("grant count=%d err=%v", count, err)
			}
			if err := db.First(&key, key.ID).Error; err != nil || key.Username != "new" {
				t.Fatalf("key username=%q err=%v", key.Username, err)
			}
		})
	}
}

func TestConfigImportCompensatesRevokedGrant(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		for _, scenario := range []string{"restore", "restore_empty", "already_revoked", "concurrent_grant", "concurrent_insert", "issuer_demoted"} {
			t.Run(engine+"/"+scenario, func(t *testing.T) {
				setConfigHandlerTestEncryption(t)
				db, _ := openConfigHandlerTestDBPairForEngine(t, engine)
				if err := database.RunMigrations(db, engine); err != nil {
					t.Fatal(err)
				}
				actor := model.User{Username: "grant-admin", PasswordHash: "test-hash", Role: "admin"}
				if err := db.Create(&actor).Error; err != nil {
					t.Fatal(err)
				}
				node := model.Node{Name: "grant-node", Host: "10.0.0.1", Port: 22, Username: "root", AuthType: "password", BackupDir: "grant-node"}
				if err := db.Create(&node).Error; err != nil {
					t.Fatal(err)
				}
				task := model.Task{Name: "grant-task", NodeID: node.ID, ExecutorType: "restic", Status: "pending"}
				if err := db.Create(&task).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Transaction(func(tx *gorm.DB) error {
					return repository.SetAutoLinkGrantTx(context.Background(), tx, task.ID, actor.ID)
				}); err != nil {
					t.Fatal(err)
				}
				originalIdentity := "opaque-target-identity"
				if scenario == "restore_empty" || scenario == "concurrent_insert" {
					originalIdentity = ""
				} else if err := db.Table("backup_asset_auto_links").Where("task_id = ?", task.ID).Update("target_identity", originalIdentity).Error; err != nil {
					t.Fatal(err)
				}
				if scenario == "already_revoked" {
					if err := db.Table("backup_asset_auto_links").Where("task_id = ?", task.ID).Update("actor_id", 0).Error; err != nil {
						t.Fatal(err)
					}
				}
				var original string
				if err := db.Table("backup_asset_auto_links").Where("task_id = ?", task.ID).Pluck("fingerprint", &original).Error; err != nil {
					t.Fatal(err)
				}
				runtime := &configImportRollbackRuntime{failure: errors.New("test transition failure")}
				runtime.afterPersist = func() error {
					switch scenario {
					case "concurrent_grant":
						return db.Exec("UPDATE backup_asset_auto_links SET fingerprint = ?, actor_id = ?, target_identity = ? WHERE task_id = ?", strings.Repeat("b", 64), actor.ID, "concurrent-target-identity", task.ID).Error
					case "concurrent_insert":
						return db.Exec("INSERT INTO backup_asset_auto_links (task_id, fingerprint, actor_id, target_identity) VALUES (?, ?, ?, ?)", task.ID, strings.Repeat("b", 64), actor.ID, "concurrent-target-identity").Error
					case "issuer_demoted":
						return db.Model(&model.User{}).Where("id = ?", actor.ID).Update("role", "user").Error
					}
					return nil
				}
				service := settings.NewService(db)
				router := gin.New()
				router.POST("/config/import", NewConfigHandler(db, service).WithBackupAssetTransitioner(runtime).Import)
				body := `{"nodes":[{"name":"grant-node","host":"10.0.0.2","port":22,"username":"root","auth_type":"password"}],"system_settings":[{"key":"backup_assets.export.ticket_max_requests","value":"128"}]}`
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/config/import?conflict=overwrite", strings.NewReader(body)))
				if response.Code != http.StatusInternalServerError {
					t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
				}
				var grants []struct {
					Fingerprint    string
					ActorID        uint
					TargetIdentity string
				}
				if err := db.Table("backup_asset_auto_links").Where("task_id = ?", task.ID).Find(&grants).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.First(&node, node.ID).Error; err != nil {
					t.Fatal(err)
				}
				switch scenario {
				case "restore", "restore_empty":
					if len(grants) != 1 || grants[0].Fingerprint != original || grants[0].ActorID != actor.ID || grants[0].TargetIdentity != originalIdentity || node.Host != "10.0.0.1" {
						t.Fatalf("grants=%+v host=%q", grants, node.Host)
					}
				case "already_revoked":
					if len(grants) != 1 || grants[0].ActorID != 0 || grants[0].TargetIdentity != originalIdentity || node.Host != "10.0.0.1" {
						t.Fatalf("grants=%+v host=%q", grants, node.Host)
					}
				case "concurrent_grant", "concurrent_insert":
					if len(grants) != 1 || grants[0].Fingerprint != strings.Repeat("b", 64) || grants[0].ActorID != actor.ID || grants[0].TargetIdentity != "concurrent-target-identity" || node.Host != "10.0.0.2" {
						t.Fatalf("grants=%+v host=%q", grants, node.Host)
					}
				case "issuer_demoted":
					if len(grants) != 1 || grants[0].ActorID != 0 || grants[0].TargetIdentity != originalIdentity || node.Host != "10.0.0.2" {
						t.Fatalf("grants=%+v host=%q", grants, node.Host)
					}
				}
			})
		}
	}
}

func TestConfigImportEnableValidatesPostImportInventory(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		for _, changed := range []bool{false, true} {
			name := "unchanged"
			if changed {
				name = "classic_task"
			}
			t.Run(engine+"/"+name, func(t *testing.T) {
				t.Setenv("BACKUP_ASSETS_ENABLED", "false")
				setConfigHandlerTestEncryption(t)
				db, _ := openConfigHandlerTestDBPairForEngine(t, engine)
				if engine == "sqlite" {
					pool, err := db.DB()
					if err != nil {
						t.Fatal(err)
					}
					pool.SetMaxOpenConns(1)
				}
				if err := database.RunMigrations(db, engine); err != nil {
					t.Fatal(err)
				}
				service := settings.NewService(db)
				inventory := ga.NewInventoryService(ga.InventoryDependencies{DB: db})
				document, err := inventory.DryRun(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				ready := ga.NewDatabaseReadiness(ga.DatabaseReadinessDependencies{DB: db, ExportValid: func(context.Context) (bool, error) { return true, nil }, KeysReady: func(context.Context) (bool, error) { return true, nil }})
				snapshot, err := ready.CurrentReadiness(context.Background())
				if err != nil || ga.EvaluateEnablement(snapshot) != nil {
					t.Fatalf("initial inventory=%+v readiness=%+v err=%v", document, snapshot, err)
				}
				if err := inventory.MaterializeReadiness(context.Background(), snapshot); err != nil {
					t.Fatal(err)
				}
				if err := inventory.RecordEnablementSucceeded(context.Background()); err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC()
				if err := db.Create(&model.BackupAssetManagedHistoryLatch{ID: "installation", Scope: "installation", FirstSemantics: "native_snapshot", FirstOrigin: "publication", FirstSeenAt: now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
					t.Fatal(err)
				}
				if _, err := inventory.DryRun(context.Background()); err != nil {
					t.Fatal(err)
				}
				snapshot, err = ready.CurrentReadiness(context.Background())
				if err != nil || snapshot.Class != ga.InstallationExisting || ga.EvaluateEnablement(snapshot) != nil {
					t.Fatalf("managed readiness=%+v err=%v", snapshot, err)
				}
				history, err := repository.NewManagedHistoryResolver(repository.ManagedHistoryResolverDependencies{DB: db})
				if err != nil {
					t.Fatal(err)
				}
				admission, err := assetruntime.NewAdmissionController(assetruntime.AdmissionControllerDependencies{Foundation: backupasset.NewFoundationService(service), History: history})
				if err != nil {
					t.Fatal(err)
				}
				if err := admission.InitializeDisabled(context.Background()); err != nil {
					t.Fatal(err)
				}
				runtime := assetruntime.EnablementRuntime(ready, admission).WithSettings(service).WithInventory(inventory)
				router := gin.New()
				router.POST("/config/import", NewConfigHandler(db, service).WithBackupAssetTransitioner(runtime).Import)
				body := `{"system_settings":[{"key":"backup_assets.enabled","value":"true"}]}`
				if changed {
					body = `{"nodes":[{"name":"ga-import-node","host":"10.0.0.10","port":22,"username":"root","auth_type":"password"}],"tasks":[{"name":"ga-import-task","node_name":"ga-import-node","executor_type":"command","command":"true"}],"system_settings":[{"key":"backup_assets.enabled","value":"true"}]}`
				}
				request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				router.ServeHTTP(response, request)
				want := http.StatusOK
				if changed {
					want = http.StatusConflict
				}
				if response.Code != want {
					t.Fatalf("status=%d want=%d body=%s", response.Code, want, response.Body.String())
				}
				mode, err := admission.CurrentMode()
				if err != nil {
					t.Fatal(err)
				}
				if (mode == publication.AdmissionManaged) == changed {
					t.Fatalf("admission=%s changed=%t", mode, changed)
				}
				var tasks, nodes int64
				if err := db.Model(&model.Task{}).Where("name = ?", "ga-import-task").Count(&tasks).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Model(&model.Node{}).Where("name = ?", "ga-import-node").Count(&nodes).Error; err != nil {
					t.Fatal(err)
				}
				if tasks != 0 || nodes != 0 {
					t.Fatalf("imported rows survived rollback tasks=%d nodes=%d", tasks, nodes)
				}
				wantSetting := "true"
				if changed {
					wantSetting = "false"
				}
				if got := service.GetEffective("backup_assets.enabled"); got != wantSetting {
					t.Fatalf("enabled=%q want=%q", got, wantSetting)
				}
			})
		}
	}
}
