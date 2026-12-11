package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/model"
)

func TestProcessingStartupReconcilesExpiredAttemptUnderSettingsGate(t *testing.T) {
	fixture := newRuntimeQuotaFixture(t, "sqlite", "")
	runtime := fixture.runtime[0]
	runtime.metrics = processing.NoopMetrics{}
	var err error
	runtime.reconciler, err = processing.NewReconciler(runtime.coordinator, fixture.grants[0], runtime.now, processing.ReconcilerConfig{BatchSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	fixture.queue(t, 0, 1)
	leased, err := runtime.coordinator.PullAttempt(context.Background(), processing.PullRequest{WorkerID: fixture.worker}, fixture.grants[0])
	if err != nil {
		t.Fatal(err)
	}
	runtime.bundledProcessingFingerprint = strings.Repeat("a", 64)
	fixture.now = leased.Lease.WorkerLeaseExpiresAt.Add(time.Second)
	config := runtime.config
	config.RetryBase, config.RetryMaxDelay = 7*time.Second, 7*time.Second
	// The fixture already owns the coordinator and reconciler; the non-nil
	// protocol marks its control graph initialized for startup reconciliation.
	runtime.workerProtocol = &processing.WorkerProtocolService{}
	if err := runProcessingUnderSettingsGate(runtime, func() error {
		return runtime.startupWithConfig(context.Background(), config, config)
	}); err != nil {
		t.Fatal(err)
	}
	var job model.BackupAssetProcessingJob
	var attempt model.BackupAssetProcessingAttempt
	if err := fixture.db[0].First(&job, "id = ?", leased.Lease.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db[0].First(&attempt, "id = ?", leased.Lease.AttemptID).Error; err != nil {
		t.Fatal(err)
	}
	if job.State != string(processing.ProcessingRetryWait) || job.RetryAt == nil || !job.RetryAt.Equal(fixture.now.Add(7*time.Second)) || attempt.State != "expired" {
		t.Fatalf("startup did not use committed schedule: job=%+v attempt=%+v", job, attempt)
	}
}

func TestProcessingShutdownRetiresAttemptUnderSettingsGate(t *testing.T) {
	fixture := newRuntimeQuotaFixture(t, "sqlite", "")
	runtime := fixture.runtime[0]
	runtime.metrics = processing.NoopMetrics{}
	var err error
	runtime.reconciler, err = processing.NewReconciler(runtime.coordinator, fixture.grants[0], runtime.now, processing.ReconcilerConfig{BatchSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []struct{ key, value string }{
		{"backup_assets.processing_retry_base", "2s"},
		{"backup_assets.processing_retry_max_delay", "2s"},
	} {
		if err := runtime.settings.Update(setting.key, setting.value); err != nil {
			t.Fatal(err)
		}
	}
	fixture.queue(t, 0, 1)
	leased, err := runtime.coordinator.PullAttempt(context.Background(), processing.PullRequest{WorkerID: fixture.worker}, fixture.grants[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := runProcessingUnderSettingsGate(runtime, func() error {
		return runtime.Shutdown(context.Background())
	}); err != nil {
		t.Fatal(err)
	}
	var job model.BackupAssetProcessingJob
	var attempt model.BackupAssetProcessingAttempt
	var lease model.RecoveryPointLease
	var grants []model.BackupAssetProcessingGrant
	for _, query := range []struct {
		dest any
		id   string
	}{{&job, leased.Lease.JobID}, {&attempt, leased.Lease.AttemptID}, {&lease, leased.Lease.RecoveryPointFence.LeaseID}} {
		if err := fixture.db[0].First(query.dest, "id = ?", query.id).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := fixture.db[0].Where("attempt_id = ?", attempt.ID).Find(&grants).Error; err != nil {
		t.Fatal(err)
	}
	if job.State != string(processing.ProcessingRetryWait) || job.RetryAt == nil || !job.RetryAt.Equal(fixture.now.Add(2*time.Second)) ||
		attempt.IsCurrent || attempt.State != "canceled" || lease.Status != string(backupasset.LeaseReleased) || len(grants) != 2 {
		t.Fatalf("shutdown did not retire attempt with committed schedule: job=%+v attempt=%+v lease=%+v grants=%+v", job, attempt, lease, grants)
	}
	for _, grant := range grants {
		if grant.State != string(processing.GrantRevoked) {
			t.Fatalf("shutdown left grant active: %+v", grant)
		}
	}
}

func TestFailedEnablementReconcilesWithCommittedRetrySchedule(t *testing.T) {
	fixture := newRuntimeQuotaFixture(t, "sqlite", "")
	managed := fixture.runtime[0]
	managed.metrics = processing.NoopMetrics{}
	var err error
	managed.reconciler, err = processing.NewReconciler(managed.coordinator, fixture.grants[0], managed.now, processing.ReconcilerConfig{BatchSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	fixture.queue(t, 0, 1)
	leased, err := managed.coordinator.PullAttempt(context.Background(), processing.PullRequest{WorkerID: fixture.worker}, fixture.grants[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := managed.settings.Update("backup_assets.enabled", "false"); err != nil {
		t.Fatal(err)
	}
	committed, err := managed.ProcessingConfig()
	if err != nil {
		t.Fatal(err)
	}
	fixture.now = leased.Lease.WorkerLeaseExpiresAt.Add(time.Second)
	managed.bundledProcessingFingerprint = strings.Repeat("a", 64)
	managed.workerProtocol = &processing.WorkerProtocolService{}
	configs := testFoundationTransitionConfigs(t, false, true)
	configs.Prior.Processing = committed
	configs.Prospective.Processing = configs.Prior.Processing
	configs.Prospective.Processing.Enabled = true
	configs.Prospective.Processing.RetryBase = 7 * time.Second
	configs.Prospective.Processing.RetryMaxDelay = 7 * time.Second
	failure := errors.New("content preparation failed")
	events := []string{}
	runtime := &Runtime{
		processingManager: managed,
		contentManager:    &runtimeContentManagerFake{events: &events, prepareEnableErr: failure},
		transitioner:      &runtimeFeatureTransitionerFake{events: &events}, enablement: readyGAEnablement(),
	}
	persisted := false
	if err := runProcessingUnderSettingsGate(managed, func() error {
		err := runtime.transitionFeatureWithConfigs(context.Background(), configs, func() error { persisted = true; return nil })
		if !errors.Is(err, failure) {
			return fmt.Errorf("expected content failure, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if persisted {
		t.Fatal("failed enablement persisted prospective settings")
	}
	if got := managed.settings.GetEffective("backup_assets.enabled"); got != "false" {
		t.Fatalf("failed enablement changed committed setting: %q", got)
	}
	var job model.BackupAssetProcessingJob
	if err := fixture.db[0].First(&job, "id = ?", leased.Lease.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if job.State != string(processing.ProcessingRetryWait) || job.RetryAt == nil || !job.RetryAt.Equal(fixture.now.Add(configs.Prior.Processing.RetryBase)) {
		t.Fatalf("failed enablement scheduled from uncommitted settings: %+v", job)
	}
}

func runProcessingUnderSettingsGate(runtime *managedProcessingRuntime, operation func() error) error {
	done := make(chan error, 1)
	var timedOut bool
	err := runtime.settings.WithBackupAssetMutation(context.Background(), func(map[string]string) error {
		go func() { done <- operation() }()
		select {
		case err := <-done:
			return err
		case <-time.After(2 * time.Second):
			timedOut = true
			return fmt.Errorf("processing lifecycle blocked on settings mutation gate")
		}
	})
	if timedOut {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	return err
}
