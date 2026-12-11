package processing

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/model"
)

type scannerRetryFixture struct {
	harness  *coordinatorHarness
	service  *WorkerProtocolService
	broker   *workerInputBrokerCapture
	identity WorkerTransportIdentity
	workerID string
	work     WorkResult
}

func newScannerRetryFixture(t *testing.T, retryMax int) *scannerRetryFixture {
	t.Helper()
	h := newCoordinatorHarness(t)
	h.coordinator.config.RetryMax = retryMax
	workerID := h.registerNoopWorker(t, "b")
	work, err := h.coordinator.RequestWork(context.Background(), WorkRequest{
		Descriptor: validWorkDescriptor(),
		Interest:   InterestRequest{OwnerKind: InterestSystem, OwnerKey: "scanner-retry", PriorityClass: PriorityInteractive, Priority: 100},
	})
	if err != nil {
		t.Fatal(err)
	}
	protocol, err := NewProtocolService(h.db, NewProductionCapabilityRegistry(), h.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := NewGrantService(h.db, h.coordinator.leaseService, h.clock.Now, GrantConfig{
		TTL:         30 * time.Second,
		InputLimits: GrantLimits{MaxRequests: 8, MaxBytesPerRequest: 64, MaxCumulativeBytes: 256, MaxInFlight: 2},
		SinkLimits:  GrantLimits{MaxRequests: 4, MaxBytesPerRequest: 128, MaxCumulativeBytes: 512, MaxInFlight: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	broker := &workerInputBrokerCapture{info: content.AttemptSourceInfo{Size: 7, Sequential: true, Range: true}}
	service, err := NewWorkerProtocolService(protocol, h.coordinator, grants, broker, workerArtifactSinkStub{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewReconciler(h.coordinator, grants, h.clock.Now, ReconcilerConfig{BatchSize: 10, RetryBase: 3 * time.Second, RetryMaxDelay: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return &scannerRetryFixture{harness: h, service: service, broker: broker,
		identity: WorkerTransportIdentity{Kind: WorkerTransportLocal, Fingerprint: strings.Repeat("b", 64), PeerUID: 1000}, workerID: workerID, work: work}
}

func (f *scannerRetryFixture) begin(t *testing.T) (WorkerTransitionRequest, *workerInputReadSession) {
	t.Helper()
	ctx := context.Background()
	session := &workerInputReadSession{payload: []byte("content")}
	f.broker.session = session
	envelope, err := f.service.Pull(ctx, f.identity, WorkerPullRequest{SchemaVersion: 1, WorkerID: f.workerID, InstanceID: f.workerID})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	activation, err := f.service.ActivateInput(ctx, f.identity, WorkerInputActivateRequest{
		SchemaVersion: 1, WorkerID: f.workerID, InstanceID: f.workerID, JobID: envelope.JobID,
		AttemptID: envelope.AttemptID, ExpectedRevision: envelope.TransitionRevision,
		GrantID: envelope.InputActivation.GrantID, Secret: envelope.InputActivation.Secret,
	})
	if err != nil {
		t.Fatalf("activate input: %v", err)
	}
	req := WorkerTransitionRequest{SchemaVersion: 1, WorkerID: f.workerID, InstanceID: f.workerID,
		JobID: envelope.JobID, AttemptID: envelope.AttemptID, ExpectedRevision: activation.TransitionRevision, To: ProcessingProcessing}
	result, err := f.service.Transition(ctx, f.identity, req)
	if err != nil {
		t.Fatalf("enter processing: %v", err)
	}
	req.ExpectedRevision = result.Revision
	req.To = ProcessingFailed
	return req, session
}

func (f *scannerRetryFixture) assertRetired(t *testing.T, req WorkerTransitionRequest, session *workerInputReadSession) {
	t.Helper()
	if !session.closed {
		t.Fatal("input session remains open")
	}
	var attempt model.BackupAssetProcessingAttempt
	if err := f.harness.db.First(&attempt, "id = ?", req.AttemptID).Error; err != nil {
		t.Fatal(err)
	}
	var lease model.RecoveryPointLease
	if err := f.harness.db.First(&lease, "id = ?", attempt.RecoveryPointLeaseID).Error; err != nil {
		t.Fatal(err)
	}
	var grants []model.BackupAssetProcessingGrant
	if err := f.harness.db.Where("attempt_id = ?", req.AttemptID).Find(&grants).Error; err != nil {
		t.Fatal(err)
	}
	if attempt.IsCurrent || attempt.State != "failed" || lease.Status != string(backupasset.LeaseReleased) || len(grants) != 2 {
		t.Fatalf("attempt=%+v lease=%s grants=%d", attempt, lease.Status, len(grants))
	}
	for _, grant := range grants {
		if grant.State != "revoked" {
			t.Fatalf("grant remains usable: %+v", grant)
		}
	}
}

func TestScannerFailureRetriesThroughProtocol(t *testing.T) {
	for _, code := range []ProcessingErrorCode{ProcessingErrorWorkerCrash, ProcessingErrorTimeout} {
		t.Run(string(code), func(t *testing.T) {
			f := newScannerRetryFixture(t, 2)
			ctx := context.Background()
			deadline := f.harness.clock.Now().Add(10 * time.Second)
			if err := f.harness.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", f.work.JobID).Update("absolute_deadline", deadline).Error; err != nil {
				t.Fatal(err)
			}
			req, session := f.begin(t)
			req.ErrorCode = code
			bad := req
			bad.ExpectedRevision--
			if _, err := f.service.Transition(ctx, f.identity, bad); !errors.Is(err, ErrRevisionConflict) {
				t.Fatalf("stale revision: %v", err)
			}
			bad = req
			bad.CancelReason = CancelReasonInterestWithdrawn
			if _, err := f.service.Transition(ctx, f.identity, bad); !errors.Is(err, ErrInvalidContract) {
				t.Fatalf("invalid reason: %v", err)
			}
			bad = req
			retryAt := f.harness.clock.Now().Add(time.Second)
			bad.RetryAt = &retryAt
			if _, err := f.service.Transition(ctx, f.identity, bad); !errors.Is(err, ErrInvalidContract) {
				t.Fatalf("invalid retry time: %v", err)
			}
			wrong := f.identity
			wrong.Fingerprint = strings.Repeat("c", 64)
			if _, err := f.service.Transition(ctx, wrong, req); !errors.Is(err, ErrWorkerUnauthenticated) {
				t.Fatalf("unauthenticated report: %v", err)
			}
			if session.closed {
				t.Fatal("invalid report closed input")
			}
			result, err := f.service.Transition(ctx, f.identity, req)
			if err != nil || result.State != ProcessingRetryWait {
				t.Fatalf("transient report: %+v %v", result, err)
			}
			f.assertRetired(t, req, session)
			var job model.BackupAssetProcessingJob
			if err := f.harness.db.First(&job, "id = ?", f.work.JobID).Error; err != nil {
				t.Fatal(err)
			}
			if job.RetryCount != 1 || job.RetryAt == nil || !job.RetryAt.Equal(f.harness.clock.Now().Add(3*time.Second)) {
				t.Fatalf("retry schedule: %+v", job)
			}
			if _, err := f.service.Transition(ctx, f.identity, req); !errors.Is(err, ErrAttemptLost) {
				t.Fatalf("late report: %v", err)
			}
			if _, err := f.service.Pull(ctx, f.identity, WorkerPullRequest{SchemaVersion: 1, WorkerID: f.workerID, InstanceID: f.workerID}); !errors.Is(err, ErrNoWork) {
				t.Fatalf("pull before retry due: %v", err)
			}
			f.harness.clock.Advance(3 * time.Second)
			next, nextSession := f.begin(t)
			if next.JobID != req.JobID || next.AttemptID == req.AttemptID {
				t.Fatalf("retry did not obtain fresh attempt: %+v", next)
			}
			if _, err := f.service.Transition(ctx, f.identity, req); !errors.Is(err, ErrAttemptLost) {
				t.Fatalf("old attempt after takeover: %v", err)
			}
			next.ErrorCode = code
			if result, err := f.service.Transition(ctx, f.identity, next); err != nil || result.State != ProcessingRetryWait {
				t.Fatalf("second transient report: %+v %v", result, err)
			}
			f.assertRetired(t, next, nextSession)
			if err := f.harness.db.First(&job, "id = ?", f.work.JobID).Error; err != nil {
				t.Fatal(err)
			}
			if job.RetryCount != 2 || job.RetryAt == nil || !job.RetryAt.Equal(f.harness.clock.Now().Add(3*time.Second)) {
				t.Fatalf("capped second retry schedule: %+v", job)
			}
			f.harness.clock.Advance(3 * time.Second)
			recovered, _ := f.begin(t)
			recovered.To = ProcessingUploading
			if result, err := f.service.Transition(ctx, f.identity, recovered); err != nil || result.State != ProcessingUploading {
				t.Fatalf("recovered attempt: %+v %v", result, err)
			}
			recovered.ExpectedRevision++
			recovered.To = ProcessingFailed
			recovered.ErrorCode = code
			if _, err := f.service.Transition(ctx, f.identity, recovered); !errors.Is(err, ErrInvalidContract) {
				t.Fatalf("transient failure outside processing: %v", err)
			}
		})
	}
}

func TestScannerFailureExhaustionAndFreshJob(t *testing.T) {
	f := newScannerRetryFixture(t, 1)
	ctx := context.Background()
	first, session := f.begin(t)
	first.ErrorCode = ProcessingErrorWorkerCrash
	if result, err := f.service.Transition(ctx, f.identity, first); err != nil || result.State != ProcessingRetryWait {
		t.Fatalf("first failure: %+v %v", result, err)
	}
	f.assertRetired(t, first, session)
	f.harness.clock.Advance(3 * time.Second)
	second, session := f.begin(t)
	second.ErrorCode = ProcessingErrorWorkerCrash
	if result, err := f.service.Transition(ctx, f.identity, second); err != nil || result.State != ProcessingFailed {
		t.Fatalf("exhausted failure: %+v %v", result, err)
	}
	f.assertRetired(t, second, session)
	var job model.BackupAssetProcessingJob
	if err := f.harness.db.First(&job, "id = ?", f.work.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if job.IsCurrent || job.RetryCount != 1 || job.ErrorCode != string(ProcessingErrorWorkerCrash) || job.FinishedAt == nil {
		t.Fatalf("exhausted job: %+v", job)
	}
	fresh, err := f.harness.coordinator.RequestWork(ctx, WorkRequest{
		Descriptor: validWorkDescriptor(),
		Interest:   InterestRequest{OwnerKind: InterestSystem, OwnerKey: "scanner-fresh", PriorityClass: PriorityInteractive, Priority: 100},
	})
	if err != nil || fresh.JobID == first.JobID {
		t.Fatalf("fresh work: %+v %v", fresh, err)
	}
	third, _ := f.begin(t)
	if third.JobID != fresh.JobID {
		t.Fatalf("worker did not accept fresh work: %+v", third)
	}
}

func TestScannerFailureDoesNotSchedulePastDeadline(t *testing.T) {
	f := newScannerRetryFixture(t, 2)
	req, session := f.begin(t)
	deadline := f.harness.clock.Now().Add(2 * time.Second)
	if err := f.harness.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", req.JobID).Update("absolute_deadline", deadline).Error; err != nil {
		t.Fatal(err)
	}
	req.ErrorCode = ProcessingErrorTimeout
	result, err := f.service.Transition(context.Background(), f.identity, req)
	if err != nil || result.State != ProcessingFailed {
		t.Fatalf("deadline exhaustion: %+v %v", result, err)
	}
	f.assertRetired(t, req, session)
}

func TestScannerFailureRejectsExpiredLease(t *testing.T) {
	f := newScannerRetryFixture(t, 2)
	req, session := f.begin(t)
	req.ErrorCode = ProcessingErrorWorkerCrash
	f.harness.clock.Advance(30 * time.Second)
	if _, err := f.service.Transition(context.Background(), f.identity, req); !errors.Is(err, ErrAttemptLost) {
		t.Fatalf("expired lease report: %v", err)
	}
	if session.closed {
		t.Fatal("expired report closed input session")
	}
}

func TestExplicitRetryScheduleUnaffectedByConfiguredCap(t *testing.T) {
	f := newScannerRetryFixture(t, 2)
	ctx := context.Background()
	req, session := f.begin(t)
	req.To = ProcessingRetryWait
	req.ErrorCode = ProcessingErrorWorkerUnavailable
	retryAt := f.harness.clock.Now().Add(20 * time.Second)
	req.RetryAt = &retryAt
	if result, err := f.service.Transition(ctx, f.identity, req); err != nil || result.State != ProcessingRetryWait {
		t.Fatalf("explicit retry: %+v %v", result, err)
	}
	f.assertRetired(t, req, session)
	f.harness.clock.Advance(3 * time.Second)
	if _, err := f.service.Pull(ctx, f.identity, WorkerPullRequest{SchemaVersion: 1, WorkerID: f.workerID, InstanceID: f.workerID}); !errors.Is(err, ErrNoWork) {
		t.Fatalf("explicit retry promoted early: %v", err)
	}
	f.harness.clock.Advance(17 * time.Second)
	next, _ := f.begin(t)
	if next.JobID != req.JobID || next.AttemptID == req.AttemptID {
		t.Fatalf("explicit retry did not return on schedule: %+v", next)
	}
}

func TestDueRetryPromotionRespectsAuthenticationAndQueuePriority(t *testing.T) {
	f := newScannerRetryFixture(t, 2)
	ctx := context.Background()
	req, _ := f.begin(t)
	req.ErrorCode = ProcessingErrorWorkerCrash
	if _, err := f.service.Transition(ctx, f.identity, req); err != nil {
		t.Fatal(err)
	}
	descriptor := validWorkDescriptor()
	descriptor.Parameters.Quality++
	higher, err := f.harness.coordinator.RequestWork(ctx, WorkRequest{
		Descriptor: descriptor,
		Interest:   InterestRequest{OwnerKind: InterestSystem, OwnerKey: "higher-priority", PriorityClass: PriorityInteractive, Priority: 200},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.harness.clock.Advance(3 * time.Second)
	pull := WorkerPullRequest{SchemaVersion: 1, WorkerID: f.workerID, InstanceID: f.workerID}
	wrong := f.identity
	wrong.Fingerprint = strings.Repeat("c", 64)
	if _, err := f.service.Pull(ctx, wrong, pull); !errors.Is(err, ErrWorkerUnauthenticated) {
		t.Fatalf("unauthenticated pull: %v", err)
	}
	var job model.BackupAssetProcessingJob
	if err := f.harness.db.First(&job, "id = ?", req.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if job.State != string(ProcessingRetryWait) {
		t.Fatalf("unauthenticated pull promoted job: %+v", job)
	}
	envelope, err := f.service.Pull(ctx, f.identity, pull)
	if err != nil || envelope.JobID != higher.JobID {
		t.Fatalf("priority selection: %+v %v", envelope, err)
	}
	if err := f.harness.db.First(&job, "id = ?", req.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if job.State != string(ProcessingQueued) {
		t.Fatalf("due retry not queued for scheduler: %+v", job)
	}
}

func TestScannerRetriesUseLiveScheduleForReportsAndLeaseExpiry(t *testing.T) {
	f := newScannerRetryFixture(t, 3)
	ctx := context.Background()
	base, max := 2*time.Second, 2*time.Second
	f.harness.coordinator.config.RetryScheduleSource = func() (time.Duration, time.Duration, error) {
		return base, max, nil
	}
	first, _ := f.begin(t)
	first.ErrorCode = ProcessingErrorWorkerCrash
	if _, err := f.service.Transition(ctx, f.identity, first); err != nil {
		t.Fatal(err)
	}
	var job model.BackupAssetProcessingJob
	if err := f.harness.db.First(&job, "id = ?", first.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if job.RetryAt == nil || !job.RetryAt.Equal(f.harness.clock.Now().Add(2*time.Second)) {
		t.Fatalf("initial live schedule: %+v", job)
	}
	f.harness.clock.Advance(2 * time.Second)
	second, _ := f.begin(t)
	base, max = 3*time.Second, 3*time.Second
	second.ErrorCode = ProcessingErrorTimeout
	if _, err := f.service.Transition(ctx, f.identity, second); err != nil {
		t.Fatal(err)
	}
	if err := f.harness.db.First(&job, "id = ?", first.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if job.RetryAt == nil || !job.RetryAt.Equal(f.harness.clock.Now().Add(3*time.Second)) {
		t.Fatalf("updated live capped schedule: %+v", job)
	}
	f.harness.clock.Advance(3 * time.Second)
	third, _ := f.begin(t)
	base, max = 4*time.Second, 4*time.Second
	f.harness.clock.Advance(30 * time.Second)
	if _, err := f.harness.coordinator.reconciler.Load().Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.harness.db.First(&job, "id = ?", first.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if job.RetryAt == nil || !job.RetryAt.Equal(f.harness.clock.Now().Add(4*time.Second)) {
		t.Fatalf("lease expiry live schedule: %+v", job)
	}
	if _, err := f.service.Transition(ctx, f.identity, third); !errors.Is(err, ErrAttemptLost) {
		t.Fatalf("expired attempt remained authoritative: %v", err)
	}
}

func TestExpiredQueuedRetryAllowsFreshOwnerWithoutReplayingOldOwner(t *testing.T) {
	f := newScannerRetryFixture(t, 2)
	if err := f.harness.db.AutoMigrate(&model.BackupAssetDerivedArtifactSet{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	deadline := f.harness.clock.Now().Add(10 * time.Second)
	if err := f.harness.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", f.work.JobID).Update("absolute_deadline", deadline).Error; err != nil {
		t.Fatal(err)
	}
	first, _ := f.begin(t)
	first.ErrorCode = ProcessingErrorWorkerCrash
	if _, err := f.service.Transition(ctx, f.identity, first); err != nil {
		t.Fatal(err)
	}
	descriptor := validWorkDescriptor()
	descriptor.Parameters.Quality++
	higher, err := f.harness.coordinator.RequestWork(ctx, WorkRequest{
		Descriptor: descriptor,
		Interest:   InterestRequest{OwnerKind: InterestSystem, OwnerKey: "higher-priority", PriorityClass: PriorityInteractive, Priority: 200},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.harness.clock.Advance(3 * time.Second)
	pull := WorkerPullRequest{SchemaVersion: 1, WorkerID: f.workerID, InstanceID: f.workerID}
	if envelope, err := f.service.Pull(ctx, f.identity, pull); err != nil || envelope.JobID != higher.JobID {
		t.Fatalf("higher priority pull: %+v %v", envelope, err)
	}
	f.harness.clock.Advance(7 * time.Second)
	old := WorkRequest{Descriptor: validWorkDescriptor(), Interest: InterestRequest{
		OwnerKind: InterestSystem, OwnerKey: "scanner-retry", PriorityClass: PriorityInteractive, Priority: 100,
	}}
	result, err := f.harness.coordinator.RequestWorkOnce(ctx, old)
	if err != nil || result.JobID != first.JobID || result.State != ProcessingExpired || result.Created {
		t.Fatalf("old owner replay: %+v %v", result, err)
	}
	fresh := old
	fresh.Interest.OwnerKey = "fresh-owner"
	created, err := f.harness.coordinator.RequestWorkOnce(ctx, fresh)
	if err != nil || !created.Created || created.JobID == first.JobID || created.State != ProcessingQueued {
		t.Fatalf("fresh owner: %+v %v", created, err)
	}
	var oldJob model.BackupAssetProcessingJob
	if err := f.harness.db.First(&oldJob, "id = ?", first.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if oldJob.IsCurrent || oldJob.State != string(ProcessingExpired) || oldJob.ExpiryReason != string(ExpiryReasonDeadline) {
		t.Fatalf("old retry not retired: %+v", oldJob)
	}
	again, err := f.harness.coordinator.RequestWorkOnce(ctx, fresh)
	if err != nil || again.JobID != created.JobID || again.Created {
		t.Fatalf("fresh owner replay: %+v %v", again, err)
	}
	replayed, err := f.harness.coordinator.RequestWorkOnce(ctx, old)
	if err != nil || replayed.JobID != first.JobID || replayed.State != ProcessingExpired || replayed.Created {
		t.Fatalf("old owner replay after replacement: %+v %v", replayed, err)
	}
	if _, err := f.service.Transition(ctx, f.identity, first); !errors.Is(err, ErrAttemptLost) {
		t.Fatalf("old attempt after replacement: %v", err)
	}
}
