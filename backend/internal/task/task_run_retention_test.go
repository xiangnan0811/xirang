package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"

	"gorm.io/gorm"
)

func retentionCaptureManifest(t *testing.T) string {
	t.Helper()
	raw, err := model.EncodeRsyncCaptureManifest(model.RsyncCaptureManifest{
		Version: 1,
		Layout:  model.TaskRunCaptureLayoutDirectoryContents,
		Entries: []model.RsyncCaptureManifestEntry{{Path: "", Kind: "directory"}},
	})
	if err != nil {
		t.Fatalf("encode retention capture manifest: %v", err)
	}
	return raw
}

func seedRetentionGeneration(
	t *testing.T,
	db *gorm.DB,
	taskEntity model.Task,
	createdAt time.Time,
	status string,
	generationState string,
) model.TaskRun {
	t.Helper()
	var loaded model.Task
	if err := db.Preload("Node").Preload("Policy").First(&loaded, taskEntity.ID).Error; err != nil {
		t.Fatalf("load retention task: %v", err)
	}
	finishedAt := createdAt.Add(time.Minute)
	captureManifest := retentionCaptureManifest(t)
	capture, err := model.DecodeRsyncCaptureManifest(captureManifest)
	if err != nil {
		t.Fatalf("decode retention capture manifest: %v", err)
	}
	captureRoot, err := model.EncodeRsyncCaptureRootSidecar(capture.Root)
	if err != nil {
		t.Fatalf("encode retention capture root sidecar: %v", err)
	}
	run := model.TaskRun{
		TaskID:                  loaded.ID,
		NodeIDSnapshot:          loaded.NodeID,
		TriggerType:             "manual",
		Status:                  status,
		BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(loaded),
		BackupCaptureLayout:     model.TaskRunCaptureLayoutDirectoryContents,
		BackupCaptureRoot:       captureRoot,
		BackupCaptureManifest:   captureManifest,
		BackupGenerationState:   generationState,
		CreatedAt:               createdAt,
		UpdatedAt:               createdAt,
		FinishedAt:              &finishedAt,
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("create retention generation: %v", err)
	}
	return run
}

func seedExpiredHistoryRun(t *testing.T, db *gorm.DB, taskEntity model.Task, createdAt time.Time) model.TaskRun {
	t.Helper()
	run := model.TaskRun{
		TaskID:         taskEntity.ID,
		NodeIDSnapshot: taskEntity.NodeID,
		TriggerType:    "manual",
		Status:         model.TaskRunStatusFailed,
		CreatedAt:      createdAt,
		UpdatedAt:      createdAt,
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("create expired history run: %v", err)
	}
	return run
}

func retentionManager(db *gorm.DB) *Manager {
	return &Manager{db: db, taskRunRetentionDays: 1}
}

func openRetentionSettingsService(t *testing.T, db *gorm.DB) *settings.Service {
	t.Helper()
	if err := db.AutoMigrate(&model.SystemSetting{}); err != nil {
		t.Fatalf("migrate retention settings table: %v", err)
	}
	return settings.NewService(db)
}

func forceTaskRunCleanup(manager *Manager) {
	manager.lastTaskRunCleanupAt = time.Now().UTC().Add(-defaultSampleCleanupInterval - time.Second)
}

func stopRetentionWorkers(t *testing.T, manager *Manager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if manager.logDispatcher != nil {
		if err := manager.logDispatcher.Stop(ctx); err != nil {
			t.Fatalf("stop retention log worker: %v", err)
		}
	}
	if manager.sampleWriter != nil {
		if err := manager.sampleWriter.Stop(ctx); err != nil {
			t.Fatalf("stop retention sample worker: %v", err)
		}
	}
}

func installRetentionSettingUpdateAfterRead(
	t *testing.T,
	db *gorm.DB,
	svc *settings.Service,
	key string,
	value string,
) func() error {
	t.Helper()
	callbackName := fmt.Sprintf("test:retention-settings-update-after-read:%s:%d", t.Name(), time.Now().UnixNano())
	var once sync.Once
	var updateErr error
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "system_settings" {
			return
		}
		once.Do(func() {
			updateErr = svc.Update(key, value)
		})
	}); err != nil {
		t.Fatalf("register retention settings barrier: %v", err)
	}
	remove := func() {
		_ = db.Callback().Query().Remove(callbackName)
	}
	t.Cleanup(remove)
	return func() error {
		return updateErr
	}
}

func retentionTaskRunCount(t *testing.T, db *gorm.DB, runID uint) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.TaskRun{}).Where("id = ?", runID).Count(&count).Error; err != nil {
		t.Fatalf("count retention task run %d: %v", runID, err)
	}
	return count
}

func TestTaskRunRetentionUsesLiveSettings(t *testing.T) {
	runTaskRunRetentionUsesLiveSettings(t, openManagerTestDB(t))
}

func TestTaskRunRetentionUsesLiveSettingsPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionUsesLiveSettings(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionUsesLiveSettings(t *testing.T, db *gorm.DB) {
	t.Helper()
	t.Setenv("TASK_RUN_RETENTION_DAYS", "")
	settingsSvc := openRetentionSettingsService(t, db)
	if err := settingsSvc.Update("retention.task_run_days", "365"); err != nil {
		t.Fatalf("set task-run retention override: %v", err)
	}
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, settingsSvc, nil, 0, 90)
	shutdownManagerOnCleanup(t, manager)
	stopRetentionWorkers(t, manager)

	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-100 * 24 * time.Hour)
	run := seedExpiredHistoryRun(t, db, taskEntity, old)

	manager.cleanupExpiredTaskRuns()
	if got := retentionTaskRunCount(t, db, run.ID); got != 1 {
		t.Fatalf("DB retention=365 deleted 100-day run, count=%d", got)
	}

	if err := settingsSvc.Update("retention.task_run_days", "30"); err != nil {
		t.Fatalf("shrink task-run retention override: %v", err)
	}
	forceTaskRunCleanup(manager)
	manager.cleanupExpiredTaskRuns()
	if got := retentionTaskRunCount(t, db, run.ID); got != 0 {
		t.Fatalf("DB retention=30 kept 100-day run, count=%d", got)
	}

	expanded := seedExpiredHistoryRun(t, db, taskEntity, old)
	if err := settingsSvc.Update("retention.task_run_days", "365"); err != nil {
		t.Fatalf("expand task-run retention override: %v", err)
	}
	forceTaskRunCleanup(manager)
	manager.cleanupExpiredTaskRuns()
	if got := retentionTaskRunCount(t, db, expanded.ID); got != 1 {
		t.Fatalf("expanded DB retention=365 deleted new 100-day run, count=%d", got)
	}

	if err := settingsSvc.Delete("retention.task_run_days"); err != nil {
		t.Fatalf("delete task-run retention override: %v", err)
	}
	defaultRun := seedExpiredHistoryRun(t, db, taskEntity, old)
	forceTaskRunCleanup(manager)
	manager.cleanupExpiredTaskRuns()
	if got := retentionTaskRunCount(t, db, defaultRun.ID); got != 0 {
		t.Fatalf("registered default retention=90 kept 100-day run, count=%d", got)
	}

	t.Setenv("TASK_RUN_RETENTION_DAYS", "0")
	envDisabled := seedExpiredHistoryRun(t, db, taskEntity, old)
	forceTaskRunCleanup(manager)
	manager.cleanupExpiredTaskRuns()
	if got := retentionTaskRunCount(t, db, envDisabled.ID); got != 1 {
		t.Fatalf("deleted DB override with env retention=0, count=%d", got)
	}
}

func TestTaskRunRetentionFixesCutoffPerRound(t *testing.T) {
	runTaskRunRetentionFixesCutoffPerRound(t, openManagerTestDB(t))
}

func TestTaskRunRetentionFixesCutoffPerRoundPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionFixesCutoffPerRound(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionFixesCutoffPerRound(t *testing.T, db *gorm.DB) {
	t.Helper()
	settingsSvc := openRetentionSettingsService(t, db)
	if err := settingsSvc.Update("retention.task_run_days", "365"); err != nil {
		t.Fatalf("set initial task-run retention: %v", err)
	}
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, settingsSvc, nil, 0, 90)
	shutdownManagerOnCleanup(t, manager)
	stopRetentionWorkers(t, manager)
	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-100 * 24 * time.Hour)
	run := seedExpiredHistoryRun(t, db, taskEntity, old)

	updateErr := installRetentionSettingUpdateAfterRead(t, db, settingsSvc, "retention.task_run_days", "30")
	forceTaskRunCleanup(manager)
	manager.cleanupExpiredTaskRuns()
	if err := updateErr(); err != nil {
		t.Fatalf("update retention during cleanup round: %v", err)
	}
	if got := retentionTaskRunCount(t, db, run.ID); got != 1 {
		t.Fatalf("round read at 365 used later 30-day setting, count=%d", got)
	}

	forceTaskRunCleanup(manager)
	manager.cleanupExpiredTaskRuns()
	if got := retentionTaskRunCount(t, db, run.ID); got != 0 {
		t.Fatalf("next round did not use updated 30-day setting, count=%d", got)
	}

	if err := settingsSvc.Update("retention.task_run_days", "30"); err != nil {
		t.Fatalf("set reverse task-run retention: %v", err)
	}
	reverse := seedExpiredHistoryRun(t, db, taskEntity, old)
	updateErr = installRetentionSettingUpdateAfterRead(t, db, settingsSvc, "retention.task_run_days", "365")
	forceTaskRunCleanup(manager)
	manager.cleanupExpiredTaskRuns()
	if err := updateErr(); err != nil {
		t.Fatalf("expand retention during cleanup round: %v", err)
	}
	if got := retentionTaskRunCount(t, db, reverse.ID); got != 0 {
		t.Fatalf("round read at 30 used later 365-day setting, count=%d", got)
	}

	expanded := seedExpiredHistoryRun(t, db, taskEntity, old)
	forceTaskRunCleanup(manager)
	manager.cleanupExpiredTaskRuns()
	if got := retentionTaskRunCount(t, db, expanded.ID); got != 1 {
		t.Fatalf("next round did not use expanded 365-day setting, count=%d", got)
	}
}

func TestTaskRunRetentionSkipsSettingsReadFailure(t *testing.T) {
	runTaskRunRetentionSkipsSettingsReadFailure(t, openManagerTestDB(t))
}

