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

	"xirang/backend/internal/model"
	"xirang/backend/internal/task/executor"

	"gorm.io/gorm"
)

func forceSampleCleanup(writer *SampleWriter) {
	writer.sampleCleanupMu.Lock()
	writer.lastSampleCleanupAt = time.Now().UTC().Add(-defaultSampleCleanupInterval - time.Second)
	writer.sampleCleanupMu.Unlock()
}

func seedRetentionSample(t *testing.T, db *gorm.DB, taskEntity model.Task, sampledAt time.Time) model.TaskTrafficSample {
	t.Helper()
	sample := model.TaskTrafficSample{
		TaskID:         taskEntity.ID,
		NodeID:         taskEntity.NodeID,
		RunStartedAt:   sampledAt.Add(-time.Minute),
		SampledAt:      sampledAt,
		ThroughputMbps: 1,
	}
	if err := db.Create(&sample).Error; err != nil {
		t.Fatalf("create retention sample: %v", err)
	}
	return sample
}

func retentionSampleCount(t *testing.T, db *gorm.DB, sampleID uint) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.TaskTrafficSample{}).Where("id = ?", sampleID).Count(&count).Error; err != nil {
		t.Fatalf("count retention sample %d: %v", sampleID, err)
	}
	return count
}

func TestSampleWriterRetentionUsesLiveSettings(t *testing.T) {
	runSampleWriterRetentionUsesLiveSettings(t, openManagerTestDB(t))
}

func TestSampleWriterRetentionUsesLiveSettingsPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runSampleWriterRetentionUsesLiveSettings(t, openTaskRetentionPostgresDB(t, dsn))
}

func runSampleWriterRetentionUsesLiveSettings(t *testing.T, db *gorm.DB) {
	t.Helper()
	t.Setenv("TASK_TRAFFIC_RETENTION_DAYS", "")
	settingsSvc := openRetentionSettingsService(t, db)
	if err := settingsSvc.Update("retention.task_traffic_days", "30"); err != nil {
		t.Fatalf("set traffic retention override: %v", err)
	}
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, settingsSvc, nil, 0, 90)
	shutdownManagerOnCleanup(t, manager)
	stopRetentionWorkers(t, manager)

	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-10 * 24 * time.Hour)
	sample := seedRetentionSample(t, db, taskEntity, old)
	manager.sampleWriter.cleanupExpired()
	if got := retentionSampleCount(t, db, sample.ID); got != 1 {
		t.Fatalf("DB retention=30 deleted 10-day sample, count=%d", got)
	}

	if err := settingsSvc.Update("retention.task_traffic_days", "8"); err != nil {
		t.Fatalf("shrink traffic retention override: %v", err)
	}
	forceSampleCleanup(manager.sampleWriter)
	manager.sampleWriter.cleanupExpired()
	if got := retentionSampleCount(t, db, sample.ID); got != 0 {
		t.Fatalf("DB retention=8 kept 10-day sample, count=%d", got)
	}

	expanded := seedRetentionSample(t, db, taskEntity, old)
	if err := settingsSvc.Update("retention.task_traffic_days", "30"); err != nil {
		t.Fatalf("expand traffic retention override: %v", err)
	}
	forceSampleCleanup(manager.sampleWriter)
	manager.sampleWriter.cleanupExpired()
	if got := retentionSampleCount(t, db, expanded.ID); got != 1 {
		t.Fatalf("expanded DB retention=30 deleted new 10-day sample, count=%d", got)
	}

	if err := settingsSvc.Delete("retention.task_traffic_days"); err != nil {
		t.Fatalf("delete traffic retention override: %v", err)
	}
	defaultSample := seedRetentionSample(t, db, taskEntity, old)
	forceSampleCleanup(manager.sampleWriter)
	manager.sampleWriter.cleanupExpired()
	if got := retentionSampleCount(t, db, defaultSample.ID); got != 0 {
		t.Fatalf("registered default retention=8 kept 10-day sample, count=%d", got)
	}

	t.Setenv("TASK_TRAFFIC_RETENTION_DAYS", "0")
	envDisabled := seedRetentionSample(t, db, taskEntity, old)
	forceSampleCleanup(manager.sampleWriter)
	manager.sampleWriter.cleanupExpired()
	if got := retentionSampleCount(t, db, envDisabled.ID); got != 1 {
		t.Fatalf("deleted DB override with env retention=0, count=%d", got)
	}
}

func TestSampleWriterRetentionFixesCutoffPerRound(t *testing.T) {
	runSampleWriterRetentionFixesCutoffPerRound(t, openManagerTestDB(t))
}

