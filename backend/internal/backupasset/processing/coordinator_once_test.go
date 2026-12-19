package processing

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestCoordinatorRequestWorkOnceSQLite(t *testing.T) {
	runCoordinatorRequestWorkOnce(t, openProcessingBehaviorSQLite, openProcessingBehaviorSQLite)
}

func TestCoordinatorRequestWorkOncePostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		if strings.TrimSpace(os.Getenv("REQUIRE_POSTGRES_PROCESSING_TEST")) == "1" {
			t.Fatal("TEST_POSTGRES_DSN is required")
		}
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runCoordinatorRequestWorkOnce(t, func(t *testing.T) processingBehaviorFixture {
		return openProcessingBehaviorPostgres(t, dsn)
	}, func(t *testing.T) processingBehaviorFixture {
		return openProcessingBehaviorPostgresClone(t, dsn)
	})
}

func onceRequest() WorkRequest {
	return WorkRequest{Descriptor: validWorkDescriptor(), Interest: InterestRequest{
		OwnerKind: InterestSystem, OwnerKey: "guided-owner", PriorityClass: PriorityInteractive, Priority: 900,
	}}
}

func runCoordinatorRequestWorkOnce(t *testing.T, openOriginal, open func(*testing.T) processingBehaviorFixture) {
	t.Helper()
	ctx := context.Background()
	t.Run("PromoteAndRepeat", func(t *testing.T) {
		f, policy := quotaBehaviorFixture(t, open)
		background := onceRequest()
		background.Interest = InterestRequest{OwnerKind: InterestSystem, OwnerKey: "background", PriorityClass: PriorityBackground, Priority: 10}
		first, err := f.coordinator.RequestWork(ctx, background)
		if err != nil {
			t.Fatal(err)
		}
		policy.change(func(p *BackfillPolicy) { p.Paused = true })
		request := onceRequest()
		admitted, err := f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil || admitted.JobID != first.JobID || admitted.Created || admitted.State != ProcessingQueued || admitted.InterestID == "" {
			t.Fatalf("promoted=%+v err=%v", admitted, err)
		}
		var before model.BackupAssetProcessingJob
		if err := f.db.First(&before, "id = ?", first.JobID).Error; err != nil {
			t.Fatal(err)
		}
		if before.PriorityClass != string(PriorityInteractive) || before.EffectivePriority != 900 {
			t.Fatalf("job not promoted: %+v", before)
		}
		again, err := f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil || again.JobID != admitted.JobID || again.InterestID != admitted.InterestID || again.State != ProcessingQueued || again.Created {
			t.Fatalf("repeat=%+v err=%v", again, err)
		}
		var after model.BackupAssetProcessingJob
		if err := f.db.First(&after, "id = ?", first.JobID).Error; err != nil || after.Version != before.Version {
			t.Fatalf("poll mutated job: before=%d after=%d err=%v", before.Version, after.Version, err)
		}
	})
	t.Run("ConcurrentSameOwner", func(t *testing.T) {
		f := openOriginal(t)
		const callers = 6
		results := make(chan WorkResult, callers)
		errs := make(chan error, callers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				result, err := f.coordinator.RequestWorkOnce(ctx, onceRequest())
				results <- result
				errs <- err
			}()
		}
		close(start)
		wg.Wait()
		var jobID, interestID string
		for range callers {
			result, err := <-results, <-errs
			if err != nil || result.State != ProcessingQueued {
				t.Fatalf("request=%+v err=%v", result, err)
			}
			if jobID == "" {
				jobID, interestID = result.JobID, result.InterestID
			}
			if result.JobID != jobID || result.InterestID != interestID {
				t.Fatalf("different admission: %+v, want %s/%s", result, jobID, interestID)
			}
		}
		var count int64
		if err := f.db.Model(&model.BackupAssetProcessingJob{}).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("jobs=%d err=%v", count, err)
		}
	})
	t.Run("PausedBackgroundStillAllowsInteractive", func(t *testing.T) {
		f, policy := quotaBehaviorFixture(t, open)
		policy.change(func(p *BackfillPolicy) { p.Paused = true })
		result, err := f.coordinator.RequestWorkOnce(ctx, onceRequest())
		if err != nil || !result.Created || result.State != ProcessingQueued {
			t.Fatalf("interactive admission=%+v err=%v", result, err)
		}
		quotaLedger(t, f, 0, 0)
	})
	t.Run("FailureIsDurable", func(t *testing.T) {
		f := open(t)
		request := onceRequest()
		first, err := f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		now := f.clock.Now()
		if err := f.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", first.JobID).Updates(map[string]any{
			"state": string(ProcessingFailed), "is_current": false, "finished_at": now, "error_code": "invalid_output",
		}).Error; err != nil {
			t.Fatal(err)
		}
		result, err := f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil || result.JobID != first.JobID || result.State != ProcessingFailed || result.Created {
			t.Fatalf("terminal=%+v err=%v", result, err)
		}
		var count int64
		if err := f.db.Model(&model.BackupAssetProcessingJob{}).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("jobs=%d err=%v", count, err)
		}
	})
	t.Run("SuccessWithoutPublicationIsNotResubmitted", func(t *testing.T) {
		f := open(t)
		request := onceRequest()
		first, err := f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", first.JobID).Updates(map[string]any{
			"state": string(ProcessingSucceeded), "is_current": false, "finished_at": f.clock.Now(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		result, err := f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil || result.JobID != first.JobID || result.State != ProcessingSucceeded || result.Created {
			t.Fatalf("missing publication=%+v err=%v", result, err)
		}
		var count int64
		if err := f.db.Model(&model.BackupAssetProcessingJob{}).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("jobs=%d err=%v", count, err)
		}
	})
	t.Run("RemovedInterestDoesNotResume", func(t *testing.T) {
		f := open(t)
		request := onceRequest()
		first, err := f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		other := request
		other.Interest.OwnerKey = "other-owner"
		if _, err := f.coordinator.RequestWorkOnce(ctx, other); err != nil {
			t.Fatal(err)
		}
		if err := f.coordinator.RemoveInterest(ctx, first.JobID, request.Interest.OwnerKind, request.Interest.OwnerKey, InterestRemovedCanceled); err != nil {
			t.Fatal(err)
		}
		result, err := f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil || result.JobID != first.JobID || result.State != ProcessingCanceled {
			t.Fatalf("removed interest=%+v err=%v", result, err)
		}
	})
	t.Run("LegacyQueueIgnoresWorkerActivity", func(t *testing.T) {
		f := open(t)
		f.clock.Advance(f.coordinator.workerActivityGrace() + time.Second)
		if _, err := f.coordinator.RequestWork(ctx, onceRequest()); err != nil {
			t.Fatalf("legacy queue rejected stale worker: %v", err)
		}
	})
	t.Run("WorkerActivity", func(t *testing.T) {
		f := open(t)
		request := onceRequest()
		protocol, err := NewProtocolService(f.db, NewProductionCapabilityRegistry(), f.clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		service, err := NewWorkerProtocolService(protocol, f.coordinator, f.grants, workerInputBrokerStub{}, workerArtifactSinkStub{})
		if err != nil {
			t.Fatal(err)
		}
		identity := WorkerTransportIdentity{Kind: WorkerTransportLocal, Fingerprint: strings.Repeat("d", 64), PeerUID: 1000}
		pull := WorkerPullRequest{SchemaVersion: 1, WorkerID: f.workerID, InstanceID: strings.Repeat("d", 32)}
		f.clock.Advance(f.coordinator.workerActivityGrace() + time.Second)
		if _, err := f.coordinator.RequestWorkOnce(ctx, request); !errors.Is(err, ErrNotDeployed) {
			t.Fatalf("stale worker admitted: %v", err)
		}
		wrongIdentity := identity
		wrongIdentity.Fingerprint = strings.Repeat("e", 64)
		if _, err := service.Pull(ctx, wrongIdentity, pull); !errors.Is(err, ErrWorkerUnauthenticated) {
			t.Fatalf("unauthenticated pull: %v", err)
		}
		if _, err := f.coordinator.RequestWorkOnce(ctx, request); !errors.Is(err, ErrNotDeployed) {
			t.Fatalf("unauthenticated pull refreshed worker: %v", err)
		}
		if _, err := service.Pull(ctx, identity, pull); !errors.Is(err, ErrNoWork) {
			t.Fatalf("idle pull: %v", err)
		}
		var worker model.BackupAssetWorkerIdentity
		if err := f.db.First(&worker, "id = ?", f.workerID).Error; err != nil {
			t.Fatal(err)
		}
		if !worker.LastSeenAt.Equal(f.clock.Now()) || worker.HealthState != "ready" {
			t.Fatalf("idle pull activity: %+v", worker)
		}
		lastSeen, updated := worker.LastSeenAt, worker.UpdatedAt
		f.clock.Advance(time.Second)
		if _, err := service.Pull(ctx, identity, pull); !errors.Is(err, ErrNoWork) {
			t.Fatalf("repeat idle pull: %v", err)
		}
		if err := f.db.First(&worker, "id = ?", f.workerID).Error; err != nil {
			t.Fatal(err)
		}
		if !worker.LastSeenAt.Equal(lastSeen) || !worker.UpdatedAt.Equal(updated) {
			t.Fatalf("frequent idle pull wrote activity: %+v", worker)
		}
		// Allow a normal 30-second request and backoff before the next pull.
		f.clock.Advance(30 * time.Second)
		if _, err := f.coordinator.RequestWorkOnce(ctx, request); err != nil {
			t.Fatalf("idle worker during poll: %v", err)
		}
		envelope, err := service.Pull(ctx, identity, pull)
		if err != nil {
			t.Fatalf("active pull: %v", err)
		}
		f.clock.Advance(10 * time.Second)
		if _, err := service.Heartbeat(ctx, identity, WorkerHeartbeatRequest{
			SchemaVersion: 1, WorkerID: f.workerID, InstanceID: pull.InstanceID, AttemptID: envelope.AttemptID,
		}); err != nil {
			t.Fatalf("active heartbeat: %v", err)
		}
		if err := f.db.First(&worker, "id = ?", f.workerID).Error; err != nil {
			t.Fatal(err)
		}
		if !worker.LastSeenAt.Equal(f.clock.Now()) {
			t.Fatalf("heartbeat did not refresh activity: %+v", worker)
		}
		if result, err := f.coordinator.RequestWorkOnce(ctx, request); err != nil || result.State != ProcessingLeased {
			t.Fatalf("active worker: result=%+v err=%v", result, err)
		}
		if err := f.db.Model(&model.BackupAssetWorkerIdentity{}).Where("id = ?", f.workerID).Update("health_state", "draining").Error; err != nil {
			t.Fatal(err)
		}
		f.clock.Advance(f.coordinator.config.PullLease)
		if _, err := service.Pull(ctx, identity, pull); !errors.Is(err, ErrNotDeployed) {
			t.Fatalf("draining pull: %v", err)
		}
		if err := f.db.First(&worker, "id = ?", f.workerID).Error; err != nil {
			t.Fatal(err)
		}
		if worker.HealthState != "draining" || !worker.LastSeenAt.Equal(f.clock.Now()) {
			t.Fatalf("draining pull changed health or missed activity: %+v", worker)
		}
	})
	t.Run("DeadlinesAndUnavailableWorker", func(t *testing.T) {
		f := open(t)
		request := onceRequest()
		first, err := f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.Model(&model.BackupAssetWorkerCapability{}).Where("worker_id = ?", f.workerID).Update("health_state", "degraded").Error; err != nil {
			t.Fatal(err)
		}
		if _, err := f.coordinator.RequestWorkOnce(ctx, request); !errors.Is(err, ErrNotDeployed) {
			t.Fatalf("unavailable worker: %v", err)
		}
		if err := f.db.Model(&model.BackupAssetWorkerCapability{}).Where("worker_id = ?", f.workerID).Update("health_state", "ready").Error; err != nil {
			t.Fatal(err)
		}
		if err := f.db.Model(&model.BackupAssetWorkerIdentity{}).Where("id = ?", f.workerID).Updates(map[string]any{"interactive_slots": 0, "background_slots": 0}).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := f.coordinator.RequestWorkOnce(ctx, request); !errors.Is(err, ErrNotDeployed) {
			t.Fatalf("zero worker capacity: %v", err)
		}
		if err := f.db.Model(&model.BackupAssetWorkerIdentity{}).Where("id = ?", f.workerID).Update("interactive_slots", 2).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.db.Model(&model.BackupAssetWorkerCapability{}).Where("worker_id = ?", f.workerID).Update("pipeline_fingerprint", "different-pipeline").Error; err != nil {
			t.Fatal(err)
		}
		if _, err := f.coordinator.RequestWorkOnce(ctx, request); !errors.Is(err, ErrNotDeployed) {
			t.Fatalf("mismatched worker pipeline: %v", err)
		}
		if err := f.db.Model(&model.BackupAssetWorkerCapability{}).Where("worker_id = ?", f.workerID).Update("pipeline_fingerprint", request.Descriptor.PipelineFingerprint).Error; err != nil {
			t.Fatal(err)
		}
		deadline := f.clock.Now().Add(2 * time.Hour)
		if err := f.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", first.JobID).Updates(map[string]any{
			"state": string(ProcessingRetryWait), "error_code": "timeout", "retry_at": deadline,
		}).Error; err != nil {
			t.Fatal(err)
		}
		result, err := f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil || result.State != ProcessingExpired {
			t.Fatalf("retry at deadline=%+v err=%v", result, err)
		}
		retry := deadline.Add(-time.Second)
		if err := f.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", first.JobID).Update("retry_at", retry).Error; err != nil {
			t.Fatal(err)
		}
		result, err = f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil || result.State != ProcessingRetryWait {
			t.Fatalf("scheduled retry=%+v err=%v", result, err)
		}
		if err := f.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", first.JobID).Update("retry_count", f.coordinator.config.RetryMax).Error; err != nil {
			t.Fatal(err)
		}
		result, err = f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil || result.State != ProcessingRetryWait {
			t.Fatalf("last allowed retry=%+v err=%v", result, err)
		}
		if err := f.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", first.JobID).Update("retry_count", f.coordinator.config.RetryMax+1).Error; err != nil {
			t.Fatal(err)
		}
		result, err = f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil || result.State != ProcessingExpired {
			t.Fatalf("exhausted retry=%+v err=%v", result, err)
		}
		f.clock.Advance(2 * time.Hour)
		result, err = f.coordinator.RequestWorkOnce(ctx, request)
		if err != nil || result.State != ProcessingExpired {
			t.Fatalf("deadline=%+v err=%v", result, err)
		}
	})
	t.Run("PublishedExactWork", func(t *testing.T) {
		f := open(t)
		first := processingBehaviorRequestWork(t, f, "background-owner")
		lease, err := f.coordinator.Pull(ctx, PullRequest{WorkerID: f.workerID})
		if err != nil {
			t.Fatal(err)
		}
		d := validWorkDescriptor()
		now := f.clock.Now()
		set := model.BackupAssetDerivedArtifactSet{
			ID: strings.Repeat("a", 32), JobID: first.JobID, AttemptID: lease.AttemptID,
			WorkKey: first.WorkKey, RecoveryPointID: d.Source.RecoveryPointID, CatalogGenerationID: d.CatalogGenerationID,
			EntryID: d.Source.EntryID, SourceFingerprint: d.SourceFingerprint, SecurityPolicyRevision: d.SecurityPolicyRevision,
			ManifestDigest: strings.Repeat("b", 64), State: "active", Completeness: "complete", ArtifactCount: 1,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := f.db.Create(&set).Error; err != nil {
			t.Fatal(err)
		}
		result, err := f.coordinator.RequestWorkOnce(ctx, onceRequest())
		if err != nil || result.JobID != first.JobID || result.State != ProcessingSucceeded || result.Created {
			t.Fatalf("published=%+v err=%v", result, err)
		}
		var count int64
		if err := f.db.Model(&model.BackupAssetProcessingJob{}).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("jobs=%d err=%v", count, err)
		}
	})
	t.Run("QueueCapacity", func(t *testing.T) {
		f := open(t)
		f.coordinator.config.QueueMax = 1
		if _, err := f.coordinator.RequestWorkOnce(ctx, onceRequest()); err != nil {
			t.Fatal(err)
		}
		other := onceRequest()
		other.Descriptor.Parameters.Quality++
		if _, err := f.coordinator.RequestWorkOnce(ctx, other); !errors.Is(err, ErrQueueFull) {
			t.Fatalf("full queue: %v", err)
		}
	})
}