func TestTaskRunRetentionSkipsSettingsReadFailurePostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionSkipsSettingsReadFailure(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionSkipsSettingsReadFailure(t *testing.T, db *gorm.DB) {
	t.Helper()
	t.Setenv("TASK_RUN_RETENTION_DAYS", "1")
	settingsSvc := openRetentionSettingsService(t, db)
	if err := settingsSvc.Update("retention.task_run_days", "30"); err != nil {
		t.Fatalf("set task-run retention for read failure: %v", err)
	}
	taskEntity := seedRetentionTask(t, db)
	run := seedExpiredHistoryRun(t, db, taskEntity, time.Now().UTC().Add(-100*24*time.Hour))
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, settingsSvc, nil, 1, 90)
	shutdownManagerOnCleanup(t, manager)
	stopRetentionWorkers(t, manager)

	callbackName := fmt.Sprintf("test:retention-settings-read-failure:%s:%d", t.Name(), time.Now().UnixNano())
	injected := errors.New("FAKE_SETTINGS_QUERY_FAILURE_FOR_TEST_ONLY")
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "system_settings" {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("register settings read failure: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

	manager.cleanupExpiredTaskRuns()
	if got := retentionTaskRunCount(t, db, run.ID); got != 1 {
		t.Fatalf("settings read failure fell back to env retention=1, count=%d", got)
	}
	if !manager.lastTaskRunCleanupAt.IsZero() {
		t.Fatal("settings read failure advanced cleanup throttle timestamp")
	}
}

func TestTaskRunRetentionSkipsInvalidSettingsValues(t *testing.T) {
	runTaskRunRetentionSkipsInvalidSettingsValues(t, openManagerTestDB(t))
}

func TestTaskRunRetentionSkipsInvalidSettingsValuesPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionSkipsInvalidSettingsValues(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionSkipsInvalidSettingsValues(t *testing.T, db *gorm.DB) {
	t.Helper()
	t.Setenv("TASK_RUN_RETENTION_DAYS", "1")
	settingsSvc := openRetentionSettingsService(t, db)
	taskEntity := seedRetentionTask(t, db)
	invalidValues := []string{"0", "-1", "abc", "3651", "9223372036854775808"}
	for _, value := range invalidValues {
		t.Run("value_"+strings.NewReplacer("-", "negative_", " ", "_").Replace(value), func(t *testing.T) {
			if err := settingsSvc.Update("retention.task_run_days", "30"); err != nil {
				t.Fatalf("seed task-run retention setting: %v", err)
			}
			if err := db.Model(&model.SystemSetting{}).
				Where("key = ?", "retention.task_run_days").
				Update("value", value).Error; err != nil {
				t.Fatalf("corrupt task-run retention setting with %q: %v", value, err)
			}
			run := seedExpiredHistoryRun(t, db, taskEntity, time.Now().UTC().Add(-100*24*time.Hour))
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, settingsSvc, nil, 1, 90)
			shutdownManagerOnCleanup(t, manager)
			stopRetentionWorkers(t, manager)
			manager.cleanupExpiredTaskRuns()
			if got := retentionTaskRunCount(t, db, run.ID); got != 1 {
				t.Fatalf("invalid DB retention=%q deleted history, count=%d", value, got)
			}
		})
	}
}

func TestTaskRunCaptureSidecarPersistencePreservesRawBytes(t *testing.T) {
	runTaskRunCaptureSidecarPersistencePreservesRawBytes(t, openManagerTestDB(t))
}

func TestTaskRunCaptureSidecarPersistencePreservesRawBytesPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunCaptureSidecarPersistencePreservesRawBytes(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunCaptureSidecarPersistencePreservesRawBytes(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := seedRetentionTask(t, db)
	var loadedTask model.Task
	if err := db.Preload("Node").Preload("Policy").First(&loadedTask, taskEntity.ID).Error; err != nil {
		t.Fatalf("load sidecar task: %v", err)
	}
	root := string([]byte{'r', 'o', 'o', 't', '-', 0x80, 0xff})
	path := string([]byte{'e', 'n', 't', 'r', 'y', '-', 0x81, 0xfe})
	linkTarget := string([]byte{'/', 't', 'a', 'r', 'g', 'e', 't', '-', 0x82, 0xfd})
	manifest, err := model.EncodeRsyncCaptureManifest(model.RsyncCaptureManifest{
		Version: 2,
		Layout:  model.TaskRunCaptureLayoutDirectoryRoot,
		Root:    root,
		Entries: []model.RsyncCaptureManifestEntry{
			{Path: "", Kind: "directory"},
			{Path: path, Kind: "symlink", LinkTarget: linkTarget},
		},
	})
	if err != nil {
		t.Fatalf("encode v2 sidecar manifest: %v", err)
	}
	sidecar, err := model.EncodeRsyncCaptureRootSidecar(root)
	if err != nil {
		t.Fatalf("encode v2 root sidecar: %v", err)
	}
	now := time.Now().UTC()
	run := model.TaskRun{
		TaskID:                  taskEntity.ID,
		NodeIDSnapshot:          taskEntity.NodeID,
		TriggerType:             "manual",
		Status:                  model.TaskRunStatusSuccess,
		BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(loadedTask),
		BackupCaptureLayout:     model.TaskRunCaptureLayoutDirectoryRoot,
		BackupCaptureRoot:       sidecar,
		BackupCaptureManifest:   manifest,
		BackupGenerationState:   model.TaskRunGenerationStateVerified,
		CreatedAt:               now,
		UpdatedAt:               now,
		FinishedAt:              &now,
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("persist v2 sidecar run: %v", err)
	}
	loaded, err := retentionManager(db).loadRestoreTaskWithProvenance(context.Background(), taskEntity.ID)
	if err != nil {
		t.Fatalf("load v2 sidecar restore provenance: %v", err)
	}
	if loaded.RsyncCaptureRoot != root {
		t.Fatalf("decoded v2 root bytes=%v, want %v", []byte(loaded.RsyncCaptureRoot), []byte(root))
	}
	if loaded.RsyncCaptureGenerationID != run.ID {
		t.Fatalf("decoded v2 generation=%d, want %d", loaded.RsyncCaptureGenerationID, run.ID)
	}
	decoded, err := model.DecodeRsyncCaptureManifest(loaded.RsyncCaptureManifest)
	if err != nil {
		t.Fatalf("decode persisted v2 manifest: %v", err)
	}
	if decoded.Root != root || decoded.Entries[1].Path != path || decoded.Entries[1].LinkTarget != linkTarget {
		t.Fatalf("decoded v2 evidence root=%v path=%v link=%v", []byte(decoded.Root), []byte(decoded.Entries[1].Path), []byte(decoded.Entries[1].LinkTarget))
	}

	legacyTask := seedRetentionTask(t, db)
	var loadedLegacyTask model.Task
	if err := db.Preload("Node").Preload("Policy").First(&loadedLegacyTask, legacyTask.ID).Error; err != nil {
		t.Fatalf("load legacy sidecar task: %v", err)
	}
	legacyManifest := `{"version":1,"layout":"directory_root","root":"legacy-root","entries":[{"path":"","kind":"directory"}]}`
	legacyNow := now.Add(time.Second)
	legacyRun := model.TaskRun{
		TaskID:                  legacyTask.ID,
		NodeIDSnapshot:          legacyTask.NodeID,
		TriggerType:             "manual",
		Status:                  model.TaskRunStatusSuccess,
		BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(loadedLegacyTask),
		BackupCaptureLayout:     model.TaskRunCaptureLayoutDirectoryRoot,
		BackupCaptureRoot:       "legacy-root",
		BackupCaptureManifest:   legacyManifest,
		BackupGenerationState:   model.TaskRunGenerationStateVerified,
		CreatedAt:               legacyNow,
		UpdatedAt:               legacyNow,
		FinishedAt:              &legacyNow,
	}
	if err := db.Create(&legacyRun).Error; err != nil {
		t.Fatalf("persist v1 raw sidecar run: %v", err)
	}
	legacyLoaded, err := retentionManager(db).loadRestoreTaskWithProvenance(context.Background(), legacyTask.ID)
	if err != nil {
		t.Fatalf("load v1 raw sidecar restore provenance: %v", err)
	}
	if legacyLoaded.RsyncCaptureRoot != "legacy-root" {
		t.Fatalf("decoded v1 root=%q, want legacy-root", legacyLoaded.RsyncCaptureRoot)
	}
}

func TestTaskRunRetentionKeepsLastValidGenerationAcrossRetention(t *testing.T) {
	runTaskRunRetentionKeepsLastValidGenerationAcrossRetention(t, openManagerTestDB(t))
}

func TestTaskRunRetentionKeepsLastValidGenerationAcrossRetentionPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsLastValidGenerationAcrossRetention(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsLastValidGenerationAcrossRetention(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-72 * time.Hour)
	source := seedRetentionGeneration(t, db, taskEntity, old, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified)
	history := seedExpiredHistoryRun(t, db, taskEntity, old.Add(time.Minute))
	manager := retentionManager(db)
	manager.cleanupExpiredTaskRuns()
	var kept model.TaskRun
	if err := db.First(&kept, source.ID).Error; err != nil {
		t.Fatalf("last valid capture generation was deleted: %v", err)
	}
	if kept.BackupGenerationState != model.TaskRunGenerationStateVerified {
		t.Fatalf("kept generation state=%q, want verified", kept.BackupGenerationState)
	}
	var historyCount int64
	if err := db.Model(&model.TaskRun{}).Where("id = ?", history.ID).Count(&historyCount).Error; err != nil {
		t.Fatalf("count expired history: %v", err)
	}
	if historyCount != 0 {
		t.Fatalf("ordinary history row survived cleanup")
	}
	loaded, err := manager.loadRestoreTaskWithProvenance(context.Background(), taskEntity.ID)
	if err != nil {
		t.Fatalf("last valid capture was not recoverable: %v", err)
	}
	if loaded.RsyncCaptureGenerationID != source.ID {
		t.Fatalf("restore selected generation %d, want %d", loaded.RsyncCaptureGenerationID, source.ID)
	}
}

func TestTaskRunRetentionKeepsCurrentDirtyGenerationAndBlocksFallback(t *testing.T) {
	db := openManagerTestDB(t)
	runTaskRunRetentionKeepsCurrentDirtyGenerationAndBlocksFallback(t, db)
}

func TestTaskRunRetentionKeepsCurrentDirtyGenerationAndBlocksFallbackPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsCurrentDirtyGenerationAndBlocksFallback(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsCurrentDirtyGenerationAndBlocksFallback(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-72 * time.Hour)
	verified := seedRetentionGeneration(t, db, taskEntity, old, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified)
	dirty := seedRetentionGeneration(t, db, taskEntity, old.Add(time.Minute), model.TaskRunStatusFailed, model.TaskRunGenerationStateDirty)
	manager := retentionManager(db)
	manager.cleanupExpiredTaskRuns()
	var verifiedCount int64
	if err := db.Model(&model.TaskRun{}).Where("id = ?", verified.ID).Count(&verifiedCount).Error; err != nil {
		t.Fatalf("count old verified generation: %v", err)
	}
	if verifiedCount != 0 {
		t.Fatalf("old verified generation survived a newer dirty generation")
	}
	var current model.TaskRun
	if err := db.First(&current, dirty.ID).Error; err != nil {
		t.Fatalf("current dirty generation was deleted: %v", err)
	}
	if current.BackupGenerationState != model.TaskRunGenerationStateDirty {
		t.Fatalf("current generation state=%q, want dirty", current.BackupGenerationState)
	}
	if _, err := manager.loadRestoreTaskWithProvenance(context.Background(), taskEntity.ID); !errors.Is(err, ErrRestoreRequiresNewBackup) {
		t.Fatalf("restore error=%v, want ErrRestoreRequiresNewBackup", err)
	}
}

func TestTaskRunRetentionKeepsOlderUnresolvedGeneration(t *testing.T) {
	runTaskRunRetentionKeepsOlderUnresolvedGeneration(t, openManagerTestDB(t))
}

func TestTaskRunRetentionKeepsOlderUnresolvedGenerationPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsOlderUnresolvedGeneration(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsOlderUnresolvedGeneration(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-72 * time.Hour)
	unresolved := seedRetentionGeneration(t, db, taskEntity, old, model.TaskRunStatusFailed, model.TaskRunGenerationStateUnknown)
	latest := seedRetentionGeneration(t, db, taskEntity, old.Add(time.Minute), model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified)
	history := seedExpiredHistoryRun(t, db, taskEntity, old.Add(2*time.Minute))
	retentionManager(db).cleanupExpiredTaskRuns()

	var count int64
	if err := db.Model(&model.TaskRun{}).Where("id = ?", unresolved.ID).Count(&count).Error; err != nil {
		t.Fatalf("count older unresolved generation: %v", err)
	}
	if count != 1 {
		t.Fatal("older unresolved generation was deleted")
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", latest.ID).Count(&count).Error; err != nil {
		t.Fatalf("count latest verified generation: %v", err)
	}
	if count != 1 {
		t.Fatal("latest verified generation was deleted")
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", history.ID).Count(&count).Error; err != nil {
		t.Fatalf("count ordinary expired history: %v", err)
	}
	if count != 0 {
		t.Fatal("ordinary expired history survived cleanup")
	}
}

func TestTaskRunRetentionKeepsSharedRcloneResourceHead(t *testing.T) {
	runTaskRunRetentionKeepsSharedRcloneResourceHead(t, openManagerTestDB(t))
}

func TestTaskRunRetentionKeepsSharedRcloneResourceHeadPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsSharedRcloneResourceHead(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsSharedRcloneResourceHead(t *testing.T, db *gorm.DB) {
	t.Helper()
	a := configureRetentionTaskExecutor(t, db, seedRetentionTask(t, db), "rclone")
	b := configureRetentionTaskExecutor(t, db, seedRetentionTask(t, db), "rclone")
	c := configureRetentionTaskExecutor(t, db, seedRetentionTask(t, db), "rclone")
	for _, task := range []*model.Task{&a, &b, &c} {
		if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Updates(map[string]interface{}{
			"node_id": a.NodeID, "rsync_target": "shared:backup",
		}).Error; err != nil {
			t.Fatalf("configure shared Rclone target: %v", err)
		}
		task.NodeID, task.RsyncTarget = a.NodeID, "shared:backup"
	}
	old := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Second)
	makeRun := func(task model.Task, remote, state string, created time.Time, finished *time.Time) model.TaskRun {
		t.Helper()
		task.RsyncTarget = remote + ":backup"
		run := model.TaskRun{
			TaskID: task.ID, NodeIDSnapshot: task.NodeID, ExecutorTypeSnapshot: "rclone",
			TriggerType: "manual", Status: model.TaskRunStatusSuccess,
			BackupGenerationState: state, CreatedAt: created, UpdatedAt: created, FinishedAt: finished,
		}
		switch state {
		case model.TaskRunGenerationStateDirty, model.TaskRunGenerationStateUnknown, "":
			run.Status = model.TaskRunStatusFailed
		case model.TaskRunGenerationStateNoStart:
			run.Status = model.TaskRunStatusCanceled
		case model.TaskRunGenerationStateWriting:
			run.Status, run.FinishedAt = model.TaskRunStatusRunning, nil
		}
		model.SetTaskRunResourceIdentity(&run, task)
		if run.ResourceKey == "" {
			t.Fatal("Rclone resource identity was not populated")
		}
		if err := db.Create(&run).Error; err != nil {
			t.Fatalf("create resource generation: %v", err)
		}
		return run
	}
	at := func(minutes int) *time.Time { value := old.Add(time.Duration(minutes) * time.Minute); return &value }
	// B overwrites A, then switches to another remote. A is still the latest
	// generation of its own task and remains eligible for confidence lookup.
	aOld := makeRun(a, "shared", model.TaskRunGenerationStateVerified, old, at(1))
	bOverwrite := makeRun(b, "shared", model.TaskRunGenerationStateVerified, old.Add(time.Minute), at(2))
	if err := db.Model(&model.Task{}).Where("id = ?", b.ID).Update("rsync_target", "other:backup").Error; err != nil {
		t.Fatalf("switch Rclone remote: %v", err)
	}
	b.RsyncTarget = "other:backup"
	bNew := makeRun(b, "other", model.TaskRunGenerationStateVerified, old.Add(2*time.Minute), at(3))
	// IDs and reservation times run opposite to actual completion order, as
	// when the first reservation waits in a pre-hook before writing.
	reversedLatest := makeRun(c, "reversed", model.TaskRunGenerationStateVerified, old.Add(3*time.Minute), at(7))
	reversedOlder := makeRun(b, "reversed", model.TaskRunGenerationStateVerified, old.Add(4*time.Minute), at(6))
	makeRun(b, "other", model.TaskRunGenerationStateVerified, old.Add(5*time.Minute), at(8))
	// Equal and missing completion times cannot prove which generation wrote last.
	tieA := makeRun(c, "tie", model.TaskRunGenerationStateVerified, old.Add(6*time.Minute), at(10))
	tieB := makeRun(b, "tie", model.TaskRunGenerationStateDirty, old.Add(7*time.Minute), at(10))
	uncertain := makeRun(c, "uncertain", model.TaskRunGenerationStateVerified, old.Add(8*time.Minute), nil)
	makeRun(b, "uncertain", model.TaskRunGenerationStateVerified, old.Add(9*time.Minute), at(11))
	// A proven no-start cannot replace the actual resource head.
	noStartHead := makeRun(c, "no-start", model.TaskRunGenerationStateVerified, old.Add(10*time.Minute), at(12))
	noStart := makeRun(b, "no-start", model.TaskRunGenerationStateNoStart, old.Add(11*time.Minute), at(13))
	ambiguous := makeRun(c, "ambiguous", "", old.Add(11*time.Minute), at(13))
	writing := makeRun(c, "writing", model.TaskRunGenerationStateWriting, old.Add(11*time.Minute), nil)
	unknown := makeRun(b, "unknown", model.TaskRunGenerationStateUnknown, old.Add(11*time.Minute), at(13))
	makeRun(c, "other-a", model.TaskRunGenerationStateVerified, old.Add(12*time.Minute), at(14))
	makeRun(b, "other-b", model.TaskRunGenerationStateVerified, old.Add(13*time.Minute), at(15))

	retentionManager(db).cleanupExpiredTaskRuns()
	for _, tc := range []struct {
		name string
		run  model.TaskRun
		want int64
	}{
		{"older shared generation still selected by task", aOld, 1},
		{"shared overwrite", bOverwrite, 1},
		{"superseded different remote", bNew, 0},
		{"reversed latest completion", reversedLatest, 1},
		{"reversed older completion", reversedOlder, 0},
		{"tied completion A", tieA, 1},
		{"tied completion B", tieB, 1},
		{"missing completion", uncertain, 1},
		{"head before no-start", noStartHead, 1},
		{"superseded no-start", noStart, 0},
		{"ambiguous resource head", ambiguous, 1},
		{"active writer", writing, 1},
		{"unknown writer", unknown, 1},
	} {
		if got := retentionTaskRunCount(t, db, tc.run.ID); got != tc.want {
			t.Errorf("%s retained=%d, want %d", tc.name, got, tc.want)
		}
	}
	// Once another actual write supersedes the resource head, retention can
	// remove the old invalidation row and retains only the new head.
	newHead := makeRun(b, "shared", model.TaskRunGenerationStateVerified, old.Add(14*time.Minute), at(16))
	makeRun(b, "other-b", model.TaskRunGenerationStateVerified, old.Add(15*time.Minute), at(17))
	retentionManager(db).cleanupExpiredTaskRuns()
	if got := retentionTaskRunCount(t, db, bOverwrite.ID); got != 0 {
		t.Errorf("superseded shared overwrite retained=%d, want 0", got)
	}
	if got := retentionTaskRunCount(t, db, newHead.ID); got != 1 {
		t.Errorf("new shared head retained=%d, want 1", got)
	}
}

func TestTaskRunRetentionSharedRclonePreHookOrdering(t *testing.T) {
	runTaskRunRetentionSharedRclonePreHookOrdering(t, openConcurrentManagerTestDB(t))
}

func TestTaskRunRetentionSharedRclonePreHookOrderingPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	db := openTaskRetentionPostgresDB(t, dsn)
	if err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_task_runs_resource_active_unique
		ON task_runs(resource_key) WHERE resource_key <> '' AND backup_generation_state IN ('writing', 'unknown')`).Error; err != nil {
		t.Fatalf("install shared Rclone writer fence: %v", err)
	}
	runTaskRunRetentionSharedRclonePreHookOrdering(t, db)
}

func runTaskRunRetentionSharedRclonePreHookOrdering(t *testing.T, db *gorm.DB) {
	t.Helper()
	a := configureLegacyRclonePolicy(t, db, seedLegacyRcloneTask(t, db), 0)
	if err := db.Model(&model.Policy{}).Where("id = ?", *a.PolicyID).Update("pre_hook", "wait-for-peer").Error; err != nil {
		t.Fatalf("configure pre-hook: %v", err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", a.ID).Updates(map[string]interface{}{"rsync_target": "hook-shared:backup", "enabled": true}).Error; err != nil {
		t.Fatalf("configure delayed task: %v", err)
	}
	b := model.Task{Name: "prehook-peer", NodeID: a.NodeID, ExecutorType: "rclone", Status: string(StatusPending), Enabled: true, RsyncSource: a.RsyncSource, RsyncTarget: "hook-shared:backup"}
	if err := db.Create(&b).Error; err != nil {
		t.Fatalf("create peer task: %v", err)
	}
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	hookEntered, releaseHook := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseHook) }) }
	t.Cleanup(release)
	manager.hookRunFunc = func(ctx context.Context, _ model.Task, _ string) error {
		close(hookEntered)
		select {
		case <-releaseHook:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	aID, err := manager.TriggerManual(a.ID)
	if err != nil {
		t.Fatalf("trigger delayed task: %v", err)
	}
	select {
	case <-hookEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("delayed task did not enter pre-hook")
	}
	bID, err := manager.TriggerManual(b.ID)
	if err != nil {
		t.Fatalf("trigger peer task: %v", err)
	}
	bRun := waitTaskRunTerminal(t, db, bID)
	if bRun.Status != model.TaskRunStatusSuccess || bRun.BackupGenerationState != model.TaskRunGenerationStateVerified {
		t.Fatalf("peer outcome status=%q generation=%q error=%q", bRun.Status, bRun.BackupGenerationState, bRun.LastError)
	}
	release()
	aRun := waitTaskRunTerminal(t, db, aID)
	if aRun.Status != model.TaskRunStatusSuccess || aRun.BackupGenerationState != model.TaskRunGenerationStateVerified || aRun.ResourceKey == "" || aRun.ResourceKey != bRun.ResourceKey || aID >= bID || aRun.FinishedAt == nil || bRun.FinishedAt == nil || !aRun.FinishedAt.After(*bRun.FinishedAt) {
		t.Fatalf("pre-hook reversal: delayed=%+v peer=%+v", aRun, bRun)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", a.ID).Update("rsync_target", "hook-other:backup").Error; err != nil {
		t.Fatalf("switch delayed task remote: %v", err)
	}
	if err := db.Model(&model.Policy{}).Where("id = ?", *a.PolicyID).Update("pre_hook", "").Error; err != nil {
		t.Fatalf("remove pre-hook: %v", err)
	}
	// Terminal persistence can precede release of the first manager's local
	// task lock. A separate Core can admit the successor at that point.
	successorManager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, successorManager)
	successorID, err := successorManager.TriggerManual(a.ID)
	if err != nil {
		t.Fatalf("trigger successor: %v", err)
	}
	if successor := waitTaskRunTerminal(t, db, successorID); successor.Status != model.TaskRunStatusSuccess || successor.ResourceKey == aRun.ResourceKey {
		t.Fatalf("successor outcome status=%q resource=%q error=%q", successor.Status, successor.ResourceKey, successor.LastError)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := manager.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("stop first manager: %v", err)
	}
	if err := successorManager.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("stop successor manager: %v", err)
	}
	// This test has no alert or automation dispatchers. Model their completed
	// effects so the unrelated durable-effect veto does not mask cleanup.
	if err := db.Model(&model.TaskRunEffect{}).Where("task_run_id IN ?", []uint{aID, bID, successorID}).Update("status", model.TaskRunEffectStatusSucceeded).Error; err != nil {
		t.Fatalf("settle test effects: %v", err)
	}
	if _, err := manager.cleanupExpiredTaskRunBatch(time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatalf("cleanup completed runs: %v", err)
	}
	if got := retentionTaskRunCount(t, db, aID); got != 1 {
		t.Fatalf("last actual shared writer retained=%d, want 1", got)
	}
}

func TestTaskRunRetentionKeepsRcloneVerifiedReferenceAndDirtyHead(t *testing.T) {
	runTaskRunRetentionKeepsRcloneVerifiedReferenceAndDirtyHead(t, openManagerTestDB(t))
}

func TestTaskRunRetentionKeepsRcloneVerifiedReferenceAndDirtyHeadPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsRcloneVerifiedReferenceAndDirtyHead(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsRcloneVerifiedReferenceAndDirtyHead(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := configureLegacyRclonePolicy(t, db, seedLegacyRcloneTask(t, db), 0)
	old := time.Now().UTC().Add(-72 * time.Hour)
	source := seedRcloneGeneration(t, db, taskEntity, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified, "", old)
	restore := model.TaskRun{
		TaskID:            taskEntity.ID,
		NodeIDSnapshot:    taskEntity.NodeID,
		TriggerType:       "restore",
		Status:            model.TaskRunStatusPending,
		BackupSourceRunID: source.ID,
		CreatedAt:         old.Add(time.Minute),
		UpdatedAt:         old.Add(time.Minute),
	}
	if err := db.Create(&restore).Error; err != nil {
		t.Fatalf("create Rclone source reference: %v", err)
	}
	dirty := seedRcloneGeneration(t, db, taskEntity, model.TaskRunStatusFailed, model.TaskRunGenerationStateDirty, "known partial write", old.Add(2*time.Minute))
	retentionManager(db).cleanupExpiredTaskRuns()

	var count int64
	if err := db.Model(&model.TaskRun{}).Where("id IN ?", []uint{source.ID, dirty.ID}).Count(&count).Error; err != nil {
		t.Fatalf("count Rclone verified/dirty generations: %v", err)
	}
	if count != 2 {
		t.Fatalf("Rclone verified source or dirty head was deleted, count=%d", count)
	}
	if _, err := (&Manager{db: db}).loadRestoreTaskWithProvenance(context.Background(), taskEntity.ID); !errors.Is(err, ErrRestoreRequiresNewBackup) {
		t.Fatalf("Rclone dirty head restore error=%v, want ErrRestoreRequiresNewBackup", err)
	}
}

func TestTaskRunRetentionKeepsLoneRcloneVerifiedHead(t *testing.T) {
	runTaskRunRetentionKeepsLoneRcloneVerifiedHead(t, openManagerTestDB(t))
}

func TestTaskRunRetentionKeepsLoneRcloneVerifiedHeadPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsLoneRcloneVerifiedHead(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsLoneRcloneVerifiedHead(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := configureLegacyRclonePolicy(t, db, seedLegacyRcloneTask(t, db), 0)
	head := seedRcloneGeneration(t, db, taskEntity, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified, "", time.Now().UTC().Add(-72*time.Hour))
	retentionManager(db).cleanupExpiredTaskRuns()

	var count int64
	if err := db.Model(&model.TaskRun{}).Where("id = ?", head.ID).Count(&count).Error; err != nil {
		t.Fatalf("count lone Rclone verified head: %v", err)
	}
	if count != 1 {
		t.Fatal("lone Rclone verified head was deleted")
	}
	loaded, err := (&Manager{db: db}).loadRestoreTaskWithProvenance(context.Background(), taskEntity.ID)
	if err != nil || loaded.RsyncCaptureGenerationID != head.ID {
		t.Fatalf("lone Rclone verified head restore generation=%d err=%v, want %d", loaded.RsyncCaptureGenerationID, err, head.ID)
	}
}

func TestTaskRunRetentionKeepsRcloneVerifiedHeadAfterNoStart(t *testing.T) {
	runTaskRunRetentionKeepsRcloneVerifiedHeadAfterNoStart(t, openManagerTestDB(t))
}

func TestTaskRunRetentionKeepsRcloneVerifiedHeadAfterNoStartPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsRcloneVerifiedHeadAfterNoStart(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsRcloneVerifiedHeadAfterNoStart(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := configureLegacyRclonePolicy(t, db, seedLegacyRcloneTask(t, db), 0)
	old := time.Now().UTC().Add(-72 * time.Hour)
	head := seedRcloneGeneration(t, db, taskEntity, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified, "", old)
	noStart := seedRcloneGeneration(t, db, taskEntity, model.TaskRunStatusFailed, model.TaskRunGenerationStateNoStart, "", old.Add(time.Minute))
	retentionManager(db).cleanupExpiredTaskRuns()

	var count int64
	if err := db.Model(&model.TaskRun{}).Where("id IN ?", []uint{head.ID, noStart.ID}).Count(&count).Error; err != nil {
		t.Fatalf("count Rclone head/no-start rows: %v", err)
	}
	if count != 2 {
		t.Fatalf("Rclone verified head was deleted before no-start skip, count=%d", count)
	}
	loaded, err := (&Manager{db: db}).loadRestoreTaskWithProvenance(context.Background(), taskEntity.ID)
	if err != nil || loaded.RsyncCaptureGenerationID != head.ID {
		t.Fatalf("Rclone no-start restore generation=%d err=%v, want %d", loaded.RsyncCaptureGenerationID, err, head.ID)
	}
}

func TestTaskRunRetentionKeepsRcloneAmbiguousEmptyHead(t *testing.T) {
	runTaskRunRetentionKeepsRcloneAmbiguousEmptyHead(t, openManagerTestDB(t))
}

func TestTaskRunRetentionKeepsRcloneAmbiguousEmptyHeadPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsRcloneAmbiguousEmptyHead(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsRcloneAmbiguousEmptyHead(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := configureLegacyRclonePolicy(t, db, seedLegacyRcloneTask(t, db), 0)
	old := time.Now().UTC().Add(-72 * time.Hour)
	source := seedRcloneGeneration(t, db, taskEntity, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified, "", old)
	head := seedRcloneGeneration(t, db, taskEntity, model.TaskRunStatusFailed, "", "ambiguous partial write", old.Add(time.Minute))
	retentionManager(db).cleanupExpiredTaskRuns()

	var count int64
	if err := db.Model(&model.TaskRun{}).Where("id IN ?", []uint{source.ID, head.ID}).Count(&count).Error; err != nil {
		t.Fatalf("count Rclone verified/ambiguous rows: %v", err)
	}
	if count != 2 {
		t.Fatalf("Rclone ambiguous empty head or predecessor was deleted, count=%d", count)
	}
	if _, err := (&Manager{db: db}).loadRestoreTaskWithProvenance(context.Background(), taskEntity.ID); !errors.Is(err, ErrRestoreRequiresNewBackup) {
		t.Fatalf("Rclone ambiguous empty head restore error=%v, want ErrRestoreRequiresNewBackup", err)
	}
}

func TestTaskRunRetentionPreservesPredecessorDuringActiveDirtyNoStart(t *testing.T) {
	runTaskRunRetentionPreservesPredecessorDuringActiveDirtyNoStart(t, openManagerTestDB(t))
}

func TestTaskRunRetentionPreservesPredecessorDuringActiveDirtyNoStartPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionPreservesPredecessorDuringActiveDirtyNoStart(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionPreservesPredecessorDuringActiveDirtyNoStart(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-72 * time.Hour)
	source := seedRetentionGeneration(t, db, taskEntity, old, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified)

	manager := NewManager(db, stubExecutorFactory{
		executor: &noStartCompatibilityExecutor{err: errors.New("RETENTION_NO_START_FOR_TEST_ONLY")},
	}, nil, nil, nil, nil, 8, 1)
	shutdownManagerOnCleanup(t, manager)
	manager.afterLegacyRsyncGenerationArm = func() {
		// Exercise the real runner lifecycle at the only interval where a
		// dirty successor is active but has not yet been cleared.
		manager.cleanupExpiredTaskRuns()
	}

	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	manager.runTask(taskEntity.ID, runID, "manual", generateChainRunID())
	var noStartRun model.TaskRun
	if err := db.First(&noStartRun, runID).Error; err != nil {
		t.Fatalf("load no-start run: %v", err)
	}
	if noStartRun.Status != model.TaskRunStatusFailed || noStartRun.BackupGenerationState != "" {
		t.Fatalf("no-start run status=%q state=%q, want failed/empty", noStartRun.Status, noStartRun.BackupGenerationState)
	}
	var kept model.TaskRun
	if err := db.First(&kept, source.ID).Error; err != nil {
		t.Fatalf("active dirty successor caused valid predecessor deletion: %v", err)
	}
	if _, err := manager.loadRestoreTaskWithProvenance(context.Background(), taskEntity.ID); err != nil {
		t.Fatalf("verified predecessor was not recoverable after no-start clear: %v", err)
	}
}

func TestTaskRunRetentionKeepsPendingRestoreSourceReference(t *testing.T) {
	db := openManagerTestDB(t)
	runTaskRunRetentionKeepsPendingRestoreSourceReference(t, db)
}

func TestTaskRunRetentionKeepsPendingRestoreSourceReferencePostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsPendingRestoreSourceReference(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsPendingRestoreSourceReference(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-72 * time.Hour)
	source := seedRetentionGeneration(t, db, taskEntity, old, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified)
	restore := model.TaskRun{
		TaskID:            taskEntity.ID,
		NodeIDSnapshot:    taskEntity.NodeID,
		TriggerType:       "restore",
		Status:            model.TaskRunStatusPending,
		BackupSourceRunID: source.ID,
		CreatedAt:         old.Add(time.Minute),
		UpdatedAt:         old.Add(time.Minute),
	}
	if err := db.Create(&restore).Error; err != nil {
		t.Fatalf("create pending restore run: %v", err)
	}
	retentionManager(db).cleanupExpiredTaskRuns()
	var kept model.TaskRun
	if err := db.First(&kept, source.ID).Error; err != nil {
		t.Fatalf("pending restore source was deleted: %v", err)
	}
	if kept.ID != source.ID {
		t.Fatalf("kept source id=%d, want %d", kept.ID, source.ID)
	}
}

func TestTaskRunRetentionKeepsActiveDrillSourceReference(t *testing.T) {
	db := openManagerTestDB(t)
	runTaskRunRetentionKeepsActiveDrillSourceReference(t, db)
}

func TestTaskRunRetentionKeepsActiveDrillSourceReferencePostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsActiveDrillSourceReference(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsActiveDrillSourceReference(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-72 * time.Hour)
	source := seedRetentionGeneration(t, db, taskEntity, old, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified)
	drill := model.TaskRun{
		TaskID:         taskEntity.ID,
		NodeIDSnapshot: taskEntity.NodeID,
		TriggerType:    "drill",
		Status:         model.TaskRunStatusPending,
		CreatedAt:      old.Add(time.Minute),
		UpdatedAt:      old.Add(time.Minute),
	}
	if err := db.Create(&drill).Error; err != nil {
		t.Fatalf("create pending drill run: %v", err)
	}
	evidence := model.RestoreDrillEvidence{
		TaskID:           taskEntity.ID,
		TaskRunID:        drill.ID,
		SourceTaskRunID:  &source.ID,
		SandboxNodeID:    taskEntity.NodeID,
		SandboxPath:      "/tmp/xirang-retention-drill",
		Status:           model.TaskRunStatusPending,
		RestoreStatus:    model.TaskRunStatusPending,
		VerifyStatus:     model.TaskRunStatusPending,
		PostVerifyStatus: model.TaskRunStatusSkipped,
		CleanupStatus:    model.TaskRunStatusSkipped,
		CreatedAt:        old.Add(time.Minute),
		UpdatedAt:        old.Add(time.Minute),
	}
	if err := db.Create(&evidence).Error; err != nil {
		t.Fatalf("create active drill evidence: %v", err)
	}
	retentionManager(db).cleanupExpiredTaskRuns()
	var kept model.TaskRun
	if err := db.First(&kept, source.ID).Error; err != nil {
		t.Fatalf("active drill source was deleted: %v", err)
	}
}

func TestDrillReservationRevalidatesSourceAfterRetention(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-72 * time.Hour)
	source := model.TaskRun{
		TaskID:         taskEntity.ID,
		NodeIDSnapshot: taskEntity.NodeID,
		TriggerType:    "manual",
		Status:         model.TaskRunStatusSuccess,
		CreatedAt:      old,
		UpdatedAt:      old,
	}
	if err := db.Create(&source).Error; err != nil {
		t.Fatalf("create drill source: %v", err)
	}
	manager := &Manager{
		db:                 db,
		drillOwnerID:       "retention-drill-owner",
		drillRecoveryLease: time.Minute,
		nodeWriteAdmission: &nodeWriteAdmissionFake{},
	}
	policy := model.Policy{ID: 1, DrillRestorePath: "/tmp/xirang-retention-drill"}
	sandbox := model.Node{ID: taskEntity.NodeID + 1, Name: "retention-sandbox"}
	evidence, err := manager.pendingDrillEvidence(context.Background(), policy, taskEntity, sandbox)
	if err != nil {
		t.Fatalf("prepare drill evidence: %v", err)
	}
	if evidence.SourceTaskRunID == nil || *evidence.SourceTaskRunID != source.ID {
		t.Fatalf("preflight source=%v, want %d", evidence.SourceTaskRunID, source.ID)
	}

	retentionManager(db).cleanupExpiredTaskRuns()
	var sourceCount int64
	if err := db.Model(&model.TaskRun{}).Where("id = ?", source.ID).Count(&sourceCount).Error; err != nil {
		t.Fatalf("count cleaned drill source: %v", err)
	}
	if sourceCount != 0 {
		t.Fatal("source without capture evidence unexpectedly survived cleanup")
	}

	run, err := manager.reserveDrillRun(context.Background(), taskEntity, evidence)
	if err != nil {
		t.Fatalf("reserve drill after source cleanup: %v", err)
	}
	var stored model.RestoreDrillEvidence
	if err := db.Where("task_run_id = ?", run.ID).First(&stored).Error; err != nil {
		t.Fatalf("load reserved drill evidence: %v", err)
	}
	if stored.SourceTaskRunID != nil {
		t.Fatalf("reserved drill retained stale source reference %d", *stored.SourceTaskRunID)
	}
}

func TestTaskRunRetentionCleanupAndDrillReservationSerialize(t *testing.T) {
	runTaskRunRetentionCleanupAndDrillReservationSerialize(t, openConcurrentManagerTestDB(t))
}

func TestTaskRunRetentionCleanupAndDrillReservationSerializePostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionCleanupAndDrillReservationSerialize(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionCleanupAndDrillReservationSerialize(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, reserveFirst := range []bool{true, false} {
		name := "cleanup-first"
		if reserveFirst {
			name = "reserve-first"
		}
		t.Run(name, func(t *testing.T) {
			taskEntity := seedRetentionTask(t, db)
			old := time.Now().UTC().Add(-72 * time.Hour)
			source := model.TaskRun{
				TaskID:         taskEntity.ID,
				NodeIDSnapshot: taskEntity.NodeID,
				TriggerType:    "manual",
				Status:         model.TaskRunStatusSuccess,
				CreatedAt:      old,
				UpdatedAt:      old,
			}
			if err := db.Create(&source).Error; err != nil {
				t.Fatalf("create drill source: %v", err)
			}
			manager := &Manager{
				db:                 db,
				drillOwnerID:       fmt.Sprintf("retention-drill-owner-%d", taskEntity.ID),
				drillRecoveryLease: time.Minute,
				nodeWriteAdmission: &nodeWriteAdmissionFake{},
			}
			policy := model.Policy{ID: 1, DrillRestorePath: "/tmp/xirang-retention-drill"}
			sandbox := model.Node{ID: taskEntity.NodeID + 1, Name: "retention-sandbox"}
			evidence, err := manager.pendingDrillEvidence(context.Background(), policy, taskEntity, sandbox)
			if err != nil {
				t.Fatalf("prepare drill evidence: %v", err)
			}
			if evidence.SourceTaskRunID == nil || *evidence.SourceTaskRunID != source.ID {
				t.Fatalf("preflight source=%v, want %d", evidence.SourceTaskRunID, source.ID)
			}

			cleanupManager := retentionManager(db)
			var reserveEntered <-chan struct{}
			var cleanupEntered <-chan struct{}
			var release func()
			var removeGate func()
			if reserveFirst {
				reserveEntered, release, removeGate = installTaskRunCreateGate(t, db, taskEntity.ID, "drill")
			} else {
				cleanupEntered, release, removeGate = installTaskRowUpdateGate(t, db)
			}
			var wait sync.WaitGroup
			var cleanupCount int64
			var cleanupErr error
			var reserved model.TaskRun
			var reserveErr error
			cleanupDone := make(chan struct{})
			reserveDone := make(chan struct{})
			startCleanup := func() {
				wait.Add(1)
				go func() {
					defer wait.Done()
					cleanupCount, cleanupErr = cleanupManager.cleanupExpiredTaskRunBatch(time.Now().UTC().Add(-24 * time.Hour))
					close(cleanupDone)
				}()
			}
			startReserve := func() {
				wait.Add(1)
				go func() {
					defer wait.Done()
					reserved, reserveErr = manager.reserveDrillRun(context.Background(), taskEntity, evidence)
					close(reserveDone)
				}()
			}
			if reserveFirst {
				startReserve()
				select {
				case <-reserveEntered:
				case <-time.After(3 * time.Second):
					t.Fatal("drill reserve transaction did not reach task-run create gate")
				}
				startCleanup()
				select {
				case <-cleanupDone:
					t.Fatal("cleanup completed while drill reservation held task lock")
				case <-time.After(250 * time.Millisecond):
				}
			} else {
				startCleanup()
				select {
				case <-cleanupEntered:
				case <-time.After(3 * time.Second):
					t.Fatal("cleanup transaction did not reach task-row lock gate")
				}
				startReserve()
				select {
				case <-reserveDone:
					t.Fatal("drill reservation completed while cleanup held task lock")
				case <-time.After(250 * time.Millisecond):
				}
			}
			release()
			wait.Wait()
			removeGate()
			if cleanupErr != nil {
				t.Fatalf("cleanup error: %v", cleanupErr)
			}
			if reserveErr != nil {
				t.Fatalf("drill reservation error: %v", reserveErr)
			}
			if !reserveFirst && cleanupCount == 0 {
				t.Fatal("cleanup did not process the expired drill source")
			}
			var stored model.RestoreDrillEvidence
			if err := db.Where("task_run_id = ?", reserved.ID).First(&stored).Error; err != nil {
				t.Fatalf("load reserved drill evidence: %v", err)
			}
			var dangling int64
			if err := db.Model(&model.RestoreDrillEvidence{}).
				Where("source_task_run_id IS NOT NULL").
				Where("NOT EXISTS (SELECT 1 FROM task_runs AS source WHERE source.id = restore_drill_evidences.source_task_run_id)").
				Count(&dangling).Error; err != nil {
				t.Fatalf("count dangling drill references: %v", err)
			}
			if dangling != 0 {
				t.Fatalf("cleanup left %d dangling drill references", dangling)
			}
			if reserveFirst {
				if stored.SourceTaskRunID == nil || *stored.SourceTaskRunID != source.ID {
					t.Fatalf("reserve-first source=%v, want %d", stored.SourceTaskRunID, source.ID)
				}
				if err := db.First(&model.TaskRun{}, source.ID).Error; err != nil {
					t.Fatalf("reserve-first source was deleted: %v", err)
				}
			} else if stored.SourceTaskRunID != nil {
				t.Fatalf("cleanup-first retained stale source reference %d", *stored.SourceTaskRunID)
			}
		})
	}
}

func TestTaskRunRetentionCleanupAndRestoreReservationSerialize(t *testing.T) {
	runTaskRunRetentionCleanupAndRestoreReservationSerialize(t, openConcurrentManagerTestDB(t))
}

func TestTaskRunRetentionCleanupAndRestoreReservationSerializePostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionCleanupAndRestoreReservationSerialize(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionCleanupAndRestoreReservationSerialize(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, reserveFirst := range []bool{true, false} {
		name := "cleanup-first"
		if reserveFirst {
			name = "reserve-first"
		}
		t.Run(name, func(t *testing.T) {
			taskEntity := seedRetentionTask(t, db)
			old := time.Now().UTC().Add(-72 * time.Hour)
			obsolete := seedRetentionGeneration(t, db, taskEntity, old, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified)
			source := seedRetentionGeneration(t, db, taskEntity, old.Add(time.Minute), model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified)
			historyLog := model.TaskLog{
				TaskID:    taskEntity.ID,
				TaskRunID: &obsolete.ID,
				Level:     "info",
				Message:   "obsolete retention generation",
				CreatedAt: old,
			}
			if err := db.Create(&historyLog).Error; err != nil {
				t.Fatalf("create obsolete generation log: %v", err)
			}

			cleanupManager := retentionManager(db)
			reserveManager := &Manager{db: db}
			requested := model.TaskRun{
				TaskID:            taskEntity.ID,
				TriggerType:       "restore",
				Status:            model.TaskRunStatusPending,
				BackupSourceRunID: source.ID,
			}
			var reserveEntered <-chan struct{}
			var cleanupEntered <-chan struct{}
			var release func()
			var removeGate func()
			if reserveFirst {
				reserveEntered, release, removeGate = installTaskRunCreateGate(t, db, taskEntity.ID, "restore")
			} else {
				cleanupEntered, release, removeGate = installTaskRowUpdateGate(t, db)
			}

			var wait sync.WaitGroup
			var cleanupCount int64
			var cleanupErr error
			var reserved model.TaskRun
			var reserveErr error
			cleanupDone := make(chan struct{})
			reserveDone := make(chan struct{})
			startCleanup := func() {
				wait.Add(1)
				go func() {
					defer wait.Done()
					cleanupCount, cleanupErr = cleanupManager.cleanupExpiredTaskRunBatch(time.Now().UTC().Add(-24 * time.Hour))
					close(cleanupDone)
				}()
			}
			startReserve := func() {
				wait.Add(1)
				go func() {
					defer wait.Done()
					reserved, reserveErr = reserveManager.reserveTaskRun(context.Background(), taskEntity.NodeID, requested)
					close(reserveDone)
				}()
			}
			if reserveFirst {
				// The reserve transaction acquires the task lock before its
				// create gate. Cleanup must wait until this transaction
				// commits, then recheck its obsolete candidate set.
				startReserve()
				select {
				case <-reserveEntered:
				case <-time.After(3 * time.Second):
					t.Fatal("reserve transaction did not reach task-run create gate")
				}
				startCleanup()
				select {
				case <-cleanupDone:
					t.Fatal("cleanup completed while reservation held task lock")
				case <-time.After(250 * time.Millisecond):
				}
			} else {
				// Cleanup locks the task before the recheck. Reservation must
				// wait until cleanup commits, so the source reference cannot
				// be created against a stale candidate snapshot.
				startCleanup()
				select {
				case <-cleanupEntered:
				case <-time.After(3 * time.Second):
					t.Fatal("cleanup transaction did not reach task-row lock gate")
				}
				startReserve()
				select {
				case <-reserveDone:
					t.Fatal("reservation completed while cleanup held task lock")
				case <-time.After(250 * time.Millisecond):
				}
			}
			release()
			wait.Wait()
			removeGate()
			if cleanupErr != nil {
				t.Fatalf("cleanup error: %v", cleanupErr)
			}
			if reserveErr != nil {
				t.Fatalf("reservation error: %v", reserveErr)
			}
			if cleanupCount == 0 {
				t.Fatal("cleanup did not delete the obsolete generation")
			}
			if reserved.BackupSourceRunID != source.ID {
				t.Fatalf("reserved source id=%d, want %d", reserved.BackupSourceRunID, source.ID)
			}
			var kept model.TaskRun
			if err := db.First(&kept, source.ID).Error; err != nil {
				t.Fatalf("successful reservation lost its source: %v", err)
			}
			var obsoleteCount int64
			if err := db.Model(&model.TaskRun{}).Where("id = ?", obsolete.ID).Count(&obsoleteCount).Error; err != nil {
				t.Fatalf("count obsolete generation: %v", err)
			}
			if obsoleteCount != 0 {
				t.Fatal("obsolete generation survived cleanup")
			}
			var logCount int64
			if err := db.Model(&model.TaskLog{}).Where("id = ?", historyLog.ID).Count(&logCount).Error; err != nil {
				t.Fatalf("count obsolete generation log: %v", err)
			}
			if logCount != 0 {
				t.Fatal("obsolete generation log survived cleanup")
			}
			var dangling int64
			if err := db.Model(&model.TaskRun{}).
				Where("backup_source_run_id <> 0").
				Where("NOT EXISTS (SELECT 1 FROM task_runs AS source WHERE source.id = task_runs.backup_source_run_id)").
				Count(&dangling).Error; err != nil {
				t.Fatalf("count dangling restore references: %v", err)
			}
			if dangling != 0 {
				t.Fatalf("cleanup left %d dangling restore references", dangling)
			}
		})
	}
}
func TestTaskRunRetentionCleanupIsAtomic(t *testing.T) {
	runTaskRunRetentionCleanupIsAtomic(t, openManagerTestDB(t))
}

func TestTaskRunRetentionCleanupIsAtomicPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionCleanupIsAtomic(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionCleanupIsAtomic(t *testing.T, db *gorm.DB) {
	t.Helper()
	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-72 * time.Hour)
	run := seedExpiredHistoryRun(t, db, taskEntity, old)
	log := model.TaskLog{
		TaskID:    taskEntity.ID,
		TaskRunID: &run.ID,
		Level:     "info",
		Message:   "retention atomicity",
		CreatedAt: old,
	}
	if err := db.Create(&log).Error; err != nil {
		t.Fatalf("create retention log: %v", err)
	}
	alert := model.Alert{
		NodeID:      taskEntity.NodeID,
		NodeName:    "retention-node",
		TaskID:      &taskEntity.ID,
		TaskRunID:   &run.ID,
		Severity:    "warning",
		Status:      "resolved",
		ErrorCode:   "RETENTION_ATOMICITY",
		Message:     "retention atomicity",
		TriggeredAt: old,
	}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatalf("create retention alert: %v", err)
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).Update("started_at", old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskRunSourceNode{RunID: run.ID, NodeID: taskEntity.NodeID}).Error; err != nil {
		t.Fatal(err)
	}
	sample := model.TaskTrafficSample{TaskID: taskEntity.ID, NodeID: taskEntity.NodeID, RunStartedAt: old, SampledAt: old}
	if err := db.Create(&sample).Error; err != nil {
		t.Fatal(err)
	}

	callbackName := fmt.Sprintf("test:retention-cleanup-rollback-%d", run.ID)
	injected := false
	if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "alerts" && !injected {
			injected = true
			injectedErr := errors.New("RETENTION_CLEANUP_ATOMICITY_INJECTION")
			_ = tx.AddError(injectedErr)
		}
	}); err != nil {
		t.Fatalf("register retention rollback injection: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Callback().Update().Remove(callbackName)
	})

	retentionManager(db).cleanupExpiredTaskRuns()
	if !injected {
		t.Fatal("retention cleanup did not reach alert reference update")
	}
	var runCount int64
	if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).Count(&runCount).Error; err != nil {
		t.Fatalf("count rolled-back task run: %v", err)
	}
	if runCount != 1 {
		t.Fatalf("task run count=%d after rollback, want 1", runCount)
	}
	var logCount int64
	if err := db.Model(&model.TaskLog{}).Where("id = ?", log.ID).Count(&logCount).Error; err != nil {
		t.Fatalf("count rolled-back task log: %v", err)
	}
	if logCount != 1 {
		t.Fatalf("task log count=%d after rollback, want 1", logCount)
	}
	var storedAlert model.Alert
	if err := db.First(&storedAlert, alert.ID).Error; err != nil {
		t.Fatalf("load rolled-back alert: %v", err)
	}
	if storedAlert.TaskRunID == nil || *storedAlert.TaskRunID != run.ID {
		t.Fatalf("alert task_run_id=%v after rollback, want %d", storedAlert.TaskRunID, run.ID)
	}
	for _, table := range []string{"alert_source_nodes", "traffic_sample_source_nodes"} {
		var count int64
		if err := db.Table(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("%s rows after rollback=%d: %v", table, count, err)
		}
	}
}

func configureRetentionTaskExecutor(t *testing.T, db *gorm.DB, taskEntity model.Task, executorType string) model.Task {
	t.Helper()
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("executor_type", executorType).Error; err != nil {
		t.Fatalf("configure retention task executor %q: %v", executorType, err)
	}
	if err := db.Preload("Node").Preload("Policy").First(&taskEntity, taskEntity.ID).Error; err != nil {
		t.Fatalf("reload retention task executor %q: %v", executorType, err)
	}
	return taskEntity
}

func seedRetentionRecoveryPoint(
	t *testing.T,
	db *gorm.DB,
	producer model.TaskRun,
	semantics backupasset.PointVersionSemantics,
	state backupasset.RecoveryPointState,
	mutate func(*model.RecoveryPoint, time.Time),
) model.RecoveryPoint {
	t.Helper()
	producerRunID := producer.ID
	return seedRetentionRecoveryPointReference(
		t, db, fmt.Sprintf("%032x", uint64(producer.ID)), producer.TaskID,
		producer.NodeIDSnapshot, &producerRunID, semantics, state, mutate,
	)
}

func seedRetentionRecoveryPointReference(
	t *testing.T,
	db *gorm.DB,
	pointID string,
	taskID uint,
	nodeID uint,
	producerRunID *uint,
	semantics backupasset.PointVersionSemantics,
	state backupasset.RecoveryPointState,
	mutate func(*model.RecoveryPoint, time.Time),
) model.RecoveryPoint {
	t.Helper()
	now := time.Now().UTC().Add(-72 * time.Hour)
	point := model.RecoveryPoint{
		ID:                        pointID,
		RepositoryID:              fmt.Sprintf("%032x", uint64(taskID)+0x1000000000000000),
		ProducingTaskID:           &taskID,
		ProducingTaskRunID:        producerRunID,
		ProducingTaskNameSnapshot: fmt.Sprintf("retention-task-%d", taskID),
		ProducingNodeIDSnapshot:   nodeID,
		ProducingNodeNameSnapshot: "retention-node",
		LineageJSON:               `{}`,
		EncryptedProviderLocator:  "retention-provider-locator",
		Semantics:                 string(semantics),
		State:                     string(state),
		CapturedAt:                &now,
		SourceFingerprint:         strings.Repeat("a", 32) + pointID,
		ManifestDigestAlgorithm:   "sha256",
		ManifestDigest:            strings.Repeat("b", 64),
		ConsistencyJSON:           `{}`,
		FidelityJSON:              `{}`,
		CapabilityRevision:        1,
		CapabilitiesJSON:          `{}`,
		ImmutabilityLevel:         string(backupasset.ImmutabilityXirangManaged),
		PhysicalAvailability:      string(backupasset.PhysicalOnline),
		HoldState:                 string(backupasset.HoldNone),
		CreatedAt:                 now,
		UpdatedAt:                 now,
	}
	if semantics == backupasset.PointNativeSnapshot {
		point.ImmutabilityLevel = string(backupasset.ImmutabilityStorageWORM)
	}
	if semantics == backupasset.PointMutableHead {
		point.LineageJSON = fmt.Sprintf(`{"producing_task_id":%d}`, taskID)
		point.ImmutabilityLevel = string(backupasset.ImmutabilityMutable)
		point.CapturedAt = nil
		point.ObservedAt = &now
		if state == backupasset.RecoveryPointRetired {
			point.EncryptedProviderLocator = ""
			point.EncryptedRollbackLocator = "retention-rollback-locator"
			retiredAt := now.Add(time.Minute)
			reason := string(backupasset.RetirementWithdrawn)
			point.RetiredAt = &retiredAt
			point.RetirementReason = &reason
		}
	}
	switch state {
	case backupasset.RecoveryPointCommitted,
		backupasset.RecoveryPointDegraded,
		backupasset.RecoveryPointExpiring,
		backupasset.RecoveryPointExpired,
		backupasset.RecoveryPointPurgeBlocked:
		committedAt := now.Add(time.Minute)
		point.CommittedAt = &committedAt
	}
	if mutate != nil {
		mutate(&point, now)
	}
	if err := db.Create(&point).Error; err != nil {
		t.Fatalf("create retention recovery point %s: %v", point.ID, err)
	}
	return point
}

func seedRetentionLogAndAlert(
	t *testing.T,
	db *gorm.DB,
	taskEntity model.Task,
	run model.TaskRun,
	label string,
) (model.TaskLog, model.Alert) {
	t.Helper()
	runID := run.ID
	createdAt := run.CreatedAt
	log := model.TaskLog{
		TaskID:    taskEntity.ID,
		TaskRunID: &runID,
		Level:     "info",
		Message:   "retention-" + label,
		CreatedAt: createdAt,
	}
	if err := db.Create(&log).Error; err != nil {
		t.Fatalf("create retention %s log: %v", label, err)
	}
	taskID := taskEntity.ID
	alert := model.Alert{
		NodeID:      taskEntity.NodeID,
		NodeName:    "retention-node",
		TaskID:      &taskID,
		TaskRunID:   &runID,
		Severity:    "warning",
		Status:      "resolved",
		ErrorCode:   "RETENTION_" + strings.ToUpper(label),
		Message:     "retention-" + label,
		Tags:        "[]",
		TriggeredAt: createdAt,
		CreatedAt:   createdAt,
		UpdatedAt:   createdAt,
	}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatalf("create retention %s alert: %v", label, err)
	}
	return log, alert
}

func assertRetentionRecoveryPointProducer(t *testing.T, db *gorm.DB, pointID string, wantRunID uint) {
	t.Helper()
	var point model.RecoveryPoint
	if err := db.First(&point, "id = ?", pointID).Error; err != nil {
		t.Fatalf("load retention recovery point %s: %v", pointID, err)
	}
	if point.ProducingTaskRunID == nil || *point.ProducingTaskRunID != wantRunID {
		t.Fatalf("retention recovery point %s producer=%v, want %d", pointID, point.ProducingTaskRunID, wantRunID)
	}
}

func ensureRetentionAssetEncryptionKey(t *testing.T) {
	t.Helper()
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
}

func TestTaskRunRetentionKeepsRecoveryPointProducer(t *testing.T) {
	runTaskRunRetentionKeepsRecoveryPointProducer(t, openManagerTestDB(t))
}

func TestTaskRunRetentionKeepsRecoveryPointProducerPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionKeepsRecoveryPointProducer(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionKeepsRecoveryPointProducer(t *testing.T, db *gorm.DB) {
	t.Helper()
	ensureRetentionAssetEncryptionKey(t)
	type protectionCase struct {
		name            string
		executorType    string
		generationState string
		runStatus       string
		newerGeneration bool
		semantics       backupasset.PointVersionSemantics
		state           backupasset.RecoveryPointState
		withDependents  bool
		mutatePoint     func(*model.RecoveryPoint, time.Time)
	}
	cases := []protectionCase{
		{
			name: "restic-empty-generation", executorType: "restic",
			runStatus: model.TaskRunStatusSuccess, semantics: backupasset.PointNativeSnapshot,
			state: backupasset.RecoveryPointCommitted,
		},
		{
			name: "rsync-known-terminal-generation", executorType: "rsync",
			generationState: model.TaskRunGenerationStateVerified, runStatus: model.TaskRunStatusSuccess,
			newerGeneration: true, semantics: backupasset.PointXirangManifest,
			state: backupasset.RecoveryPointCommitted,
		},
		{
			name: "rclone-known-terminal-generation", executorType: "rclone",
			generationState: model.TaskRunGenerationStateVerified, runStatus: model.TaskRunStatusSuccess,
			newerGeneration: true, semantics: backupasset.PointXirangManifest,
			state: backupasset.RecoveryPointCommitted,
		},
		{
			name: "committed-retention-future", executorType: "restic",
			runStatus: model.TaskRunStatusSuccess, semantics: backupasset.PointNativeSnapshot,
			state: backupasset.RecoveryPointCommitted, withDependents: true,
			mutatePoint: func(point *model.RecoveryPoint, _ time.Time) {
				retentionUntil := time.Now().UTC().Add(48 * time.Hour)
				point.RetentionUntil = &retentionUntil
			},
		},
		{
			name: "committed-active-hold", executorType: "restic",
			runStatus: model.TaskRunStatusSuccess, semantics: backupasset.PointNativeSnapshot,
			state: backupasset.RecoveryPointCommitted,
			mutatePoint: func(point *model.RecoveryPoint, now time.Time) {
				point.HoldState = string(backupasset.HoldActive)
				holdUntil := now.Add(48 * time.Hour)
				point.HoldUntil = &holdUntil
			},
		},
		{
			name: "preparing", executorType: "restic",
			runStatus: model.TaskRunStatusFailed, semantics: backupasset.PointNativeSnapshot,
			state: backupasset.RecoveryPointPreparing,
		},
		{
			name: "verifying", executorType: "restic",
			runStatus: model.TaskRunStatusFailed, semantics: backupasset.PointNativeSnapshot,
			state: backupasset.RecoveryPointVerifying,
		},
		{
			name: "failed", executorType: "restic",
			runStatus: model.TaskRunStatusFailed, semantics: backupasset.PointNativeSnapshot,
			state: backupasset.RecoveryPointFailed,
		},
		{
			name: "expired", executorType: "restic",
			runStatus: model.TaskRunStatusSuccess, semantics: backupasset.PointNativeSnapshot,
			state: backupasset.RecoveryPointExpired,
			mutatePoint: func(point *model.RecoveryPoint, now time.Time) {
				retentionUntil := now.Add(-24 * time.Hour)
				point.RetentionUntil = &retentionUntil
			},
		},
	}

	for _, testCase := range cases {
		testCase := testCase
		t.Run(testCase.name, func(t *testing.T) {
			t.Helper()
			producerTask := configureRetentionTaskExecutor(t, db, seedRetentionTask(t, db), testCase.executorType)
			createdAt := time.Now().UTC().Add(-72 * time.Hour)
			var producer model.TaskRun
			if testCase.executorType == "rclone" {
				producer = seedRcloneGeneration(t, db, producerTask, testCase.runStatus, testCase.generationState, "", createdAt)
			} else {
				producer = seedRetentionGeneration(t, db, producerTask, createdAt, testCase.runStatus, testCase.generationState)
			}
			if testCase.newerGeneration {
				newerAt := createdAt.Add(time.Minute)
				if testCase.executorType == "rclone" {
					seedRcloneGeneration(t, db, producerTask, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified, "", newerAt)
				} else {
					seedRetentionGeneration(t, db, producerTask, newerAt, model.TaskRunStatusSuccess, model.TaskRunGenerationStateVerified)
				}
			}
			point := seedRetentionRecoveryPoint(t, db, producer, testCase.semantics, testCase.state, testCase.mutatePoint)

			controlTask := seedRetentionTask(t, db)
			control := seedExpiredHistoryRun(t, db, controlTask, createdAt.Add(2*time.Minute))
			var protectedLog, controlLog model.TaskLog
			var protectedAlert, controlAlert model.Alert
			if testCase.withDependents {
				protectedLog, protectedAlert = seedRetentionLogAndAlert(t, db, producerTask, producer, "protected")
				controlLog, controlAlert = seedRetentionLogAndAlert(t, db, controlTask, control, "control")
			}

			cutoff := time.Now().UTC().Add(-24 * time.Hour)
			if testCase.name == "committed-retention-future" {
				if point.RetentionUntil == nil || !point.RetentionUntil.After(cutoff) {
					t.Fatalf("retention until %v is not after cleanup cutoff %v", point.RetentionUntil, cutoff)
				}
			}
			deleted, err := retentionManager(db).cleanupExpiredTaskRunBatch(cutoff)
			if err != nil {
				t.Fatalf("cleanup %s: %v", testCase.name, err)
			}
			if deleted != 1 {
				t.Fatalf("cleanup %s deleted=%d, want one unreferenced control run", testCase.name, deleted)
			}
			if got := retentionTaskRunCount(t, db, control.ID); got != 0 {
				t.Fatalf("control run %d survived cleanup, count=%d", control.ID, got)
			}
			if got := retentionTaskRunCount(t, db, producer.ID); got != 1 {
				t.Fatalf("producer run %d was deleted, count=%d", producer.ID, got)
			}
			assertRetentionRecoveryPointProducer(t, db, point.ID, producer.ID)

			if !testCase.withDependents {
				return
			}
			if err := db.First(&model.TaskLog{}, protectedLog.ID).Error; err != nil {
				t.Fatalf("protected log was deleted: %v", err)
			}
			var storedProtectedLog model.TaskLog
			if err := db.First(&storedProtectedLog, protectedLog.ID).Error; err != nil {
				t.Fatalf("load protected log: %v", err)
			}
			if storedProtectedLog.TaskRunID == nil || *storedProtectedLog.TaskRunID != producer.ID {
				t.Fatalf("protected log task_run_id=%v, want %d", storedProtectedLog.TaskRunID, producer.ID)
			}
			if err := db.First(&model.Alert{}, protectedAlert.ID).Error; err != nil {
				t.Fatalf("protected alert was deleted: %v", err)
			}
			var storedProtectedAlert model.Alert
			if err := db.First(&storedProtectedAlert, protectedAlert.ID).Error; err != nil {
				t.Fatalf("load protected alert: %v", err)
			}
			if storedProtectedAlert.TaskRunID == nil || *storedProtectedAlert.TaskRunID != producer.ID {
				t.Fatalf("protected alert task_run_id=%v, want %d", storedProtectedAlert.TaskRunID, producer.ID)
			}
			var deletedLogs int64
			if err := db.Model(&model.TaskLog{}).Where("id = ?", controlLog.ID).Count(&deletedLogs).Error; err != nil {
				t.Fatalf("count control log: %v", err)
			}
			if deletedLogs != 0 {
				t.Fatalf("control log survived cleanup")
			}
			var updatedControlAlert model.Alert
			if err := db.First(&updatedControlAlert, controlAlert.ID).Error; err != nil {
				t.Fatalf("load control alert after cleanup: %v", err)
			}
			if updatedControlAlert.TaskRunID != nil {
				t.Fatalf("control alert task_run_id=%v, want nil", updatedControlAlert.TaskRunID)
			}
		})
	}
	runTaskRunRetentionRecoveryPointReverseControls(t, db)
}

func TestTaskRunRetentionRecoveryPointBatchProgress(t *testing.T) {
	runTaskRunRetentionRecoveryPointBatchProgress(t, openManagerTestDB(t))
}

func TestTaskRunRetentionRecoveryPointBatchProgressPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionRecoveryPointBatchProgress(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionRecoveryPointBatchProgress(t *testing.T, db *gorm.DB) {
	t.Helper()
	ensureRetentionAssetEncryptionKey(t)
	producerTask := seedRetentionTask(t, db)
	createdAt := time.Now().UTC().Add(-72 * time.Hour)
	protected := make([]model.TaskRun, 0, defaultSampleCleanupBatchSize+1)
	for index := 0; index <= defaultSampleCleanupBatchSize; index++ {
		run := seedExpiredHistoryRun(t, db, producerTask, createdAt.Add(time.Duration(index)*time.Second))
		seedRetentionRecoveryPoint(t, db, run, backupasset.PointNativeSnapshot, backupasset.RecoveryPointCommitted, nil)
		protected = append(protected, run)
	}
	controlTask := seedRetentionTask(t, db)
	control := seedExpiredHistoryRun(t, db, controlTask, createdAt.Add((defaultSampleCleanupBatchSize+2)*time.Second))
	if control.ID <= protected[len(protected)-1].ID {
		t.Fatalf("control run id=%d is not later than protected batch tail id=%d", control.ID, protected[len(protected)-1].ID)
	}

	retentionManager(db).cleanupExpiredTaskRuns()
	if got := retentionTaskRunCount(t, db, control.ID); got != 0 {
		t.Fatalf("higher-ID unreferenced control run survived batch progress cleanup, count=%d", got)
	}
	for _, run := range protected {
		if got := retentionTaskRunCount(t, db, run.ID); got != 1 {
			t.Fatalf("protected run %d was deleted during batch progress cleanup, count=%d", run.ID, got)
		}
		var point model.RecoveryPoint
		if err := db.Where("producing_task_run_id = ?", run.ID).First(&point).Error; err != nil {
			t.Fatalf("recovery point for protected run %d was deleted: %v", run.ID, err)
		}
		if point.ProducingTaskRunID == nil || *point.ProducingTaskRunID != run.ID {
			t.Fatalf("protected point %s producer=%v, want %d", point.ID, point.ProducingTaskRunID, run.ID)
		}
	}
}

func TestTaskRunRetentionRecoveryPointLockedRecheck(t *testing.T) {
	runTaskRunRetentionRecoveryPointLockedRecheck(t, openManagerTestDB(t))
}

func TestTaskRunRetentionRecoveryPointLockedRecheckPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionRecoveryPointLockedRecheck(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionRecoveryPointLockedRecheck(t *testing.T, db *gorm.DB) {
	t.Helper()
	ensureRetentionAssetEncryptionKey(t)
	taskEntity := seedRetentionTask(t, db)
	createdAt := time.Now().UTC().Add(-72 * time.Hour)
	target := seedExpiredHistoryRun(t, db, taskEntity, createdAt)
	control := seedExpiredHistoryRun(t, db, taskEntity, createdAt.Add(time.Minute))

	callbackName := fmt.Sprintf("test:retention-recovery-point-after-candidate-%d", target.ID)
	var selectedInitialCandidate bool
	var injected bool
	var injectOnce sync.Once
	candidateSelectionQueries := 0
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx == nil || tx.Statement == nil || tx.Statement.Schema == nil ||
			tx.Statement.Schema.Table != "task_runs" {
			return
		}
		if _, hasLimit := tx.Statement.Clauses["LIMIT"]; !hasLimit {
			return
		}
		candidateSelectionQueries++
		if candidateSelectionQueries != 1 {
			return
		}
		candidateIDs, ok := tx.Statement.Dest.(*[]uint)
		if !ok || candidateIDs == nil {
			return
		}
		targetSelected := false
		for _, candidateID := range *candidateIDs {
			if candidateID == target.ID {
				targetSelected = true
				break
			}
		}
		if !targetSelected {
			return
		}
		injectOnce.Do(func() {
			selectedInitialCandidate = true
			producerRunID := target.ID
			// NewDB resets GORM's statement while retaining the callback's
			// transaction ConnPool; the point write must be in this cleaner
			// transaction rather than a second SQLite connection.
			point := seedRetentionRecoveryPointReference(
				t, tx.Session(&gorm.Session{NewDB: true}),
				fmt.Sprintf("%032x", uint64(target.ID)), target.TaskID, target.NodeIDSnapshot,
				&producerRunID, backupasset.PointNativeSnapshot, backupasset.RecoveryPointCommitted, nil,
			)
			_ = point
			injected = true
		})
	}); err != nil {
		t.Fatalf("register locked recheck injection: %v", err)
	}
	removeCallback := func() {
		_ = db.Callback().Query().Remove(callbackName)
	}
	t.Cleanup(removeCallback)

	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	deleted, cleanupErr := retentionManager(db).cleanupExpiredTaskRunBatch(cutoff)
	removeCallback()
	if cleanupErr != nil {
		t.Fatalf("locked recheck cleanup: %v", cleanupErr)
	}
	if !selectedInitialCandidate {
		t.Fatal("locked recheck callback did not prove target was in the initial candidate set")
	}
	if !injected {
		t.Fatal("locked recheck callback did not insert a recovery point")
	}
	if deleted != 1 {
		t.Fatalf("locked recheck deleted=%d, want control only", deleted)
	}
	if got := retentionTaskRunCount(t, db, target.ID); got != 1 {
		t.Fatalf("target run %d was deleted after same-transaction point insertion, count=%d", target.ID, got)
	}
	if got := retentionTaskRunCount(t, db, control.ID); got != 0 {
		t.Fatalf("control run %d survived locked recheck cleanup, count=%d", control.ID, got)
	}
	assertRetentionRecoveryPointProducer(t, db, fmt.Sprintf("%032x", uint64(target.ID)), target.ID)
}

func runTaskRunRetentionRecoveryPointReverseControls(t *testing.T, db *gorm.DB) {
	t.Helper()
	t.Run("table-exists-without-point", func(t *testing.T) {
		taskEntity := seedRetentionTask(t, db)
		run := seedExpiredHistoryRun(t, db, taskEntity, time.Now().UTC().Add(-72*time.Hour))
		deleted, err := retentionManager(db).cleanupExpiredTaskRunBatch(time.Now().UTC().Add(-24 * time.Hour))
		if err != nil {
			t.Fatalf("cleanup without recovery point: %v", err)
		}
		if deleted != 1 || retentionTaskRunCount(t, db, run.ID) != 0 {
			t.Fatalf("unreferenced run count=%d deleted=%d, want deleted", retentionTaskRunCount(t, db, run.ID), deleted)
		}
	})
	t.Run("point-with-null-producer", func(t *testing.T) {
		taskEntity := seedRetentionTask(t, db)
		run := seedExpiredHistoryRun(t, db, taskEntity, time.Now().UTC().Add(-72*time.Hour))
		point := seedRetentionRecoveryPointReference(
			t, db, fmt.Sprintf("%032x", uint64(run.ID)+0x1000), taskEntity.ID, taskEntity.NodeID,
			nil, backupasset.PointNativeSnapshot, backupasset.RecoveryPointCommitted, nil,
		)
		deleted, err := retentionManager(db).cleanupExpiredTaskRunBatch(time.Now().UTC().Add(-24 * time.Hour))
		if err != nil {
			t.Fatalf("cleanup with NULL producer recovery point: %v", err)
		}
		if deleted != 1 || retentionTaskRunCount(t, db, run.ID) != 0 {
			t.Fatalf("NULL-producer control run count=%d deleted=%d, want deleted", retentionTaskRunCount(t, db, run.ID), deleted)
		}
		var storedPoint model.RecoveryPoint
		if err := db.First(&storedPoint, point.ID).Error; err != nil {
			t.Fatalf("NULL-producer recovery point was deleted: %v", err)
		}
		if storedPoint.ProducingTaskRunID != nil {
			t.Fatalf("NULL-producer recovery point run reference=%v, want nil", storedPoint.ProducingTaskRunID)
		}
	})
	t.Run("retired-mutable-point-with-null-producer", func(t *testing.T) {
		taskEntity := seedRetentionTask(t, db)
		run := seedExpiredHistoryRun(t, db, taskEntity, time.Now().UTC().Add(-72*time.Hour))
		point := seedRetentionRecoveryPointReference(
			t, db, fmt.Sprintf("%032x", uint64(run.ID)+0x2000), taskEntity.ID, taskEntity.NodeID,
			nil, backupasset.PointMutableHead, backupasset.RecoveryPointRetired, nil,
		)
		deleted, err := retentionManager(db).cleanupExpiredTaskRunBatch(time.Now().UTC().Add(-24 * time.Hour))
		if err != nil {
			t.Fatalf("cleanup with retired mutable NULL-producer recovery point: %v", err)
		}
		if deleted != 1 || retentionTaskRunCount(t, db, run.ID) != 0 {
			t.Fatalf("retired mutable NULL-producer control run count=%d deleted=%d, want deleted", retentionTaskRunCount(t, db, run.ID), deleted)
		}
		var storedPoint model.RecoveryPoint
		if err := db.First(&storedPoint, point.ID).Error; err != nil {
			t.Fatalf("retired mutable NULL-producer recovery point was deleted: %v", err)
		}
		if storedPoint.ProducingTaskRunID != nil {
			t.Fatalf("retired mutable NULL-producer recovery point run reference=%v, want nil", storedPoint.ProducingTaskRunID)
		}
		if storedPoint.Semantics != string(backupasset.PointMutableHead) ||
			storedPoint.State != string(backupasset.RecoveryPointRetired) ||
			storedPoint.LineageJSON != fmt.Sprintf(`{"producing_task_id":%d}`, taskEntity.ID) ||
			storedPoint.RetiredAt == nil ||
			storedPoint.RetirementReason == nil ||
			*storedPoint.RetirementReason != string(backupasset.RetirementWithdrawn) ||
			storedPoint.EncryptedProviderLocator != "" ||
			storedPoint.EncryptedRollbackLocator != "retention-rollback-locator" {
			t.Fatalf("retired mutable NULL-producer recovery point metadata mismatch: %+v", storedPoint)
		}
	})
	t.Run("point-references-another-run", func(t *testing.T) {
		producerTask := seedRetentionTask(t, db)
		producer := seedExpiredHistoryRun(t, db, producerTask, time.Now().UTC().Add(-72*time.Hour))
		seedRetentionRecoveryPoint(t, db, producer, backupasset.PointNativeSnapshot, backupasset.RecoveryPointCommitted, nil)
		controlTask := seedRetentionTask(t, db)
		control := seedExpiredHistoryRun(t, db, controlTask, time.Now().UTC().Add(-72*time.Hour))
		deleted, err := retentionManager(db).cleanupExpiredTaskRunBatch(time.Now().UTC().Add(-24 * time.Hour))
		if err != nil {
			t.Fatalf("cleanup with point referencing another run: %v", err)
		}
		if deleted != 1 || retentionTaskRunCount(t, db, control.ID) != 0 {
			t.Fatalf("other-run control count=%d deleted=%d, want deleted", retentionTaskRunCount(t, db, control.ID), deleted)
		}
		if retentionTaskRunCount(t, db, producer.ID) != 1 {
			t.Fatalf("referenced other producer run %d was deleted", producer.ID)
		}
		assertRetentionRecoveryPointProducer(t, db, fmt.Sprintf("%032x", uint64(producer.ID)), producer.ID)
	})
}

func installTaskRunCreateGate(t *testing.T, db *gorm.DB, taskID uint, triggerType string) (<-chan struct{}, func(), func()) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	callbackName := fmt.Sprintf("test:retention-reserve-create-gate-%d-%s", taskID, triggerType)
	if err := db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "task_runs" {
			return
		}
		run, ok := tx.Statement.Dest.(*model.TaskRun)
		if !ok || run.TaskID != taskID || !strings.EqualFold(run.TriggerType, triggerType) {
			return
		}
		enteredOnce.Do(func() {
			close(entered)
			<-release
		})
	}); err != nil {
		t.Fatalf("register reserve create gate: %v", err)
	}
	var removeOnce sync.Once
	remove := func() {
		removeOnce.Do(func() {
			_ = db.Callback().Create().Remove(callbackName)
		})
	}
	unblock := func() {
		releaseOnce.Do(func() { close(release) })
	}
	t.Cleanup(func() {
		unblock()
		remove()
	})
	return entered, unblock, remove
}

func installTaskRowUpdateGate(t *testing.T, db *gorm.DB) (<-chan struct{}, func(), func()) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	callbackName := fmt.Sprintf("test:retention-task-lock-gate-%d", time.Now().UnixNano())
	if err := db.Callback().Update().After("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "tasks" {
			return
		}
		enteredOnce.Do(func() {
			close(entered)
			<-release
		})
	}); err != nil {
		t.Fatalf("register task lock gate: %v", err)
	}
	var removeOnce sync.Once
	remove := func() {
		removeOnce.Do(func() {
			_ = db.Callback().Update().Remove(callbackName)
		})
	}
	unblock := func() {
		releaseOnce.Do(func() { close(release) })
	}
	t.Cleanup(func() {
		unblock()
		remove()
	})
	return entered, unblock, remove
}

func seedRetentionTask(t *testing.T, db *gorm.DB) model.Task {
	t.Helper()
	node := model.Node{
		Name:      fmt.Sprintf("retention-node-%d", time.Now().UnixNano()),
		Host:      "127.0.0.1",
		Port:      22,
		Username:  "root",
		AuthType:  "key",
		BackupDir: fmt.Sprintf("/tmp/retention-backup-%d", time.Now().UnixNano()),
	}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("create retention node: %v", err)
	}
	taskTarget := fmt.Sprintf("%s/retention-target", t.TempDir())
	taskEntity := model.Task{
		Name:         fmt.Sprintf("retention-task-%d", time.Now().UnixNano()),
		NodeID:       node.ID,
		ExecutorType: "rsync",
		Status:       string(StatusPending),
		RsyncSource:  "/tmp/retention-source/",
		RsyncTarget:  taskTarget,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("create retention task: %v", err)
	}
	return taskEntity
}

func openTaskRetentionPostgresDB(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	db := openTaskTerminalPostgresDB(t, dsn)
	if err := db.AutoMigrate(&model.RestoreDrillEvidence{}, &model.TaskLog{}, &model.Alert{}, &model.Integration{}, &model.TaskTrafficSample{}, &model.SystemSetting{}); err != nil {
		t.Fatalf("migrate isolated PostgreSQL retention/settings tables: %v", err)
	}
	createRetentionSourceTables(t, db)
	return db
}