func TestSampleWriterRetentionFixesCutoffPerRoundPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runSampleWriterRetentionFixesCutoffPerRound(t, openTaskRetentionPostgresDB(t, dsn))
}

func runSampleWriterRetentionFixesCutoffPerRound(t *testing.T, db *gorm.DB) {
	t.Helper()
	settingsSvc := openRetentionSettingsService(t, db)
	if err := settingsSvc.Update("retention.task_traffic_days", "30"); err != nil {
		t.Fatalf("set initial traffic retention: %v", err)
	}
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, settingsSvc, nil, 0, 90)
	shutdownManagerOnCleanup(t, manager)
	stopRetentionWorkers(t, manager)
	taskEntity := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-10 * 24 * time.Hour)
	sample := seedRetentionSample(t, db, taskEntity, old)

	updateErr := installRetentionSettingUpdateAfterRead(t, db, settingsSvc, "retention.task_traffic_days", "8")
	forceSampleCleanup(manager.sampleWriter)
	manager.sampleWriter.cleanupExpired()
	if err := updateErr(); err != nil {
		t.Fatalf("update traffic retention during cleanup round: %v", err)
	}
	if got := retentionSampleCount(t, db, sample.ID); got != 1 {
		t.Fatalf("round read at 30 used later 8-day setting, count=%d", got)
	}

	forceSampleCleanup(manager.sampleWriter)
	manager.sampleWriter.cleanupExpired()
	if got := retentionSampleCount(t, db, sample.ID); got != 0 {
		t.Fatalf("next round did not use updated 8-day setting, count=%d", got)
	}

	if err := settingsSvc.Update("retention.task_traffic_days", "8"); err != nil {
		t.Fatalf("set reverse traffic retention: %v", err)
	}
	reverse := seedRetentionSample(t, db, taskEntity, old)
	updateErr = installRetentionSettingUpdateAfterRead(t, db, settingsSvc, "retention.task_traffic_days", "30")
	forceSampleCleanup(manager.sampleWriter)
	manager.sampleWriter.cleanupExpired()
	if err := updateErr(); err != nil {
		t.Fatalf("expand traffic retention during cleanup round: %v", err)
	}
	if got := retentionSampleCount(t, db, reverse.ID); got != 0 {
		t.Fatalf("round read at 8 used later 30-day setting, count=%d", got)
	}

	expanded := seedRetentionSample(t, db, taskEntity, old)
	forceSampleCleanup(manager.sampleWriter)
	manager.sampleWriter.cleanupExpired()
	if got := retentionSampleCount(t, db, expanded.ID); got != 1 {
		t.Fatalf("next round did not use expanded 30-day setting, count=%d", got)
	}
}

func TestSampleWriterRetentionSkipsSettingsReadFailure(t *testing.T) {
	runSampleWriterRetentionSkipsSettingsReadFailure(t, openManagerTestDB(t))
}

func TestSampleWriterRetentionSkipsSettingsReadFailurePostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runSampleWriterRetentionSkipsSettingsReadFailure(t, openTaskRetentionPostgresDB(t, dsn))
}

func runSampleWriterRetentionSkipsSettingsReadFailure(t *testing.T, db *gorm.DB) {
	t.Helper()
	t.Setenv("TASK_TRAFFIC_RETENTION_DAYS", "1")
	settingsSvc := openRetentionSettingsService(t, db)
	if err := settingsSvc.Update("retention.task_traffic_days", "30"); err != nil {
		t.Fatalf("set traffic retention for read failure: %v", err)
	}
	taskEntity := seedRetentionTask(t, db)
	sample := seedRetentionSample(t, db, taskEntity, time.Now().UTC().Add(-10*24*time.Hour))
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, settingsSvc, nil, 1, 90)
	shutdownManagerOnCleanup(t, manager)
	stopRetentionWorkers(t, manager)

	callbackName := fmt.Sprintf("test:sample-settings-read-failure:%s:%d", t.Name(), time.Now().UnixNano())
	injected := errors.New("FAKE_SETTINGS_QUERY_FAILURE_FOR_TEST_ONLY")
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "system_settings" {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("register settings read failure: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

	manager.sampleWriter.cleanupExpired()
	if got := retentionSampleCount(t, db, sample.ID); got != 1 {
		t.Fatalf("settings read failure fell back to env retention=1, count=%d", got)
	}
	if !manager.sampleWriter.lastSampleCleanupAt.IsZero() {
		t.Fatal("settings read failure advanced cleanup throttle timestamp")
	}
}

func TestSampleWriterRetentionSkipsInvalidSettingsValues(t *testing.T) {
	runSampleWriterRetentionSkipsInvalidSettingsValues(t, openManagerTestDB(t))
}

func TestSampleWriterRetentionSkipsInvalidSettingsValuesPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runSampleWriterRetentionSkipsInvalidSettingsValues(t, openTaskRetentionPostgresDB(t, dsn))
}

