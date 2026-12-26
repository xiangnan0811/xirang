package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/ga"
	"xirang/backend/internal/backupasset/overlay"
	assetruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/credentialaudit"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func openConfigHandlerTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), handlerTestDBName(t)+".db")
	db, err := gorm.Open(sqlite.Open(dbPath+"?_loc=UTC"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	return db
}

func openConfigHandlerTestDBPair(t *testing.T) (*gorm.DB, *gorm.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), handlerTestDBName(t)+".db")
	open := func() *gorm.DB {
		db, err := gorm.Open(sqlite.Open(dbPath+"?_busy_timeout=5000&_loc=UTC"), &gorm.Config{})
		if err != nil {
			t.Fatalf("打开测试数据库失败: %v", err)
		}
		return db
	}
	return open(), open()
}

type configImportRollbackRuntime struct {
	afterPersist func() error
	failure      error
}

func (runtime *configImportRollbackRuntime) TransitionFeature(_ context.Context, _ bool, persist func() error) error {
	return persist()
}

var configRollbackPostgresSequence atomic.Uint64

func openConfigHandlerTestDBPairForEngine(t *testing.T, engine string) (*gorm.DB, *gorm.DB) {
	t.Helper()
	if engine == "sqlite" {
		return openConfigHandlerTestDBPair(t)
	}
	if engine != "postgres" {
		t.Fatalf("unsupported config rollback test engine %q", engine)
	}
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN required for PostgreSQL config rollback contracts")
	}
	base, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open PostgreSQL config rollback base: %v", err)
	}
	schema := fmt.Sprintf("config_rollback_%d_%d", os.Getpid(), configRollbackPostgresSequence.Add(1))
	if err := base.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("create PostgreSQL config rollback schema: %v", err)
	}
	t.Cleanup(func() {
		_ = base.Exec("DROP SCHEMA " + schema + " CASCADE").Error
		if sqlDB, err := base.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	isolatedDSN := dsn + separator + "search_path=" + schema
	open := func() *gorm.DB {
		db, err := gorm.Open(postgres.Open(isolatedDSN), &gorm.Config{})
		if err != nil {
			t.Fatalf("open isolated PostgreSQL config rollback connection: %v", err)
		}
		t.Cleanup(func() {
			if sqlDB, err := db.DB(); err == nil {
				_ = sqlDB.Close()
			}
		})
		return db
	}
	return open(), open()

}

func (*configImportRollbackRuntime) PrepareApplicationDowngrade(context.Context, func() error) error {
	return nil
}

func (*configImportRollbackRuntime) PrepareSchemaDown(context.Context, func() error) error {
	return nil
}

func (runtime *configImportRollbackRuntime) TransitionBackupAssetSettingsContextWithRestore(
	ctx context.Context,
	_ map[string]string,
	_ map[string]string,
	_ map[string]string,
	_ backupasset.ExportConfig,
	persist func(context.Context) error,
	restore func(context.Context) error,
) error {
	if err := persist(ctx); err != nil {
		return err
	}
	if runtime.afterPersist != nil {
		if err := runtime.afterPersist(); err != nil {
			return err
		}
	}
	return errors.Join(runtime.failure, restore(ctx))
}

func setConfigHandlerTestEncryption(t *testing.T) {
	t.Helper()
	t.Cleanup(secure.ResetForTesting)
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_CONFIG_HANDLER_DATA_ENCRYPTION_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
}

func TestConfigExportAlwaysOmitsInternalPipelineRevisions(t *testing.T) {
	for _, includeSecrets := range []bool{false, true} {
		t.Run(strconv.FormatBool(includeSecrets), func(t *testing.T) {
			db := openConfigHandlerTestDB(t)
			if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
				t.Fatal(err)
			}
			for _, row := range []model.SystemSetting{
				{Key: settings.ProcessingContentPipelineRevisionKey, Value: "7"},
				{Key: settings.ProcessingOCRPipelineRevisionKey, Value: "8"},
				{Key: settings.GuidedRecoveryEnrollmentKey, Value: "2026-12-12T15:46:00Z"},
				{Key: "storage.min_free_gb", Value: "42"},
			} {
				if err := db.Create(&row).Error; err != nil {
					t.Fatal(err)
				}
			}
			handler := NewConfigHandler(db, settings.NewService(db))
			router := gin.New()
			router.GET("/config/export", func(c *gin.Context) {
				c.Set("userID", uint(1))
				c.Set("username", "admin")
				c.Set("role", "admin")
				handler.Export(c)
			})
			path := "/config/export"
			if includeSecrets {
				path += "?include_secrets=true"
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			body := response.Body.String()
			if strings.Contains(body, settings.ProcessingContentPipelineRevisionKey) ||
				strings.Contains(body, settings.ProcessingOCRPipelineRevisionKey) ||
				strings.Contains(body, settings.GuidedRecoveryEnrollmentKey) || !strings.Contains(body, "storage.min_free_gb") {
				t.Fatalf("internal setting leaked or public setting disappeared: %s", body)
			}
		})
	}
}

func TestConfigImportRejectsInternalPipelineRevisions(t *testing.T) {
	for _, key := range []string{settings.ProcessingContentPipelineRevisionKey, settings.ProcessingOCRPipelineRevisionKey, settings.GuidedRecoveryEnrollmentKey} {
		t.Run(key, func(t *testing.T) {
			db := openConfigHandlerTestDB(t)
			if err := db.AutoMigrate(&model.SystemSetting{}, &model.CredentialAuditEvent{}); err != nil {
				t.Fatal(err)
			}
			handler := NewConfigHandler(db, settings.NewService(db))
			router := gin.New()
			router.POST("/config/import", handler.Import)
			payload, _ := json.Marshal(map[string]any{"system_settings": []map[string]string{{"key": key, "value": "9"}}})
			request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(string(payload)))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var count int64
			if err := db.Model(&model.SystemSetting{}).Where("key = ?", key).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("reserved import count=%d error=%v", count, err)
			}
		})
	}
}

