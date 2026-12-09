package handlers

import (
	"context"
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

func TestConfigImportEnableValidatesPostImportInventory(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		for _, changed := range []bool{false, true} {
			name := "unchanged"
			if changed {
				name = "classic_task"
			}
			t.Run(engine+"/"+name, func(t *testing.T) {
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
				if err != nil || snapshot.Class != ga.InstallationExisting || !snapshot.PriorEmptyEnablement || ga.EvaluateEnablement(snapshot) != nil {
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