func runSampleWriterRetentionSkipsInvalidSettingsValues(t *testing.T, db *gorm.DB) {
	t.Helper()
	t.Setenv("TASK_TRAFFIC_RETENTION_DAYS", "1")
	settingsSvc := openRetentionSettingsService(t, db)
	taskEntity := seedRetentionTask(t, db)
	invalidValues := []string{"0", "-1", "abc", "366", "9223372036854775808"}
	for _, value := range invalidValues {
		t.Run("value_"+strings.NewReplacer("-", "negative_", " ", "_").Replace(value), func(t *testing.T) {
			if err := settingsSvc.Update("retention.task_traffic_days", "30"); err != nil {
				t.Fatalf("seed traffic retention setting: %v", err)
			}
			if err := db.Model(&model.SystemSetting{}).
				Where("key = ?", "retention.task_traffic_days").
				Update("value", value).Error; err != nil {
				t.Fatalf("corrupt traffic retention setting with %q: %v", value, err)
			}
			sample := seedRetentionSample(t, db, taskEntity, time.Now().UTC().Add(-10*24*time.Hour))
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, settingsSvc, nil, 1, 90)
			shutdownManagerOnCleanup(t, manager)
			stopRetentionWorkers(t, manager)
			manager.sampleWriter.cleanupExpired()
			if got := retentionSampleCount(t, db, sample.ID); got != 1 {
				t.Fatalf("invalid DB retention=%q deleted sample, count=%d", value, got)
			}
		})
	}
}

func TestSampleWriterFlushPersistsQueuedSamplesSynchronously(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedRetentionTask(t, db)
	writer := NewSampleWriter(db, 30, nil)
	writer.flushInterval = time.Hour // ensure ticker does not fire during test
	writer.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = writer.Stop(ctx)
	})

	startedAt := time.Now().UTC().Add(-2 * time.Second)
	sampledAt := time.Now().UTC()
	writer.Write(taskEntity.ID, taskEntity.NodeID, startedAt, executor.ProgressSample{
		ObservedAt:     sampledAt,
		ThroughputMbps: 42.5,
		Percent:        50,
	})

	flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := writer.Flush(flushCtx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	var count int64
	var avg float64
	if err := db.Model(&model.TaskTrafficSample{}).Where("task_id = ?", taskEntity.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskTrafficSample{}).Where("task_id = ?", taskEntity.ID).Select("COALESCE(AVG(throughput_mbps), 0)").Scan(&avg).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 || avg != 42.5 {
		t.Fatalf("after Flush count=%d avg=%v, want 1 and 42.5", count, avg)
	}
}

func TestSampleWriterFlushPropagatesPersistenceErrorAndComputeAvgHandlesErrors(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedRetentionTask(t, db)
	writer := NewSampleWriter(db, 30, nil)
	writer.flushInterval = time.Hour
	writer.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = writer.Stop(ctx)
	})

	if err := db.Exec("DROP TABLE task_traffic_samples").Error; err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now().UTC().Add(-2 * time.Second)
	sampledAt := time.Now().UTC()
	writer.Write(taskEntity.ID, taskEntity.NodeID, startedAt, executor.ProgressSample{
		ObservedAt:     sampledAt,
		ThroughputMbps: 12.5,
		Percent:        25,
	})

	flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := writer.Flush(flushCtx); err == nil {
		t.Fatal("expected Flush to return persistence error when task_traffic_samples write fails")
	}

	m := &Manager{db: db, sampleWriter: writer}
	if avg := m.computeRunAverageThroughput(flushCtx, taskEntity.ID, startedAt, sampledAt); avg != 0 {
		t.Fatalf("computeRunAverageThroughput on error = %v, want 0", avg)
	}
	mNoWriter := &Manager{db: db}
	if avg := mNoWriter.computeRunAverageThroughput(flushCtx, taskEntity.ID, startedAt, sampledAt); avg != 0 {
		t.Fatalf("computeRunAverageThroughput on scan error = %v, want 0", avg)
	}
}