func TestConfigExportAndImportExcludeRecoveryTargetRootRegistry(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{
		ID: 81, Name: "config-recovery-node", Host: "config-recovery.invalid", Port: 22,
		Username: "tester", AuthType: "password", BackupDir: "config-recovery-backup",
	}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	service := settings.NewService(db)
	definition := settings.RecoveryTargetRootDefinition{
		NodeID: node.ID, RootID: "config-root", SafeLabel: "FAKE_CONFIG_RECOVERY_ROOT_LABEL_FOR_TEST_ONLY",
		Locator:                 "/srv/FAKE_CONFIG_RECOVERY_ROOT_FOR_TEST_ONLY",
		AuthorityRevision:       "0123456789abcdef0123456789abcdef",
		RootObservationRevision: "FAKE_CONFIG_ROOT_OBSERVATION_FOR_TEST_ONLY",
		Policy: settings.RecoveryTargetRootPolicy{
			ReserveBytes:         4096,
			ReserveInodes:        32,
			OverlapPolicyBinding: "FAKE_CONFIG_OVERLAP_POLICY_FOR_TEST_ONLY",
		},
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		_, err := service.RegisterRecoveryTargetRootTx(context.Background(), tx, definition)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	key := settings.RecoveryTargetRootKeyPrefix + strconv.FormatUint(uint64(node.ID), 10) + "." + definition.RootID
	var ciphertext string
	if err := db.Table("system_settings").Select("value").Where("key = ?", key).Scan(&ciphertext).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ciphertext, "enc:v2:") {
		t.Fatalf("private registry row is not v2 ciphertext: %q", ciphertext)
	}

	handler := NewConfigHandler(db, service)
	for _, includeSecrets := range []bool{false, true} {
		t.Run("export-"+strconv.FormatBool(includeSecrets), func(t *testing.T) {
			router := gin.New()
			router.GET("/config/export", func(c *gin.Context) {
				c.Set("user_id", uint(1))
				c.Set("username", "admin")
				c.Set("role", "admin")
				handler.Export(c)
			})
			path := "/config/export"
			if includeSecrets {
				path += "?include_secrets=true"
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			body := response.Body.String()
			for _, private := range []string{key, ciphertext, definition.Locator, definition.SafeLabel} {
				if strings.Contains(body, private) {
					t.Fatalf("private target-root material leaked from export: %s", body)
				}
			}
		})
	}

	payload, err := json.Marshal(map[string]any{
		"system_settings": []map[string]string{{"key": key, "value": ciphertext}},
	})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.POST("/config/import", handler.Import)
	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(string(payload)))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	for _, private := range []string{key, ciphertext, definition.Locator, definition.SafeLabel} {
		if strings.Contains(response.Body.String(), private) {
			t.Fatalf("private target-root material leaked from import rejection: %s", response.Body.String())
		}
	}
	var after string
	if err := db.Table("system_settings").Select("value").Where("key = ?", key).Scan(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after != ciphertext {
		t.Fatal("rejected config import changed the registered target root")
	}
}

func TestConfigImportBlockedBackupAssetsEnabledDoesNotPersist(t *testing.T) {
	t.Setenv("BACKUP_ASSETS_ENABLED", "false")
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.SystemSetting{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("migrate import settings: %v", err)
	}
	svc := settings.NewService(db)
	spy := &settingsTransitionSpy{}
	handler := NewConfigHandler(db, svc).WithBackupAssetTransitioner(assetruntime.EnablementRuntime(
		settingsEnablementReadiness{snapshot: ga.ReadinessSnapshot{
			Class:             ga.InstallationExisting,
			Status:            ga.ReadinessBlocked,
			InventoryComplete: false,
		}},
		spy,
	).WithSettings(svc))
	router := gin.New()
	router.POST("/config/import", handler.Import)

	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(`{"system_settings":[{"key":"backup_assets.enabled","value":"true"}]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	assertBackupAssetEnablementBlockedConflict(t, response)
	var count int64
	if err := db.Model(&model.SystemSetting{}).Where("key = ?", "backup_assets.enabled").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 || svc.GetEffective("backup_assets.enabled") != "false" || len(spy.targets) != 0 {
		t.Fatalf("blocked import persisted enabled count=%d effective=%q targets=%v", count, svc.GetEffective("backup_assets.enabled"), spy.targets)
	}
}

func TestConfigImportTransitionsBackupAssetEnableBeforePersistingSettings(t *testing.T) {
	t.Setenv("BACKUP_ASSETS_ENABLED", "false")
	db := openConfigHandlerTestDB(t)
	migrateConfigAssetGraphDB(t, db)
	if err := db.AutoMigrate(&model.SystemSetting{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("migrate import settings: %v", err)
	}
	svc := settings.NewService(db)
	spy := &settingsTransitionSpy{}
	spy.beforePersist = func() error {
		if got := svc.GetEffective("backup_assets.enabled"); got != "false" {
			t.Fatalf("import persisted enabled before transition drain: %q", got)
		}
		return nil
	}
	handler := NewConfigHandler(db, svc).WithBackupAssetTransitioner(spy)
	router := gin.New()
	router.POST("/config/import", handler.Import)

	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(`{"system_settings":[{"key":"backup_assets.enabled","value":"true"}]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if len(spy.targets) != 1 || !spy.targets[0] || svc.GetEffective("backup_assets.enabled") != "true" {
		t.Fatalf("transition targets=%v effective=%q", spy.targets, svc.GetEffective("backup_assets.enabled"))
	}
}

func TestConfigImportDynamicExportMutationUsesRuntimeSettingsTransition(t *testing.T) {
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.SystemSetting{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("migrate import settings: %v", err)
	}
	svc := settings.NewService(db)
	spy := &settingsRuntimeSettingsTransitionSpy{}
	handler := NewConfigHandler(db, svc).WithBackupAssetTransitioner(spy)
	router := gin.New()
	router.POST("/config/import", handler.Import)

	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(`{"system_settings":[{"key":"backup_assets.export.ticket_max_requests","value":"128"}]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if spy.calls != 1 {
		t.Fatalf("runtime settings transition calls=%d, want one", spy.calls)
	}
	if spy.current["backup_assets.export.ticket_max_requests"] != "256" {
		t.Fatalf("current max requests=%q, want default 256", spy.current["backup_assets.export.ticket_max_requests"])
	}
	if len(spy.overlay) != 1 || spy.overlay["backup_assets.export.ticket_max_requests"] != "128" {
		t.Fatalf("overlay=%v", spy.overlay)
	}
	if spy.effective["backup_assets.export.ticket_max_requests"] != "128" || spy.config.Ticket.MaxRequests != 128 {
		t.Fatalf("effective=%q config=%+v", spy.effective["backup_assets.export.ticket_max_requests"], spy.config)
	}
}

func TestConfigImportPersistenceHonorsRuntimeOperationCancellationWithoutPartialImport(t *testing.T) {
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.SystemSetting{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("migrate canceled import fixtures: %v", err)
	}
	svc := settings.NewService(db)
	runtime := &settingsCanceledPersistenceRuntime{cancelPersist: true}
	handler := NewConfigHandler(db, svc).WithBackupAssetTransitioner(runtime)
	router := gin.New()
	router.POST("/config/import", handler.Import)
	body := `{
  "nodes":[{"name":"canceled-import-node","host":"10.0.0.18","port":22,"username":"root","auth_type":"key"}],
  "system_settings":[
    {"key":"login.rate_limit","value":"11"},
    {"key":"backup_assets.export.worker_concurrency","value":"3"}
  ]
}`

	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s, want canceled import persistence to return generic 500", response.Code, response.Body.String())
	}
	if !runtime.called {
		t.Fatal("config import did not use the context-aware runtime settings transition")
	}
	var envelope Response
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode canceled import response: %v", err)
	}
	if envelope.Code != http.StatusInternalServerError || envelope.Message != "服务器内部错误" {
		t.Fatalf("unexpected canceled import envelope: %+v", envelope)
	}
	var nodeCount, settingCount int64
	if err := db.Model(&model.Node{}).Where("name = ?", "canceled-import-node").Count(&nodeCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.SystemSetting{}).
		Where("key IN ?", []string{"login.rate_limit", "backup_assets.export.worker_concurrency"}).
		Count(&settingCount).Error; err != nil {
		t.Fatal(err)
	}
	if nodeCount != 0 || settingCount != 0 {
		t.Fatalf("canceled import partially persisted nodes=%d settings=%d", nodeCount, settingCount)
	}
}

func TestConfigImportPostPersistRuntimeFailureRestoresEntireImport(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openConfigHandlerTestDB(t)
	migrateConfigAssetGraphDB(t, db)
	svc := settings.NewService(db)
	runtimeErr := errors.New("FAKE_POST_PERSIST_SEARCH_FAILURE_FOR_TEST_ONLY")
	runtime := &settingsCanceledPersistenceRuntime{failAfterPersist: runtimeErr}
	handler := NewConfigHandler(db, svc).WithBackupAssetTransitioner(runtime)
	router := gin.New()
	router.POST("/config/import", handler.Import)
	body := `{
  "version":"2.0",
  "document_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "data":{
    "nodes":[{"name":"post-persist-node","host":"10.0.0.20","port":22,"username":"root","auth_type":"key"}],
    "tasks":[{
      "name":"post-persist-task","node_name":"post-persist-node","executor_type":"rsync",
      "executor_config":"{\"version\":1,\"publication_mode\":\"versioned_hardlink\",\"managed_root\":\"/foreign/managed\"}"
    }],
    "system_settings":[
      {"key":"login.rate_limit","value":"11"},
      {"key":"backup_assets.content_preview_ttl","value":"3m"}
    ],
    "backup_repositories":[{
      "repository_ref":"repository_1","provider_kind":"restic","display_name":"post-persist-repository",
      "version_mode":"native_snapshot","status":"online","immutability_level":"xirang_managed",
      "identity_ref":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
    }],
    "task_repository_links":[],"backup_retention_policies":[],"recovery_point_holds":[]
  }
}`

	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s, want post-persist runtime failure to return generic 500", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), runtimeErr.Error()) {
		t.Fatalf("post-persist runtime error leaked: %s", response.Body.String())
	}
	for name, query := range map[string]*gorm.DB{
		"node":       db.Model(&model.Node{}).Where("name = ?", "post-persist-node"),
		"task":       db.Model(&model.Task{}).Where("name = ?", "post-persist-task"),
		"settings":   db.Model(&model.SystemSetting{}).Where("key IN ?", []string{"login.rate_limit", "backup_assets.content_preview_ttl"}),
		"repository": db.Model(&model.BackupRepository{}).Where("display_name = ?", "post-persist-repository"),
		"import-ref": db.Model(&model.BackupAssetConfigImportRef{}).Where("source_document_id = ?", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
	} {
		var count int64
		if err := query.Count(&count).Error; err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		if count != 0 {
			t.Fatalf("post-persist failure left %s rows=%d", name, count)
		}
	}
	if got := svc.GetEffective("backup_assets.content_preview_ttl"); got != "2m" {
		t.Fatalf("post-persist failure left Foundation value=%q", got)
	}
}

func TestConfigImportRollbackKeepsCurrentTargetClaimAcrossConnections(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			setConfigHandlerTestEncryption(t)
			target, concurrent := openConfigHandlerTestDBPairForEngine(t, engine)
			migrateConfigAssetGraphDB(t, target)
			node := model.Node{
				Name: "rollback-node", Host: "10.0.0.30", Port: 22, Username: "root", AuthType: "key",
			}
			if err := target.Create(&node).Error; err != nil {
				t.Fatalf("create node: %v", err)
			}
			oldTarget := filepath.Join(t.TempDir(), "old-target")
			importedTarget := filepath.Join(t.TempDir(), "imported-target")
			task := model.Task{
				Name: "rollback-task", NodeID: node.ID, ExecutorType: "rsync",
				RsyncSource: "/source", RsyncTarget: oldTarget, Status: "pending", Source: "manual",
			}
			if err := target.Create(&task).Error; err != nil {
				t.Fatalf("create task: %v", err)
			}

			runtime := &configImportRollbackRuntime{
				failure: errors.New("FAKE_ROLLBACK_RUNTIME_FAILURE_FOR_TEST_ONLY"),
			}
			runtime.afterPersist = func() error {
				var committed model.Task
				if err := concurrent.First(&committed, task.ID).Error; err != nil {
					return err
				}
				if committed.RsyncTarget != importedTarget {
					return errors.New("config import did not commit the projected target")
				}
				return concurrent.Create(&model.Task{
					Name: "new-target-claimant", NodeID: node.ID, ExecutorType: "rsync",
					RsyncSource: "/new-source", RsyncTarget: oldTarget, Status: "pending", Source: "manual",
				}).Error
			}
			handler := NewConfigHandler(target, settings.NewService(target)).WithBackupAssetTransitioner(runtime)
			router := gin.New()
			router.POST("/config/import", handler.Import)
			body := `{
  "nodes":[{"name":"rollback-node","host":"10.0.0.30","port":22,"username":"root","auth_type":"key"}],
  "tasks":[{"name":"rollback-task","node_name":"rollback-node","executor_type":"rsync","rsync_source":"/source","rsync_target":"` + importedTarget + `"}],
  "system_settings":[{"key":"backup_assets.content_preview_ttl","value":"3m"}]
}`
			request := httptest.NewRequest(http.MethodPost, "/config/import?conflict=overwrite", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			if response.Code != http.StatusInternalServerError {
				t.Fatalf("status=%d body=%s, want rollback conflict to remain an internal failure", response.Code, response.Body.String())
			}
			var imported model.Task
			if err := target.First(&imported, task.ID).Error; err != nil {
				t.Fatalf("load imported task: %v", err)
			}
			if imported.RsyncTarget != importedTarget {
				t.Fatalf("rollback overwrote imported task despite current claim: got=%q want=%q", imported.RsyncTarget, importedTarget)
			}
			var claimant model.Task
			if err := target.Where("name = ?", "new-target-claimant").First(&claimant).Error; err != nil {
				t.Fatalf("current claimant was not preserved: %v", err)
			}
			if claimant.RsyncTarget != oldTarget {
				t.Fatalf("current claimant target changed: got=%q want=%q", claimant.RsyncTarget, oldTarget)
			}
		})
	}
}

func TestConfigImportPostPersistRuntimeFailureRestoresOverwritesAndCompleteAssetGraph(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	source := openConfigHandlerTestDB(t)
	migrateConfigAssetGraphDB(t, source)
	seedConfigV2SharedAssetGraph(t, source)
	payload := parseConfigExportPayload(t, serveConfigExport(t, source, true))
	data, _ := payload["data"].(map[string]any)
	data["system_settings"] = []map[string]string{
		{"key": "backup_assets.enabled", "value": "true"},
		{"key": "backup_assets.content_preview_ttl", "value": "3m"},
		{"key": "login.rate_limit", "value": "11"},
	}
	payload["data"] = data
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}

	target := openConfigHandlerTestDB(t)
	migrateConfigAssetGraphDB(t, target)
	oldNode := model.Node{
		Name: "asset-node", Host: "10.99.0.1", Port: 2222, Username: "prior-user", AuthType: "key", BackupDir: "prior-asset-node",
	}
	if err := target.Create(&oldNode).Error; err != nil {
		t.Fatal(err)
	}
	oldTask := model.Task{
		Name: "asset-task-a", NodeID: oldNode.ID, ExecutorType: "local", Command: "prior-command",
		Status: "pending", Source: "manual", Enabled: false,
	}
	if err := target.Create(&oldTask).Error; err != nil {
		t.Fatal(err)
	}
	priorUpdatedAt := time.Date(2026, 8, 24, 9, 30, 0, 0, time.UTC)
	for _, row := range []model.SystemSetting{
		{Key: "backup_assets.content_preview_ttl", Value: "4m", UpdatedAt: priorUpdatedAt},
		{Key: "login.rate_limit", Value: "7", UpdatedAt: priorUpdatedAt},
	} {
		if err := target.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	svc := settings.NewService(target)
	runtimeErr := errors.New("FAKE_POST_PERSIST_STAMP_FAILURE_FOR_TEST_ONLY")
	runtime := &settingsCanceledPersistenceRuntime{failAfterPersist: runtimeErr}
	handler := NewConfigHandler(target, svc).WithBackupAssetTransitioner(runtime)
	router := gin.New()
	router.POST("/config/import", func(c *gin.Context) {
		c.Set("user_id", uint(9))
		handler.Import(c)
	})
	request := httptest.NewRequest(http.MethodPost, "/config/import?conflict=overwrite", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), runtimeErr.Error()) {
		t.Fatalf("status=%d body=%s, want generic non-leaking 500", response.Code, response.Body.String())
	}
	var restoredNode model.Node
	if err := target.Where("id = ?", oldNode.ID).Take(&restoredNode).Error; err != nil {
		t.Fatal(err)
	}
	if restoredNode.Host != oldNode.Host || restoredNode.Port != oldNode.Port || restoredNode.Username != oldNode.Username {
		t.Fatalf("node overwrite not restored: got=%+v prior=%+v", restoredNode.Sanitized(), oldNode.Sanitized())
	}
	var restoredTask model.Task
	if err := target.Where("id = ?", oldTask.ID).Take(&restoredTask).Error; err != nil {
		t.Fatal(err)
	}
	if restoredTask.Command != oldTask.Command || restoredTask.ExecutorType != oldTask.ExecutorType || restoredTask.Enabled != oldTask.Enabled {
		t.Fatalf("task overwrite not restored: command=%q executor=%q enabled=%t", restoredTask.Command, restoredTask.ExecutorType, restoredTask.Enabled)
	}
	var createdClassic int64
	if err := target.Model(&model.Task{}).Where("name = ?", "asset-task-b").Count(&createdClassic).Error; err != nil || createdClassic != 0 {
		t.Fatalf("created task remained count=%d err=%v", createdClassic, err)
	}
	for key, want := range map[string]string{
		"backup_assets.content_preview_ttl": "4m",
		"login.rate_limit":                  "7",
	} {
		var row model.SystemSetting
		if err := target.Where("key = ?", key).Take(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.Value != want || !row.UpdatedAt.Equal(priorUpdatedAt) {
			t.Fatalf("setting %s restored value/time=%q/%s, want %q/%s", key, row.Value, row.UpdatedAt, want, priorUpdatedAt)
		}
	}
	var enabledCount int64
	if err := target.Model(&model.SystemSetting{}).Where("key = ?", "backup_assets.enabled").Count(&enabledCount).Error; err != nil || enabledCount != 0 {
		t.Fatalf("absent enabled override restored count=%d err=%v", enabledCount, err)
	}
	for name, query := range map[string]*gorm.DB{
		"repository": target.Model(&model.BackupRepository{}),
		"binding":    target.Model(&model.RepositoryAccessBinding{}),
		"link":       target.Model(&model.TaskRepositoryLink{}),
		"policy":     target.Model(&model.BackupRetentionPolicy{}),
		"import-ref": target.Model(&model.BackupAssetConfigImportRef{}),
	} {
		var count int64
		if err := query.Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("asset graph %s remained count=%d err=%v", name, count, err)
		}
	}
}

func TestConfigImportUsesOneProspectiveContentSearchPersistenceBoundary(t *testing.T) {
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.SystemSetting{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("migrate prospective import fixtures: %v", err)
	}
	svc := settings.NewService(db)
	runtime := &settingsCanceledPersistenceRuntime{}
	handler := NewConfigHandler(db, svc).WithBackupAssetTransitioner(runtime)
	router := gin.New()
	router.POST("/config/import", handler.Import)
	body := `{
  "nodes":[{"name":"prospective-import-node","host":"10.0.0.19","port":22,"username":"root","auth_type":"key"}],
  "system_settings":[
    {"key":"login.rate_limit","value":"11"},
    {"key":"backup_assets.content_preview_ttl","value":"3m"},
    {"key":"backup_assets.search_page_size_max","value":"250"}
  ]
}`

	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if !runtime.called || runtime.calls != 1 || runtime.bundle.Content.PreviewTTL != 3*time.Minute || runtime.bundle.Search.PageSizeMax != 250 {
		t.Fatalf("import prospective transition calls=%d preview_ttl=%s page_size=%d", runtime.calls, runtime.bundle.Content.PreviewTTL, runtime.bundle.Search.PageSizeMax)
	}
	if runtime.current["backup_assets.content_preview_ttl"] != "2m" ||
		runtime.effective["backup_assets.content_preview_ttl"] != "3m" ||
		runtime.effective["backup_assets.search_page_size_max"] != "250" {
		t.Fatalf("import current/effective preview=%q/%q page_size=%q", runtime.current["backup_assets.content_preview_ttl"], runtime.effective["backup_assets.content_preview_ttl"], runtime.effective["backup_assets.search_page_size_max"])
	}
	var nodeCount, settingCount int64
	if err := db.Model(&model.Node{}).Where("name = ?", "prospective-import-node").Count(&nodeCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.SystemSetting{}).
		Where("key IN ?", []string{"login.rate_limit", "backup_assets.content_preview_ttl", "backup_assets.search_page_size_max"}).
		Count(&settingCount).Error; err != nil {
		t.Fatal(err)
	}
	if nodeCount != 1 || settingCount != 3 {
		t.Fatalf("import persistence boundary nodes=%d settings=%d", nodeCount, settingCount)
	}
}

func TestConfigImportSharedIdempotencySettingsUsesRuntimeSettingsTransition(t *testing.T) {
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.SystemSetting{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("migrate import settings: %v", err)
	}
	svc := settings.NewService(db)
	overlayService, now := newSettingsTransitionOverlay(t, db, overlay.DefaultConfig())
	spy := &settingsRuntimeSettingsTransitionSpy{overlayService: overlayService}
	handler := NewConfigHandler(db, svc).WithBackupAssetTransitioner(spy)
	router := gin.New()
	router.POST("/config/import", handler.Import)

	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(`{"system_settings":[{"key":"backup_assets.idempotency_ttl","value":"48h"},{"key":"backup_assets.idempotency_key_max_bytes","value":"192"}]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if spy.calls != 1 || spy.config.IdempotencyTTL != 48*time.Hour || spy.config.IdempotencyKeyMaxBytes != 192 {
		t.Fatalf("runtime idempotency import calls=%d config=%+v", spy.calls, spy.config)
	}
	if _, err := overlayService.ClearRecent(context.Background(), 781, strings.Repeat("a", 160)); err != nil {
		t.Fatalf("imported Overlay key limit rejected handler-approved key: %v", err)
	}
	assertSettingsOverlayReceiptTTL(t, db, 781, now, 48*time.Hour)
}

func TestConfigImportFailedBackupAssetTransitionDoesNotPersistSettings(t *testing.T) {
	t.Setenv("BACKUP_ASSETS_ENABLED", "false")
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.SystemSetting{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("migrate import settings: %v", err)
	}
	svc := settings.NewService(db)
	spy := &settingsTransitionSpy{err: errors.New("FAKE_IMPORT_TRANSITION_FAILURE_FOR_TEST_ONLY")}
	handler := NewConfigHandler(db, svc).WithBackupAssetTransitioner(spy)
	router := gin.New()
	router.POST("/config/import", handler.Import)

	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(`{"system_settings":[{"key":"backup_assets.enabled","value":"true"}]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var count int64
	if err := db.Model(&model.SystemSetting{}).Where("key = ?", "backup_assets.enabled").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 || svc.GetEffective("backup_assets.enabled") != "false" {
		t.Fatalf("failed import persisted enabled override count=%d effective=%q", count, svc.GetEffective("backup_assets.enabled"))
	}
}

func TestConfigImportTaskCreateFailureReturnsGenericInternalErrorAndRollsBack(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}

	injectedErr := errors.New("FAKE_CONFIG_IMPORT_TASK_CREATE_FAILURE_FOR_TEST_ONLY")
	const callbackName = "test:config-import-task-create-failure"
	if err := db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "tasks" {
			_ = tx.AddError(injectedErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Create().Remove(callbackName) })

	handler := NewConfigHandler(db, nil)
	router := gin.New()
	router.POST("/config/import", handler.Import)
	body := `{
  "nodes":[{"name":"rollback-node","host":"10.0.0.8","port":22,"username":"root","auth_type":"key"}],
  "tasks":[{
    "name":"rollback-managed-task","node_name":"rollback-node","executor_type":"rsync",
    "executor_config":"{\"version\":1,\"publication_mode\":\"versioned_hardlink\",\"managed_root\":\"/foreign/managed\"}"
  }]
}`
	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusInternalServerError {
		t.Errorf("status=%d, want %d; body=%s", response.Code, http.StatusInternalServerError, response.Body.String())
	}
	var envelope Response
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Errorf("decode response envelope: %v", err)
	} else if envelope.Code != http.StatusInternalServerError || envelope.Message != "服务器内部错误" || envelope.Data != nil {
		t.Errorf("response envelope=%+v, want generic internal error", envelope)
	}
	if strings.Contains(response.Body.String(), injectedErr.Error()) {
		t.Errorf("response leaked injected task create error: %s", response.Body.String())
	}

	for modelType, name := range map[any]string{
		&model.Node{}: "nodes",
		&model.Task{}: "tasks",
	} {
		var count int64
		if err := db.Model(modelType).Count(&count).Error; err != nil {
			t.Errorf("count %s: %v", name, err)
		} else if count != 0 {
			t.Errorf("%s count=%d, want total rollback", name, count)
		}
	}
}

func TestConfigImportManagedRsyncTaskPausesAndDisconnectsForeignPublicationConfig(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	handler := NewConfigHandler(db, nil)
	router := gin.New()
	router.POST("/config/import", handler.Import)
	body := `{
  "nodes":[{"name":"import-node","host":"10.0.0.8","port":22,"username":"root","auth_type":"key"}],
  "tasks":[{
    "name":"foreign-managed-rsync","node_name":"import-node","executor_type":"rsync",
    "rsync_source":"/foreign/source","rsync_target":"/foreign/legacy",
    "executor_config":"{\"version\":1,\"publication_mode\":\"versioned_hardlink\",\"managed_root\":\"/foreign/managed\",\"preflight_id\":\"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\"}",
    "cron_spec":"*/5 * * * *","enabled":true
  }]
}`
	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var imported model.Task
	if err := db.Where("name = ?", "foreign-managed-rsync").First(&imported).Error; err != nil {
		t.Fatal(err)
	}
	if imported.Enabled || imported.RsyncSource != "" || imported.RsyncTarget != "" ||
		imported.ExecutorConfig != `{"version":1,"publication_mode":"legacy_mutable"}` {
		t.Fatalf("managed import was not paused and disconnected: %+v", imported)
	}
}

func TestConfigImportManagedRsyncTaskDiscardsForeignPathsBeforeValidation(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	handler := NewConfigHandler(db, nil)
	router := gin.New()
	router.POST("/config/import", handler.Import)
	body := `{
  "nodes":[{"name":"import-node","host":"10.0.0.8","port":22,"username":"root","auth_type":"key"}],
  "tasks":[{
    "name":"foreign-managed-rsync-paths","node_name":"import-node","executor_type":"rsync",
    "rsync_source":"relative/../../foreign","rsync_target":"not-an-absolute-target",
    "executor_config":"{\"version\":1,\"managed_root\":\"/foreign/managed\",\"publication_mode\":\"versioned_full_copy\",\"preflight_id\":\"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\"}",
    "cron_spec":"*/5 * * * *","enabled":true
  }]
}`
	request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var imported model.Task
	if err := db.Where("name = ?", "foreign-managed-rsync-paths").First(&imported).Error; err != nil {
		t.Fatal(err)
	}
	if imported.Enabled || imported.RsyncSource != "" || imported.RsyncTarget != "" ||
		imported.ExecutorConfig != `{"version":1,"publication_mode":"legacy_mutable"}` {
		t.Fatalf("managed import retained foreign runtime inputs: %+v", imported)
	}
}

func TestConfigImportManagedRcloneTasksPauseAndDisconnectForeignPublicationConfig(t *testing.T) {
	for _, mode := range []string{"versioned_prefix", "native_object_versions"} {
		t.Run(mode, func(t *testing.T) {
			setConfigHandlerTestEncryption(t)
			db := openConfigHandlerTestDB(t)
			if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
				t.Fatal(err)
			}
			handler := NewConfigHandler(db, nil)
			router := gin.New()
			router.POST("/config/import", handler.Import)

			foreignConfig, err := json.Marshal(map[string]any{
				"version":          1,
				"publication_mode": mode,
				"binding_version":  3,
				"preflight_id":     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				"provider_secret":  "FAKE_PROVIDER_SECRET_FOR_TEST_ONLY",
			})
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(map[string]any{
				"nodes": []map[string]any{{
					"name": "import-node", "host": "10.0.0.8", "port": 22,
					"username": "root", "auth_type": "key",
				}},
				"tasks": []map[string]any{{
					"name": "foreign-managed-rclone-" + mode, "node_name": "import-node",
					"executor_type": "rclone", "rsync_source": "/srv/trusted-source",
					"rsync_target": "foreign:bucket/private", "executor_config": string(foreignConfig),
					"cron_spec": "*/5 * * * *", "enabled": true,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}

			request := httptest.NewRequest(http.MethodPost, "/config/import", strings.NewReader(string(body)))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}

			var imported model.Task
			if err := db.Where("name = ?", "foreign-managed-rclone-"+mode).First(&imported).Error; err != nil {
				t.Fatal(err)
			}
			if imported.Enabled || imported.RsyncSource != "/srv/trusted-source" || imported.RsyncTarget != "" ||
				imported.ExecutorConfig != `{"version":1,"publication_mode":"legacy_mutable"}` {
				t.Fatalf("managed Rclone import was not safely disconnected: %+v", imported)
			}
			if strings.Contains(imported.ExecutorConfig, "preflight") || strings.Contains(imported.ExecutorConfig, "secret") {
				t.Fatalf("managed Rclone import retained foreign evidence: %q", imported.ExecutorConfig)
			}
		})
	}
}

func TestConfigExportedDataCanBeImportedBackAsDownloadedFile(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	sourceDB := openConfigHandlerTestDB(t)
	if err := sourceDB.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("初始化源数据库失败: %v", err)
	}

	node := model.Node{Name: "node-a", Host: "10.0.0.1", Port: 22, Username: "root", AuthType: "key", BackupDir: "node-a"}
	if err := sourceDB.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	policy := model.Policy{
		Name: "policy-a", SourcePath: "/data/src", TargetPath: "/backup/node-a", CronSpec: "*/5 * * * *",
		Enabled: false, VerifyEnabled: false, MaxRetries: 0,
		PreHook:  "echo FAKE_CONFIG_IMPORT_PRE_HOOK_FOR_TEST_ONLY",
		PostHook: "echo FAKE_CONFIG_IMPORT_POST_HOOK_FOR_TEST_ONLY",
	}
	if err := model.CreatePolicyWithExplicitValues(sourceDB, &policy, model.PolicyCreateExplicitColumns()...); err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}

	taskEntity := model.Task{
		Name:         "task-a",
		NodeID:       node.ID,
		PolicyID:     &policy.ID,
		ExecutorType: "rsync",
		RsyncSource:  "/data/src",
		RsyncTarget:  "/backup/node-a/task-a",
		CronSpec:     "*/5 * * * *",
		Status:       "pending",
		Enabled:      false,
	}
	if err := sourceDB.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	if err := sourceDB.Model(&model.Task{}).Where("id = ?", taskEntity.ID).UpdateColumn("enabled", false).Error; err != nil {
		t.Fatalf("保存任务停用状态失败: %v", err)
	}
	dependentTask := model.Task{
		Name:            "task-b",
		NodeID:          node.ID,
		PolicyID:        &policy.ID,
		DependsOnTaskID: &taskEntity.ID,
		ExecutorType:    "rsync",
		RsyncSource:     "/data/dep",
		RsyncTarget:     "/backup/node-a/task-b",
		Status:          "pending",
		Enabled:         false,
	}
	if err := sourceDB.Create(&dependentTask).Error; err != nil {
		t.Fatalf("创建依赖任务失败: %v", err)
	}
	if err := sourceDB.Model(&model.Task{}).Where("id = ?", dependentTask.ID).UpdateColumn("enabled", false).Error; err != nil {
		t.Fatalf("保存依赖任务停用状态失败: %v", err)
	}

	exportHandler := NewConfigHandler(sourceDB, nil)
	exportRouter := gin.New()
	exportRouter.GET("/config/export", func(c *gin.Context) {
		c.Set("user_id", uint(1))
		c.Set("username", "admin")
		c.Set("role", "admin")
		exportHandler.Export(c)
	})

	exportResp := httptest.NewRecorder()
	exportReq := httptest.NewRequest(http.MethodGet, "/config/export?include_secrets=true", nil)
	exportRouter.ServeHTTP(exportResp, exportReq)
	if exportResp.Code != http.StatusOK {
		t.Fatalf("导出接口期望 200，实际: %d，响应: %s", exportResp.Code, exportResp.Body.String())
	}

	var exportPayload struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(exportResp.Body.Bytes(), &exportPayload); err != nil {
		t.Fatalf("解析导出响应失败: %v", err)
	}
	downloadedFile, err := json.Marshal(exportPayload.Data)
	if err != nil {
		t.Fatalf("序列化下载文件失败: %v", err)
	}

	targetDB := openConfigHandlerTestDB(t)
	if err := targetDB.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("初始化目标数据库失败: %v", err)
	}
	targetNode := model.Node{Name: "node-a", Host: "10.0.0.9", Port: 22, Username: "root", AuthType: "key", BackupDir: "node-a"}
	if err := targetDB.Create(&targetNode).Error; err != nil {
		t.Fatalf("创建目标节点失败: %v", err)
	}
	targetPolicy := model.Policy{
		Name: "policy-a", SourcePath: "/seed/src", TargetPath: "/seed/dst", CronSpec: "0 * * * *",
		Enabled: true, VerifyEnabled: true, MaxRetries: 4, PreHook: "echo stale hook",
	}
	if err := model.CreatePolicyWithExplicitValues(targetDB, &targetPolicy, model.PolicyCreateExplicitColumns()...); err != nil {
		t.Fatalf("创建目标策略失败: %v", err)
	}

	importHandler := NewConfigHandler(targetDB, nil)
	importRouter := gin.New()
	importRouter.POST("/config/import", importHandler.Import)

	importReq := httptest.NewRequest(http.MethodPost, "/config/import?conflict=overwrite", strings.NewReader(string(downloadedFile)))
	importReq.Header.Set("Content-Type", "application/json")
	importResp := httptest.NewRecorder()
	importRouter.ServeHTTP(importResp, importReq)
	if importResp.Code != http.StatusOK {
		t.Fatalf("导入接口期望 200，实际: %d，响应: %s", importResp.Code, importResp.Body.String())
	}

	var importedTask model.Task
	if err := targetDB.Where("name = ?", "task-a").First(&importedTask).Error; err != nil {
		t.Fatalf("导入后应存在任务记录，实际错误: %v", err)
	}
	if importedTask.NodeID != targetNode.ID {
		t.Fatalf("任务应按节点名称映射到目标节点，实际 node_id=%d，期望 %d", importedTask.NodeID, targetNode.ID)
	}
	if importedTask.PolicyID == nil || *importedTask.PolicyID != targetPolicy.ID {
		t.Fatalf("任务应按策略名称映射到目标策略，实际 policy_id=%v，期望 %d", importedTask.PolicyID, targetPolicy.ID)
	}
	if importedTask.Enabled {
		t.Fatal("导入任务应保留显式停用状态")
	}
	if importedTask.RsyncTarget != "/backup/node-a/task-a" {
		t.Fatalf("导入任务应保留历史备份目标，实际 target=%q", importedTask.RsyncTarget)
	}

	var importedPolicy model.Policy
	if err := targetDB.First(&importedPolicy, targetPolicy.ID).Error; err != nil {
		t.Fatalf("导入后应存在策略记录，实际错误: %v", err)
	}
	if importedPolicy.Enabled || importedPolicy.VerifyEnabled || importedPolicy.MaxRetries != 0 {
		t.Fatalf("导入策略未保留显式停用/重试值: enabled=%v verify=%v retries=%d", importedPolicy.Enabled, importedPolicy.VerifyEnabled, importedPolicy.MaxRetries)
	}
	if importedPolicy.PreHook != "echo FAKE_CONFIG_IMPORT_PRE_HOOK_FOR_TEST_ONLY" ||
		importedPolicy.PostHook != "echo FAKE_CONFIG_IMPORT_POST_HOOK_FOR_TEST_ONLY" {
		t.Fatalf("导入策略未恢复加密钩子字段: pre=%q post=%q", importedPolicy.PreHook, importedPolicy.PostHook)
	}
	var rawPolicyHooks struct {
		PreHook  string `gorm:"column:pre_hook"`
		PostHook string `gorm:"column:post_hook"`
	}
	if err := targetDB.Session(&gorm.Session{SkipHooks: true}).Table("policies").
		Select("pre_hook, post_hook").Where("id = ?", targetPolicy.ID).Scan(&rawPolicyHooks).Error; err != nil {
		t.Fatalf("读取导入策略原始钩子失败: %v", err)
	}
	for name, value := range map[string]string{"pre_hook": rawPolicyHooks.PreHook, "post_hook": rawPolicyHooks.PostHook} {
		if !strings.HasPrefix(value, "enc:") || strings.Contains(value, "FAKE_CONFIG_IMPORT") {
			t.Fatalf("导入策略钩子未加密存储 %s=%q", name, value)
		}
	}

	var importedDependent model.Task
	if err := targetDB.Where("name = ?", "task-b").First(&importedDependent).Error; err != nil {
		t.Fatalf("导入后应存在依赖任务记录，实际错误: %v", err)
	}
	if importedDependent.Enabled {
		t.Fatal("导入依赖任务应保留显式停用状态")
	}
	if importedDependent.RsyncTarget != "/backup/node-a/task-b" {
		t.Fatalf("导入依赖任务应保留历史备份目标，实际 target=%q", importedDependent.RsyncTarget)
	}
	if importedDependent.DependsOnTaskID == nil || *importedDependent.DependsOnTaskID != importedTask.ID {
		t.Fatalf("导入后应恢复任务依赖关系，实际 depends_on_task_id=%v，期望 %d", importedDependent.DependsOnTaskID, importedTask.ID)
	}
}

func TestConfigExportOmitsSecretsByDefaultAndWritesSafeAudit(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("初始化数据库失败: %v", err)
	}

	key := model.SSHKey{
		Name:        "export-key",
		Username:    "deploy",
		KeyType:     "auto",
		PrivateKey:  "FAKE_SSH_PRIVATE_KEY_FOR_TEST_ONLY",
		Fingerprint: "SHA256:export-key",
	}
	if err := db.Create(&key).Error; err != nil {
		t.Fatalf("创建 SSH key 失败: %v", err)
	}
	node := model.Node{
		Name:       "export-node",
		Host:       "10.77.0.10",
		Port:       22,
		Username:   "root",
		AuthType:   "key",
		SSHKeyID:   &key.ID,
		Password:   "FAKE_NODE_PASSWORD_FOR_TEST_ONLY",
		PrivateKey: "FAKE_NODE_PRIVATE_KEY_FOR_TEST_ONLY",
		BackupDir:  "export-node",
	}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	taskEntity := model.Task{
		Name:           "export-task",
		NodeID:         node.ID,
		ExecutorType:   "restic",
		RsyncSource:    "/data/export",
		RsyncTarget:    "/backup/export",
		ExecutorConfig: "{\"token\":\"FAKE_EXECUTOR_TOKEN_FOR_TEST_ONLY\"}",
		Status:         "pending",
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	for _, setting := range []model.SystemSetting{
		{Key: "smtp.password", Value: "FAKE_SMTP_PASSWORD_FOR_TEST_ONLY"},
		{Key: "storage.min_free_gb", Value: "42"},
	} {
		if err := db.Create(&setting).Error; err != nil {
			t.Fatalf("创建系统设置失败: %v", err)
		}
	}

	handler := NewConfigHandler(db, nil)
	router := gin.New()
	router.GET("/config/export", func(c *gin.Context) {
		c.Set("userID", uint(10))
		c.Set("username", "admin")
		c.Set("role", "admin")
		handler.Export(c)
	})

	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/config/export", nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("导出接口期望 200，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, forbidden := range []string{
		"FAKE_SSH_PRIVATE_KEY_FOR_TEST_ONLY",
		"FAKE_NODE_PASSWORD_FOR_TEST_ONLY",
		"FAKE_NODE_PRIVATE_KEY_FOR_TEST_ONLY",
		"FAKE_EXECUTOR_TOKEN_FOR_TEST_ONLY",
		"FAKE_SMTP_PASSWORD_FOR_TEST_ONLY",
		"private_key",
		"password",
		"executor_config",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("默认配置导出不应包含敏感字段 %q，响应: %s", forbidden, body)
		}
	}
	if !strings.Contains(body, "storage.min_free_gb") || !strings.Contains(body, "42") {
		t.Fatalf("默认配置导出应保留非敏感系统设置，响应: %s", body)
	}

	var event model.CredentialAuditEvent
	if err := db.Where("action = ?", "config.export").First(&event).Error; err != nil {
		t.Fatalf("应写入 config.export 凭据审计事件: %v", err)
	}
	if event.Purpose != "config_export" || event.Outcome != credentialaudit.OutcomeSuccess || event.Username != "admin" || event.Role != "admin" {
		t.Fatalf("config export audit event 不符合预期: %+v", event)
	}
	if strings.Contains(event.Metadata, "FAKE_") || strings.Contains(event.Metadata, "private_key") || strings.Contains(event.Metadata, "executor_config") {
		t.Fatalf("config export audit metadata 不应包含导出载荷或密钥材料: %s", event.Metadata)
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(event.Metadata), &metadata); err != nil {
		t.Fatalf("metadata json: %v", err)
	}
	if metadata["with_sensitive"] != false || metadata["node_count"] == nil || metadata["key_count"] == nil || metadata["task_count"] == nil {
		t.Fatalf("config export audit metadata 缺少安全计数字段: %#v", metadata)
	}
}

func TestConfigExportIncludeSecretsRequiresAdminAndAuditsBlockedAttempt(t *testing.T) {
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("初始化数据库失败: %v", err)
	}

	handler := NewConfigHandler(db, nil)
	router := gin.New()
	router.GET("/config/export", func(c *gin.Context) {
		c.Set("userID", uint(20))
		c.Set("username", "bob")
		c.Set("role", "operator")
		handler.Export(c)
	})

	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/config/export?include_secrets=true", nil))
	if resp.Code != http.StatusForbidden {
		t.Fatalf("非 admin include_secrets 应返回 403，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	var event model.CredentialAuditEvent
	if err := db.Where("action = ?", "config.export").First(&event).Error; err != nil {
		t.Fatalf("应写入 blocked config.export 审计事件: %v", err)
	}
	if event.Outcome != credentialaudit.OutcomeBlocked || event.Username != "bob" || event.Role != "operator" {
		t.Fatalf("blocked config export audit event 不符合预期: %+v", event)
	}
	if strings.Contains(event.Metadata, "secret") || strings.Contains(event.Metadata, "FAKE_") || strings.Contains(event.Metadata, "payload") {
		t.Fatalf("blocked audit metadata 不应包含敏感键/载荷: %s", event.Metadata)
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(event.Metadata), &metadata); err != nil {
		t.Fatalf("metadata json: %v", err)
	}
	if metadata["stage"] != "authorization" || metadata["with_sensitive"] != true {
		t.Fatalf("blocked audit metadata 缺少授权阶段标记: %#v", metadata)
	}
}

func TestConfigExportIncludeSecretsAsAdminAuditsWithoutPayload(t *testing.T) {
	setConfigHandlerTestEncryption(t)
	db := openConfigHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("初始化数据库失败: %v", err)
	}
	key := model.SSHKey{Name: "admin-export-key", Username: "deploy", KeyType: "auto", PrivateKey: "FAKE_ADMIN_EXPORT_PRIVATE_KEY_FOR_TEST_ONLY", Fingerprint: "SHA256:admin-export-key"}
	if err := db.Create(&key).Error; err != nil {
		t.Fatalf("创建 SSH key 失败: %v", err)
	}
	node := model.Node{Name: "admin-export-node", Host: "10.77.0.11", Port: 22, Username: "root", AuthType: "key", SSHKeyID: &key.ID, Password: "FAKE_ADMIN_EXPORT_PASSWORD_FOR_TEST_ONLY", BackupDir: "admin-export-node"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	if err := db.Create(&model.SystemSetting{Key: "smtp.password", Value: "FAKE_ADMIN_EXPORT_SMTP_PASSWORD_FOR_TEST_ONLY"}).Error; err != nil {
		t.Fatalf("创建系统设置失败: %v", err)
	}

	handler := NewConfigHandler(db, nil)
	router := gin.New()
	router.GET("/config/export", func(c *gin.Context) {
		c.Set("userID", uint(30))
		c.Set("username", "admin")
		c.Set("role", "admin")
		handler.Export(c)
	})

	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/config/export?include_secrets=true", nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("admin include_secrets 应返回 200，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, expected := range []string{"FAKE_ADMIN_EXPORT_PRIVATE_KEY_FOR_TEST_ONLY", "FAKE_ADMIN_EXPORT_PASSWORD_FOR_TEST_ONLY", "FAKE_ADMIN_EXPORT_SMTP_PASSWORD_FOR_TEST_ONLY"} {
		if !strings.Contains(body, expected) {
			t.Fatalf("admin include_secrets 响应应包含请求的敏感导出值 %q，响应: %s", expected, body)
		}
	}

	var event model.CredentialAuditEvent
	if err := db.Where("action = ?", "config.export").First(&event).Error; err != nil {
		t.Fatalf("应写入 config.export 审计事件: %v", err)
	}
	if event.Outcome != credentialaudit.OutcomeSuccess {
		t.Fatalf("admin include_secrets 审计事件应成功: %+v", event)
	}
	if strings.Contains(event.Metadata, "FAKE_ADMIN_EXPORT") || strings.Contains(event.Metadata, "private_key") || strings.Contains(event.Metadata, "password") {
		t.Fatalf("审计 metadata 不应复制导出载荷或敏感字段名: %s", event.Metadata)
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(event.Metadata), &metadata); err != nil {
		t.Fatalf("metadata json: %v", err)
	}
	if metadata["with_sensitive"] != true || metadata["stage"] != "success" {
		t.Fatalf("admin include_secrets 审计 metadata 不符合预期: %#v", metadata)
	}
}

func TestConfigExportImportPreservesSSHKeyScopeMetadata(t *testing.T) {
	sourceDB := openConfigHandlerTestDB(t)
	if err := sourceDB.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}); err != nil {
		t.Fatalf("初始化源数据库失败: %v", err)
	}
	future := time.Date(2026, 6, 1, 10, 30, 0, 0, time.UTC)
	key := model.SSHKey{
		Name:            "scoped-key",
		Username:        "deploy",
		KeyType:         "auto",
		PrivateKey:      "",
		Fingerprint:     "SHA256:scope",
		Disabled:        true,
		ExpiresAt:       &future,
		AllowedPurposes: "terminal,task_command",
		AllowedNodeIDs:  "1,2",
		AllowedNodeTags: "prod,db",
	}
	if err := sourceDB.Create(&key).Error; err != nil {
		t.Fatalf("创建 SSH key 失败: %v", err)
	}

	exportHandler := NewConfigHandler(sourceDB, nil)
	exportRouter := gin.New()
	exportRouter.GET("/config/export", exportHandler.Export)
	exportResp := httptest.NewRecorder()
	exportRouter.ServeHTTP(exportResp, httptest.NewRequest(http.MethodGet, "/config/export", nil))
	if exportResp.Code != http.StatusOK {
		t.Fatalf("导出接口期望 200，实际: %d，响应: %s", exportResp.Code, exportResp.Body.String())
	}

	var exportPayload struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(exportResp.Body.Bytes(), &exportPayload); err != nil {
		t.Fatalf("解析导出响应失败: %v", err)
	}
	downloadedFile, err := json.Marshal(exportPayload.Data)
	if err != nil {
		t.Fatalf("序列化下载文件失败: %v", err)
	}

	targetDB := openConfigHandlerTestDB(t)
	if err := targetDB.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}); err != nil {
		t.Fatalf("初始化目标数据库失败: %v", err)
	}
	importHandler := NewConfigHandler(targetDB, nil)
	importRouter := gin.New()
	importRouter.POST("/config/import", importHandler.Import)
	importResp := httptest.NewRecorder()
	importReq := httptest.NewRequest(http.MethodPost, "/config/import?conflict=skip", strings.NewReader(string(downloadedFile)))
	importReq.Header.Set("Content-Type", "application/json")
	importRouter.ServeHTTP(importResp, importReq)
	if importResp.Code != http.StatusOK {
		t.Fatalf("导入接口期望 200，实际: %d，响应: %s", importResp.Code, importResp.Body.String())
	}

	var imported model.SSHKey
	if err := targetDB.Where("name = ?", "scoped-key").First(&imported).Error; err != nil {
		t.Fatalf("导入后应存在 SSH key，实际错误: %v", err)
	}
	if !imported.Disabled || imported.ExpiresAt == nil || !imported.ExpiresAt.Equal(future) || imported.AllowedPurposes != "terminal,task_command" || imported.AllowedNodeIDs != "" || imported.AllowedNodeTags != "prod,db" || imported.Fingerprint != "" {
		t.Fatalf("SSH key scope 元数据未按跨库安全边界导入: disabled=%v expires=%v purposes=%q nodes=%q tags=%q fingerprint=%q", imported.Disabled, imported.ExpiresAt, imported.AllowedPurposes, imported.AllowedNodeIDs, imported.AllowedNodeTags, imported.Fingerprint)
	}
}

func TestConfigImportAcceptsWrappedExportEnvelope(t *testing.T) {
	targetDB := openConfigHandlerTestDB(t)
	if err := targetDB.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.SystemSetting{}, &model.SSHKey{}); err != nil {
		t.Fatalf("初始化目标数据库失败: %v", err)
	}

	importHandler := NewConfigHandler(targetDB, nil)
	importRouter := gin.New()
	importRouter.POST("/config/import", importHandler.Import)

	body := `{"version":"1.0","exported_at":"2026-03-24T00:00:00Z","data":{"nodes":[{"name":"node-a","host":"10.0.0.1","port":22,"username":"root","auth_type":"key"}]}}`
	importReq := httptest.NewRequest(http.MethodPost, "/config/import?conflict=skip", strings.NewReader(body))
	importReq.Header.Set("Content-Type", "application/json")
	importResp := httptest.NewRecorder()
	importRouter.ServeHTTP(importResp, importReq)

	if importResp.Code != http.StatusOK {
		t.Fatalf("导入包裹格式期望 200，实际: %d，响应: %s", importResp.Code, importResp.Body.String())
	}

	var count int64
	if err := targetDB.Model(&model.Node{}).Where("name = ?", "node-a").Count(&count).Error; err != nil {
		t.Fatalf("统计节点失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("包裹格式导入后应创建节点，实际数量: %d", count)
	}
}
func TestConfigImportRetryCronCursorModesSQLite(t *testing.T) {
	runConfigImportRetryCronCursorModes(t, "sqlite")
}

func TestConfigImportRetryCronCursorModesPostgres(t *testing.T) {
	if strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN")) == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runConfigImportRetryCronCursorModes(t, "postgres")
}

func runConfigImportRetryCronCursorModes(t *testing.T, engine string) {
	t.Helper()
	target, _ := openConfigHandlerTestDBPairForEngine(t, engine)
	if err := target.AutoMigrate(
		&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{},
		&model.TaskRunEffect{}, &model.SystemSetting{}, &model.SSHKey{},
		&model.CredentialAuditEvent{},
	); err != nil {
		t.Fatalf("migrate config import retry cursor tables: %v", err)
	}
	node := model.Node{
		Name: "config-import-cursor-node", Host: "10.0.0.8", Port: 22,
		Username: "root", AuthType: "key",
	}
	if err := target.Create(&node).Error; err != nil {
		t.Fatalf("create config import cursor node: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	markedCursor := now.Add(4 * time.Hour)
	legacyDeadline := now.Add(30 * time.Minute)
	disabledCursor := now.Add(5 * time.Hour)
	tasks := []model.Task{
		{
			Name: "config-import-marked", NodeID: node.ID, ExecutorType: "command",
			Command: "old-marked", CronSpec: "*/5 * * * *",
			Status: model.TaskRunStatusRetrying, Enabled: true, NextRunAt: &markedCursor,
		},
		{
			Name: "config-import-legacy", NodeID: node.ID, ExecutorType: "command",
			Command: "old-legacy", CronSpec: "*/5 * * * *",
			Status: model.TaskRunStatusRetrying, Enabled: true, NextRunAt: &legacyDeadline,
		},
		{
			Name: "config-import-disabled", NodeID: node.ID, ExecutorType: "command",
			Command: "old-disabled", CronSpec: "*/5 * * * *",
			Status: model.TaskRunStatusRetrying, Enabled: true, NextRunAt: &disabledCursor,
		},
	}
	for i := range tasks {
		if err := target.Create(&tasks[i]).Error; err != nil {
			t.Fatalf("create config import task %q: %v", tasks[i].Name, err)
		}
	}
	retryDeadline := now.Add(90 * time.Minute)
	effects := make([]model.TaskRunEffect, 0, len(tasks))
	for i, mode := range []model.TaskRunCronCursorMode{
		model.TaskRunCronCursorModeRegularV1,
		model.TaskRunCronCursorModeLegacy,
		model.TaskRunCronCursorModeRegularV1,
	} {
		run := model.TaskRun{
			TaskID: tasks[i].ID, NodeIDSnapshot: node.ID, TriggerType: "cron",
			Status: model.TaskRunStatusFailed,
		}
		if err := target.Create(&run).Error; err != nil {
			t.Fatalf("create config import retry predecessor %d: %v", i, err)
		}
		payload := "{}"
		if mode == model.TaskRunCronCursorModeRegularV1 {
			payload = `{"cron_cursor_mode":"regular_cursor_v1"}`
		}
		effect := model.TaskRunEffect{
			TaskRunID: run.ID, EffectKey: "retry", EffectType: model.TaskRunEffectTypeRetry,
			Payload: payload, Status: model.TaskRunEffectStatusPending, NextAttemptAt: &retryDeadline,
		}
		if err := target.Create(&effect).Error; err != nil {
			t.Fatalf("create config import retry effect %d: %v", i, err)
		}
		effects = append(effects, effect)
	}

	serveImport := func(body string) *httptest.ResponseRecorder {
		handler := NewConfigHandler(target, nil)
		router := gin.New()
		router.POST("/config/import", handler.Import)
		request := httptest.NewRequest(
			http.MethodPost, "/config/import?conflict=overwrite", strings.NewReader(body),
		)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	const nodeJSON = `"nodes":[{"name":"config-import-cursor-node","host":"10.0.0.8","port":22,"username":"root","auth_type":"key"}]`
	if err := target.Model(&model.TaskRunEffect{}).Where("id = ?", effects[0].ID).
		Update("payload", `{"cron_cursor_mode":"future_v2"}`).Error; err != nil {
		t.Fatalf("install corrupt marked retry fixture: %v", err)
	}
	corruptResponse := serveImport(fmt.Sprintf(`{%s,"tasks":[{"name":"config-import-marked","node_name":"config-import-cursor-node","executor_type":"command","command":"new-marked","cron_spec":"0 0 1 1 *","enabled":true}]}`, nodeJSON))
	if corruptResponse.Code != http.StatusInternalServerError {
		t.Fatalf("corrupt retry provenance import status=%d body=%s", corruptResponse.Code, corruptResponse.Body.String())
	}
	var unchanged model.Task
	if err := target.First(&unchanged, tasks[0].ID).Error; err != nil {
		t.Fatalf("reload task after corrupt import: %v", err)
	}
	if unchanged.Command != "old-marked" || unchanged.CronSpec != "*/5 * * * *" ||
		unchanged.NextRunAt == nil || !unchanged.NextRunAt.Equal(markedCursor) {
		t.Fatalf("corrupt import changed task state: %+v", unchanged)
	}
	if err := target.Model(&model.TaskRunEffect{}).Where("id = ?", effects[0].ID).
		Update("payload", `{"cron_cursor_mode":"regular_cursor_v1"}`).Error; err != nil {
		t.Fatalf("repair marked retry fixture: %v", err)
	}

	validResponse := serveImport(fmt.Sprintf(`{%s,"tasks":[
		{"name":"config-import-marked","node_name":"config-import-cursor-node","executor_type":"command","command":"new-marked","cron_spec":"0 0 1 1 *","enabled":true},
		{"name":"config-import-legacy","node_name":"config-import-cursor-node","executor_type":"command","command":"new-legacy","cron_spec":"0 0 1 1 *","enabled":true},
		{"name":"config-import-disabled","node_name":"config-import-cursor-node","executor_type":"command","command":"new-disabled","cron_spec":"0 0 1 1 *","enabled":false}
	]}`, nodeJSON))
	if validResponse.Code != http.StatusOK {
		t.Fatalf("valid retry provenance import status=%d body=%s", validResponse.Code, validResponse.Body.String())
	}
	var marked, legacy, disabled model.Task
	for i, task := range []*model.Task{&marked, &legacy, &disabled} {
		if err := target.First(task, tasks[i].ID).Error; err != nil {
			t.Fatalf("reload imported task %d: %v", i, err)
		}
	}
	if marked.Command != "new-marked" || marked.CronSpec != "0 0 1 1 *" ||
		marked.NextRunAt == nil || !marked.NextRunAt.After(now) || marked.NextRunAt.Equal(markedCursor) {
		t.Fatalf("marked import did not re-anchor regular cursor: %+v", marked)
	}
	if legacy.Command != "new-legacy" || legacy.CronSpec != "0 0 1 1 *" ||
		legacy.NextRunAt == nil || !legacy.NextRunAt.Equal(legacyDeadline) {
		t.Fatalf("legacy import did not preserve retry deadline: %+v", legacy)
	}
	if disabled.Command != "new-disabled" || disabled.CronSpec != "0 0 1 1 *" ||
		disabled.Enabled || disabled.NextRunAt != nil {
		t.Fatalf("disabled marked import did not clear regular cursor: %+v", disabled)
	}
	for i := range effects {
		var effect model.TaskRunEffect
		if err := target.First(&effect, effects[i].ID).Error; err != nil {
			t.Fatalf("reload retry effect %d: %v", i, err)
		}
		if effect.NextAttemptAt == nil || !effect.NextAttemptAt.Equal(retryDeadline) {
			t.Fatalf("import changed retry effect %d deadline: %v, want %v", i, effect.NextAttemptAt, retryDeadline)
		}
	}
}