func TestSampleWriterTracksBackgroundBatchFailureAcrossFlushRun(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedRetentionTask(t, db)
	writer := NewSampleWriter(db, 30, nil)
	writer.batchSize = 1
	writer.flushInterval = 10 * time.Millisecond
	if err := db.Exec("DROP TABLE task_traffic_samples").Error; err != nil {
		t.Fatal(err)
	}
	attempted := make(chan struct{})
	var once sync.Once
	if err := db.Callback().Create().After("gorm:create").Register("test:sample-background-failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "task_traffic_samples" {
			once.Do(func() { close(attempted) })
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Create().Remove("test:sample-background-failure") })
	writer.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = writer.Stop(ctx)
	})

	runStartedAt := time.Now().UTC().Add(-5 * time.Second)
	writer.Write(taskEntity.ID, taskEntity.NodeID, runStartedAt, executor.ProgressSample{
		ObservedAt:     time.Now().UTC(),
		ThroughputMbps: 33.3,
		Percent:        40,
	})

	// Flush requests cannot be handled until the worker completes the failed
	// batch and records its fallback errors.
	select {
	case <-attempted:
	case <-time.After(3 * time.Second):
		t.Fatal("background batch was not attempted")
	}

	flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := writer.FlushRun(flushCtx, taskEntity.ID, runStartedAt); err == nil {
		t.Fatal("expected FlushRun to return prior background batch persistence error")
	}
}

func TestSampleWriterBoundedActiveRunOwnershipAndStopSafety(t *testing.T) {
	var nilWriter *SampleWriter
	nilWriter.BeginRun(1, time.Now())
	nilWriter.RetireRun(1, time.Now())
	if err := nilWriter.Stop(context.Background()); err != nil {
		t.Fatalf("nil Stop error=%v", err)
	}

	db := openManagerTestDB(t)
	taskEntity := seedRetentionTask(t, db)
	writer := NewSampleWriter(db, 30, nil)
	writer.batchSize = 1
	writer.flushInterval = time.Hour
	writer.Start(context.Background())

	if err := db.Exec("DROP TABLE task_traffic_samples").Error; err != nil {
		t.Fatal(err)
	}

	activeRunStarted := time.Now().UTC().Truncate(time.Second)
	writer.BeginRun(taskEntity.ID, activeRunStarted)
	writer.Write(taskEntity.ID, taskEntity.NodeID, activeRunStarted, executor.ProgressSample{
		ObservedAt:     activeRunStarted.Add(time.Second),
		ThroughputMbps: 22.2,
		Percent:        20,
	})
	flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := writer.Flush(flushCtx); err == nil {
		t.Fatal("expected initial Flush to report persistence error")
	}

	// Inject >1,100 unowned failed runs; active owned run error must stay intact and unowned ledger must stay bounded.
	for i := 1; i <= 1105; i++ {
		writer.recordPersistFailure(uint(1000+i), activeRunStarted.Add(time.Duration(i)*time.Second), errors.New("unowned write err"))
	}
	writer.persistErrMu.Lock()
	unownedCount := len(writer.unownedFailures)
	_, stillActive := writer.activeRuns[sampleRunKey{taskID: taskEntity.ID, runStartedAtUnix: activeRunStarted.UTC().UnixNano()}]
	writer.persistErrMu.Unlock()
	if unownedCount > maxUnownedSampleFailures {
		t.Fatalf("unownedFailures grew to %d > cap %d", unownedCount, maxUnownedSampleFailures)
	}
	if !stillActive {
		t.Fatal("active owned run was evicted by unowned failures")
	}

	// Flush(ctx) must NOT clear the active owned run's error before FlushRun runs.
	if err := writer.Flush(flushCtx); err == nil {
		t.Fatal("expected Flush to report lastPersistErr")
	}
	if err := writer.FlushRun(flushCtx, taskEntity.ID, activeRunStarted); err == nil {
		t.Fatal("expected active run FlushRun to still report its error after Flush")
	}
	writer.RetireRun(taskEntity.ID, activeRunStarted)

	if err := writer.Stop(flushCtx); err != nil {
		t.Fatalf("Stop error=%v", err)
	}
	writer.persistErrMu.Lock()
	defer writer.persistErrMu.Unlock()
	if len(writer.activeRuns) != 0 || len(writer.unownedFailures) != 0 || writer.lastPersistErr != nil {
		t.Fatalf("expected Stop to clear all failure state, active=%d unowned=%d last=%v",
			len(writer.activeRuns), len(writer.unownedFailures), writer.lastPersistErr)
	}
}

func TestSampleWriterFlushCancellationReleasesWorker(t *testing.T) {
	db := openConcurrentManagerTestDB(t)
	taskEntity := seedRetentionTask(t, db)
	writer := NewSampleWriter(db, 30, nil)
	writer.batchSize = 32
	writer.flushInterval = time.Hour
	entered := make(chan struct{})
	var once sync.Once
	if err := db.Callback().Create().Before("gorm:create").Register("test:bounded-flush-worker", func(tx *gorm.DB) {
		if tx.Statement.Table != "task_traffic_samples" {
			return
		}
		once.Do(func() {
			if _, ok := tx.Statement.Context.Deadline(); !ok {
				_ = tx.AddError(errors.New("worker insert has no deadline"))
				close(entered)
				return
			}
			close(entered)
			<-tx.Statement.Context.Done()
			_ = tx.AddError(tx.Statement.Context.Err())
		})
	}); err != nil {
		t.Fatal(err)
	}
	writer.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = writer.Stop(ctx)
	})
	started := time.Now().UTC().Add(-time.Minute)
	writer.BeginRun(taskEntity.ID, started)
	writer.Write(taskEntity.ID, taskEntity.NodeID, started, executor.ProgressSample{ThroughputMbps: 1})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- writer.FlushRun(ctx, taskEntity.ID, started) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("worker insert did not start")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("flush error=%v, want canceled", err)
	}
	secondCtx, secondCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer secondCancel()
	if err := writer.FlushRun(secondCtx, taskEntity.ID, started); !errors.Is(err, context.Canceled) {
		t.Fatalf("run failure ledger error=%v, want canceled", err)
	}
	if err := writer.Flush(secondCtx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("later flush did not complete: %v", err)
	}
}

func TestSampleWriterFlushRunPartitionsBatchFailures(t *testing.T) {
	db := openManagerTestDB(t)
	first := seedRetentionTask(t, db)
	second := seedTaskForManagerTest(t, db)
	writer := NewSampleWriter(db, 30, nil)
	writer.flushInterval = time.Hour
	injected := errors.New("sample insert failure")
	if err := db.Callback().Create().Before("gorm:create").Register("test:partition-sample-failure", func(tx *gorm.DB) {
		switch records := tx.Statement.Dest.(type) {
		case *[]model.TaskTrafficSample:
			for _, record := range *records {
				if record.TaskID == first.ID {
					_ = tx.AddError(injected)
					return
				}
			}
		case []model.TaskTrafficSample:
			for _, record := range records {
				if record.TaskID == first.ID {
					_ = tx.AddError(injected)
					return
				}
			}
		case *model.TaskTrafficSample:
			if records.TaskID == first.ID {
				_ = tx.AddError(injected)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	writer.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = writer.Stop(ctx)
	})
	started := time.Now().UTC().Add(-time.Minute)
	writer.BeginRun(first.ID, started)
	writer.BeginRun(second.ID, started)
	writer.Write(first.ID, first.NodeID, started, executor.ProgressSample{ThroughputMbps: 1})
	writer.Write(second.ID, second.NodeID, started, executor.ProgressSample{ThroughputMbps: 2})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := writer.FlushRun(ctx, second.ID, started); err != nil {
		t.Fatalf("unrelated run received failure: %v", err)
	}
	if err := writer.FlushRun(ctx, first.ID, started); !errors.Is(err, injected) {
		t.Fatalf("failed run error=%v, want injected error", err)
	}
}

func TestSampleWriterShutdownCancelsRetentionSettingsQuery(t *testing.T) {
	db := openConcurrentManagerTestDB(t)
	settingsSvc := openRetentionSettingsService(t, db)
	writer := NewSampleWriter(db, 30, settingsSvc)
	writer.flushInterval = 10 * time.Millisecond
	entered := make(chan struct{})
	var once sync.Once
	if err := db.Callback().Query().Before("gorm:query").Register("test:bounded-retention-settings", func(tx *gorm.DB) {
		if tx.Statement.Table != "system_settings" {
			return
		}
		once.Do(func() {
			if _, ok := tx.Statement.Context.Deadline(); !ok {
				_ = tx.AddError(errors.New("settings query has no deadline"))
				close(entered)
				return
			}
			close(entered)
			<-tx.Statement.Context.Done()
			_ = tx.AddError(tx.Statement.Context.Err())
		})
	}); err != nil {
		t.Fatal(err)
	}
	writer.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = writer.Stop(ctx)
	})
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("retention settings query did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := writer.Stop(ctx); err != nil {
		t.Fatalf("shutdown did not cancel settings query: %v", err)
	}
}
