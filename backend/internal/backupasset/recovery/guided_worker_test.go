package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
)

type guidedWorkerTarget struct{ *recoveryExecutionTargetFake }

func (target *guidedWorkerTarget) CreateOwnedJobDir(ctx context.Context, permit TargetWritePermit, request CreateOwnedJobDirRequest) (OwnedJobDir, error) {
	owned, err := target.recoveryExecutionTargetFake.CreateOwnedJobDir(ctx, permit, request)
	if err == nil {
		owned.MarkerSHA256 = strings.Repeat("e", 64)
	}
	return owned, err
}

type guidedWorkerPort struct {
	t                                                                            *testing.T
	fixture                                                                      *authorizationReceiptServiceFixture
	source                                                                       *recoveryRepositoryContractSource
	claim                                                                        RecoveryWorkerClaim
	publishCalls, publishEffects                                                 int
	prepareCalls                                                                 int
	resumeCalls                                                                  int
	availableBytes                                                               *uint64
	inspectErr, prepareErr, publishErr, launchErr                                error
	loseLease, expireOnPrepare, expireOnPublish, expireOnStart, expireOnChecking bool
	invalidContainer                                                             bool
	startDispatches                                                              int
	checkingDeadline                                                             time.Time
	afterCheckingPermit                                                          func()
}

func (port *guidedWorkerPort) Inspect(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest) (GuidedDeliveryInspection, error) {
	if err := permit.Validate(ctx, request); err != nil {
		return GuidedDeliveryInspection{}, err
	}
	if port.inspectErr != nil {
		return GuidedDeliveryInspection{}, port.inspectErr
	}
	available := uint64(1 << 30)
	if port.availableBytes != nil {
		available = *port.availableBytes
	}
	return GuidedDeliveryInspection{Identity: recoverytarget.IdentitySet{Root: recoverytarget.Identity{Device: 1, Inode: 2, MountID: 3}, Parent: recoverytarget.Identity{Device: 1, Inode: 4, MountID: 3}}, AvailableBytes: available}, nil
}

func (port *guidedWorkerPort) Prepare(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, _ GuidedDeliveryInspection, marker string, expected *GuidedPayloadReceipt) (GuidedPayloadReceipt, error) {
	if err := permit.Validate(ctx, request); err != nil {
		return GuidedPayloadReceipt{}, err
	}
	port.prepareCalls++
	if port.expireOnPrepare {
		port.fixture.now = port.claim.AbsoluteDeadline
		return GuidedPayloadReceipt{}, ErrRecoveryWorkerFenceLost
	}
	if port.prepareErr != nil {
		return GuidedPayloadReceipt{}, port.prepareErr
	}
	if expected != nil {
		port.resumeCalls++
		if expected.Identity != (recoverytarget.Identity{Device: 1, Inode: 5, MountID: 3}) {
			port.t.Fatal("resume did not bind prepared identity")
		}
	}
	if marker != strings.Repeat("e", 64) {
		port.t.Fatal("prepare did not receive authenticated marker digest")
	}
	return GuidedPayloadReceipt{Identity: recoverytarget.Identity{Device: 1, Inode: 5, MountID: 3}}, nil
}

func (port *guidedWorkerPort) Publish(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, _ GuidedDeliveryInspection, payload GuidedPayloadReceipt, items []recoverytarget.Item) (GuidedPublicationReceipt, error) {
	port.publishCalls++
	var delivery model.BackupAssetRecoveryDelivery
	if err := port.fixture.db.Where("job_id = ?", request.JobID).Take(&delivery).Error; err != nil {
		port.t.Fatal(err)
	}
	if delivery.Phase != "publishing" || port.source.closes != 1 {
		port.t.Fatal("publish preceded durable dispatch or source close")
	}
	if payload.MarkerSHA256 != strings.Repeat("e", 64) || len(items) < 2 || items[0].Path != "" || items[0].Type != "directory" {
		port.t.Fatal("publish inventory is not bound to payload")
	}
	if port.loseLease {
		port.fixture.now = port.claim.LeaseExpiresAt.Add(time.Second)
	}
	if port.expireOnPublish {
		port.fixture.now = port.claim.AbsoluteDeadline.Add(time.Second)
	}
	if err := permit.Validate(ctx, request); err != nil {
		return GuidedPublicationReceipt{}, err
	}
	port.publishEffects++
	if port.publishErr != nil {
		return GuidedPublicationReceipt{}, port.publishErr
	}
	count, bytes, err := guidedManifestTotals(items)
	if err != nil {
		return GuidedPublicationReceipt{}, err
	}
	return GuidedPublicationReceipt{Identity: payload.Identity, ItemCount: count, LogicalBytes: bytes}, nil
}

func (port *guidedWorkerPort) Launch(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, _ GuidedDeliveryInspection, _ GuidedPublicationReceipt, _ []recoverytarget.Item, callbacks GuidedLaunchCallbacks) (GuidedLaunchOutcome, error) {
	imageID := "sha256:" + strings.Repeat("a", 64)
	networkID, containerID := strings.Repeat("b", 64), strings.Repeat("c", 64)
	emit := func(effect GuidedLaunchEffect, resource string) error {
		if err := callbacks.BeginEffect(ctx, effect); err != nil {
			return err
		}
		if effect.Kind == GuidedLaunchStart && port.expireOnStart {
			port.fixture.now = port.claim.AbsoluteDeadline.Add(time.Second)
		}
		if err := permit.Validate(ctx, request); err != nil {
			return err
		}
		if effect.Kind == GuidedLaunchCreateContainer && port.launchErr != nil {
			return port.launchErr
		}
		if effect.Kind == GuidedLaunchStart {
			port.startDispatches++
		}
		receipt := GuidedLaunchEffectReceipt{Effect: effect, ResourceID: resource}
		if effect.Kind == GuidedLaunchStart {
			started := true
			receipt.Started = &started
		}
		if effect.Kind == GuidedLaunchCreateContainer {
			receipt.BindIdentities = []recoverytarget.Identity{}
		}
		return callbacks.RecordReceipt(ctx, receipt)
	}
	if err := emit(GuidedLaunchEffect{Kind: GuidedLaunchResolveImage, Service: "service", EffectID: strings.Repeat("1", 64)}, imageID); err != nil {
		return GuidedLaunchOutcome{}, err
	}
	if err := emit(GuidedLaunchEffect{Kind: GuidedLaunchCreateNetwork, Service: "network", EffectID: strings.Repeat("2", 64)}, networkID); err != nil {
		return GuidedLaunchOutcome{}, err
	}
	if err := emit(GuidedLaunchEffect{Kind: GuidedLaunchCreateContainer, Service: "service", EffectID: strings.Repeat("3", 64), ImageID: imageID, NetworkID: networkID}, containerID); err != nil {
		return GuidedLaunchOutcome{}, err
	}
	startID := containerID
	if port.invalidContainer {
		startID = strings.Repeat("d", 64)
	}
	if err := emit(GuidedLaunchEffect{Kind: GuidedLaunchStart, Service: "service", EffectID: strings.Repeat("4", 64), ContainerID: startID, BindIdentities: []recoverytarget.Identity{}}, startID); err != nil {
		return GuidedLaunchOutcome{}, err
	}
	var err error
	port.checkingDeadline, err = callbacks.BeginChecking(ctx)
	if err != nil {
		return GuidedLaunchOutcome{}, err
	}
	var checking model.BackupAssetRecoveryDelivery
	if err := port.fixture.db.Where("job_id = ?", request.JobID).Take(&checking).Error; err != nil {
		port.t.Fatal(err)
	}
	wantDeadline := checking.UpdatedAt.Add(guidedReadinessTimeout)
	if port.claim.AbsoluteDeadline.Before(wantDeadline) {
		wantDeadline = port.claim.AbsoluteDeadline
	}
	if !port.checkingDeadline.Equal(wantDeadline) {
		port.t.Fatalf("checking deadline %s, want %s", port.checkingDeadline, wantDeadline)
	}
	if port.expireOnChecking {
		port.fixture.now = port.claim.AbsoluteDeadline.Add(time.Second)
	}
	if err := permit.Validate(context.WithValue(ctx, guidedCheckingPermitKey{}, true), request); err != nil {
		return GuidedLaunchOutcome{}, err
	}
	if port.afterCheckingPermit != nil {
		port.afterCheckingPermit()
	}
	outcome := GuidedLaunchOutcome{ManifestDigest: request.LaunchManifestDigest, Services: []GuidedServiceReadiness{{Service: "service", ContainerID: containerID, Ready: true}}}
	if callbacks.CompleteReady != nil {
		if err := callbacks.CompleteReady(ctx, outcome); err != nil {
			return GuidedLaunchOutcome{}, err
		}
	}
	return outcome, nil
}

func newGuidedWorkerFixture(t *testing.T, launch bool) (*authorizationReceiptServiceFixture, *WorkerCoordinator, RecoveryWorkerClaim, *recoveryRepositoryContractSource, *guidedWorkerPort) {
	return newGuidedWorkerFixtureState(t, launch, true)
}

func newGuidedWorkerFixtureState(t *testing.T, launch, claimJob bool) (*authorizationReceiptServiceFixture, *WorkerCoordinator, RecoveryWorkerClaim, *recoveryRepositoryContractSource, *guidedWorkerPort) {
	return guidedWorkerFixtureForMode(t, launch, claimJob, "")
}

func guidedWorkerFixtureForMode(t *testing.T, launch, claimJob bool, databaseMode string) (*authorizationReceiptServiceFixture, *WorkerCoordinator, RecoveryWorkerClaim, *recoveryRepositoryContractSource, *guidedWorkerPort) {
	t.Helper()
	fixture, request := guidedStartFixture(t)
	return guidedWorkerFromAuthorizedFixture(t, fixture, request, launch, claimJob, databaseMode)
}

func guidedWorkerFromAuthorizedFixture(t *testing.T, fixture *authorizationReceiptServiceFixture, request GuidedStartRequest, launch, claimJob bool, databaseMode string) (*authorizationReceiptServiceFixture, *WorkerCoordinator, RecoveryWorkerClaim, *recoveryRepositoryContractSource, *guidedWorkerPort) {
	t.Helper()
	clusterOnly := databaseMode == "postgres_cluster"
	var plan model.BackupAssetRecoveryPlan
	var preflight model.BackupAssetRecoveryPreflight
	if err := fixture.db.Where("id = ?", request.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Where("id = ?", request.PreflightID).Take(&preflight).Error; err != nil {
		t.Fatal(err)
	}
	operations, err := decodeRecoveryOperationRows(preflight.EncryptedOperationRows)
	if err != nil {
		t.Fatal(err)
	}
	for i := range operations {
		op := &operations[i]
		if op.Kind != RecoveryOperationCreate || op.Source.AssetRef == nil {
			t.Fatal("fixture requires create operations")
		}
		op.TargetRelativeLocator = guidedPayloadPrefix + op.TargetRelativeLocator
		if databaseMode != "" {
			op.TargetRelativeLocator = guidedPayloadPrefix + ".xirang-postgres.sql"
		}
		op.TargetPathDigest, err = TargetPathDigest(plan.TargetRootID, plan.RootLocatorDigest, op.TargetRelativeLocator)
		if err != nil {
			t.Fatal(err)
		}
		op.SemanticTargetDigest, err = SemanticTargetDigest(TargetModeIsolated, plan.TargetRootID, plan.RootLocatorDigest, op.TargetRelativeLocator)
		if err != nil {
			t.Fatal(err)
		}
		var entry model.CatalogEntry
		if err := fixture.db.Where("generation_id = ? AND recovery_point_id = ? AND entry_id = ?", plan.CatalogGenerationID, op.Source.AssetRef.RecoveryPointID, op.Source.AssetRef.EntryID).Take(&entry).Error; err != nil {
			t.Fatal(err)
		}
		op.ExpectedPostIdentityDigest = recoveryExecutionPayloadDigest(entry.Size)
	}
	products, err := NewOperationProducts(RecoveryOperationProductsInput{TargetMode: TargetModeIsolated, ConflictPolicy: ConflictFailOnConflict, Operations: operations, Limits: RecoveryOperationLimits{MaxRows: len(operations), MaxItems: len(operations), MaxBytes: plan.EstimatedBytes, MaxImpactRows: len(operations)}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := encodeRecoveryOperationRows(products.Rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", plan.ID).Updates(map[string]any{"operation_set_digest": products.OperationSetDigest, "delete_set_digest": products.DeleteSetDigest}).Error; err != nil {
		t.Fatal(err)
	}
	var triggerSQL string
	if err := fixture.db.Raw("SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?", "trg_backup_asset_recovery_preflights_immutable").Scan(&triggerSQL).Error; err != nil || triggerSQL == "" {
		t.Fatal("missing preflight trigger", err)
	}
	if err := fixture.db.Exec("DROP TRIGGER trg_backup_asset_recovery_preflights_immutable").Error; err != nil {
		t.Fatal(err)
	}
	preflight.OperationSetDigest, preflight.DeleteSetDigest, preflight.EncryptedOperationRows = products.OperationSetDigest, products.DeleteSetDigest, encoded
	if err := fixture.db.Save(&preflight).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Exec(triggerSQL).Error; err != nil {
		t.Fatal(err)
	}
	if !launch {
		request.LaunchManifestDigest = ""
	}
	if databaseMode == "compose" {
		request.Management, request.DatabaseScope = "compose", "cluster"
		fixture.service.liveRevalidator = guidedPGAuthority{hash: operations[0].ExpectedPostIdentityDigest, size: operations[0].ExpectedPostBytes}
	}
	if clusterOnly {
		request.Management, request.DatabaseScope = "postgres_cluster", "cluster"
		request.LaunchManifestDigest = operations[0].ExpectedPostIdentityDigest
		wrong := request
		wrong.LaunchManifestDigest = strings.Repeat("e", 64)
		if _, err := fixture.service.GuidedStartIntentDigest(context.Background(), wrong); err == nil {
			t.Fatal("accepted digest outside frozen preflight")
		}
	}
	digest, err := fixture.service.GuidedStartIntentDigest(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	var user model.User
	if err := fixture.db.Where("id = ?", request.RequesterID).Take(&user).Error; err != nil {
		t.Fatal(err)
	}
	request.Proof, _, err = request.JWTManager.GenerateBoundStepUpToken(user, request.Session.JTI, digest)
	if err != nil {
		t.Fatal(err)
	}
	if clusterOnly {
		if _, err := fixture.service.StartGuidedRecovery(context.Background(), request); !errors.Is(err, ErrAuthorizationDenied) {
			t.Fatalf("missing offline proof: %v", err)
		}
		fixture.service.liveRevalidator = guidedOfflineAuthority{}
	}
	result, err := fixture.service.StartGuidedRecovery(context.Background(), request)
	if err != nil {
		t.Fatalf("start guided fixture: %v", err)
	}
	if clusterOnly {
		lookup := request
		lookup.LaunchManifestDigest = ""
		if replay, found, err := fixture.service.LookupGuidedStartReplay(context.Background(), lookup, false); err != nil || !found || !replay.Replay || replay.JobID != result.JobID {
			t.Fatalf("cluster replay: %v", err)
		}
		lookup.Management, lookup.DatabaseScope = "", ""
		if _, _, err := fixture.service.LookupGuidedStartReplay(context.Background(), lookup, false); !errors.Is(err, ErrAuthorizationIdempotencyConflict) {
			t.Fatalf("files-only replay changed scope: %v", err)
		}
	}
	coordinator := newRecoveryWorkerCoordinator(t, fixture)
	coordinator.target = &guidedWorkerTarget{&recoveryExecutionTargetFake{db: fixture.db, now: func() time.Time { return fixture.now }}}
	claim := RecoveryWorkerClaim{JobID: result.JobID}
	if claimJob {
		var found bool
		claim, found, err = coordinator.ClaimNext(context.Background(), "guided-worker")
		if err != nil || !found || claim.JobID != result.JobID {
			t.Fatalf("claim guided fixture: %v %t", err, found)
		}
	}
	source := newRecoveryRepositoryContractSource(t, fixture.db, result.JobID)
	port := &guidedWorkerPort{t: t, fixture: fixture, source: source, claim: claim}
	coordinator.guidedDelivery = port
	return fixture, coordinator, claim, source, port
}

type guidedCloseFailureSource struct {
	*recoveryRepositoryContractSource
}

func (source guidedCloseFailureSource) Close() error {
	source.closes++
	return errors.New("injected source close failure")
}

func TestGuidedReadyCommitsWithoutNewRemoteObservation(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, true)
	spy := &recoveryWorkerAuthorityEffectSpy{}
	coordinator.liveRevalidator = spy
	port.afterCheckingPermit = func() {
		// Ready is received within the 120-second checking window, long after
		// the last permit observation. No more remote authority is available.
		fixture.now = fixture.now.Add(119 * time.Second)
		spy.observeErr = errors.New("unexpected remote observation after ready")
		if err := coordinator.SettleExpiredGuidedJobs(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err != nil {
		t.Fatalf("ready completion: %v", err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery.Phase != "succeeded" || port.startDispatches != 1 {
		t.Fatalf("phase=%s starts=%d", delivery.Phase, port.startDispatches)
	}
}

func TestGuidedReadyLocalRejectionKeepsConfirmedRemoteEffects(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, true)
	spy := &recoveryWorkerAuthorityEffectSpy{}
	coordinator.liveRevalidator = spy
	port.afterCheckingPermit = func() {
		spy.revalidateErr = ErrRecoveryTargetChanged
	}
	err := coordinator.ExecuteClaim(context.Background(), claim, source, "")
	if err == nil || errors.Is(err, ErrGuidedDeliveryUnknown) {
		t.Fatalf("expected a local authority rejection, got %v", err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery.Phase != "failed" || delivery.FailureCode != "unavailable" || delivery.PublishedAt == nil || port.startDispatches != 1 {
		t.Fatalf("phase=%s code=%s published=%v starts=%d", delivery.Phase, delivery.FailureCode, delivery.PublishedAt, port.startDispatches)
	}
	facts := GuidedReceiptSummary(delivery)
	if facts == nil || facts.AppStarted == nil || !*facts.AppStarted {
		t.Fatal("confirmed startup was lost on local authority rejection")
	}
}

func TestGuidedWorkerPublishesBeforeCompletion(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, false)
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err != nil {
		t.Fatal(err)
	}
	var job model.BackupAssetRecoveryJob
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("id = ?", claim.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if job.State != string(JobStateSucceeded) || delivery.Phase != "succeeded" || delivery.PublishedAt == nil ||
		!validDigest(delivery.PublicationEvidenceDigest) || port.publishEffects != 1 {
		t.Fatal("guided completion lost durable publication")
	}
	lifecycle := &ResultLifecycleService{db: fixture.db, now: func() time.Time { return fixture.now }}
	if _, err := lifecycle.PublishSealedBatch(context.Background(), RecoverySealedResultCursor{}, 10); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := fixture.db.Model(&model.BackupAssetRecoveryResultSet{}).Where("job_id = ?", claim.JobID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("guided result sets: %d %v", count, err)
	}
}

func TestGuidedWorkerResumesVerifiedItemsAfterSourceCloseFailure(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, false)
	if err := coordinator.ExecuteClaim(context.Background(), claim, guidedCloseFailureSource{source}, ""); !errors.Is(err, ErrGuidedSourceFinalizationRetry) {
		t.Fatalf("source close failure was not classified for safe retry: %v", err)
	}
	var job model.BackupAssetRecoveryJob
	if err := fixture.db.Where("id = ?", claim.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	if job.State != string(JobStateRunning) || port.publishCalls != 0 {
		t.Fatal("job completed before source close")
	}
	resumed := newRecoveryRepositoryContractSource(t, fixture.db, claim.JobID)
	port.source = resumed
	if err := coordinator.ExecuteClaim(context.Background(), claim, resumed, ""); err != nil {
		t.Fatal(err)
	}
	if port.publishEffects != 1 || len(resumed.opened) != 0 {
		t.Fatal("resume replayed verified writes or failed to publish")
	}
}

func TestGuidedWorkerUnknownPublishNeverReplays(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, false)
	port.publishErr = errors.New("ambiguous transport failure")
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); !errors.Is(err, ErrGuidedDeliveryUnknown) {
		t.Fatalf("unknown publish: %v", err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery.Phase != "unknown" || delivery.FailureCode != "dispatch_unknown" || delivery.PublishedAt != nil {
		t.Fatal("unknown publish claimed a receipt or deadline expiry")
	}
	_ = coordinator.ExecuteClaim(context.Background(), claim, newRecoveryRepositoryContractSource(t, fixture.db, claim.JobID), "")
	if port.publishCalls != 1 {
		t.Fatal("ambiguous publish was replayed")
	}
}

func TestGuidedWorkerLaunchFailurePreservesPublishedProof(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, true)
	port.launchErr = GuidedDeliveryFailure{Code: "launch_failed"}
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil {
		t.Fatal("launch failure was ignored")
	}
	var job model.BackupAssetRecoveryJob
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("id = ?", claim.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if job.State != string(JobStateNeedsAttention) || delivery.Phase != "failed" || delivery.PublishedAt == nil || !validDigest(delivery.PublicationEvidenceDigest) {
		t.Fatal("launch failure erased published files evidence")
	}
}

func TestGuidedWorkerFenceLossPreventsPublishEffect(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, false)
	port.loseLease = true
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil {
		t.Fatal("lost claim was accepted")
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if port.publishEffects != 0 || delivery.Phase != "publishing" {
		t.Fatal("lost claim executed publish or invented a result")
	}
	takeover, found, err := coordinator.TakeoverExpired(context.Background(), "guided-takeover")
	if err != nil || !found {
		t.Fatalf("takeover: %v, found=%t", err, found)
	}
	port.loseLease, port.claim = false, takeover
	resumed := newRecoveryRepositoryContractSource(t, fixture.db, claim.JobID)
	port.source = resumed
	if err := coordinator.ExecuteClaim(context.Background(), takeover, resumed, ""); !errors.Is(err, ErrGuidedDeliveryUnknown) {
		t.Fatalf("takeover should retain unknown publish: %v", err)
	}
	if port.publishCalls != 1 {
		t.Fatal("takeover replayed a dispatched publish")
	}
}

func TestGuidedWorkerRequiresRecordedStartedServiceForSuccess(t *testing.T) {
	fixture, coordinator, claim, source, _ := newGuidedWorkerFixture(t, true)
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err != nil {
		t.Fatal(err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	receipts, err := readGuidedReceipts(delivery)
	if err != nil || delivery.Phase != "succeeded" || len(receipts.Effects) != 4 || receipts.Effects[3].Effect.Kind != GuidedLaunchStart {
		t.Fatalf("launch completed without recorded create and start receipts: %v", err)
	}
}

func TestGuidedWorkerRejectsInsufficientSpaceBeforePayloadWrite(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, false)
	available := uint64(0)
	port.availableBytes = &available
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil {
		t.Fatal("insufficient capacity was accepted")
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery.Phase != "failed" || delivery.FailureCode != "insufficient_space" || port.prepareCalls != 0 || len(source.opened) != 0 {
		t.Fatal("insufficient capacity allowed a payload mutation")
	}
}

func TestGuidedWorkerRejectsUnownedContainerBeforeStart(t *testing.T) {
	_, coordinator, claim, source, port := newGuidedWorkerFixture(t, true)
	port.invalidContainer = true
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil {
		t.Fatal("unowned container start was accepted")
	}
	if port.startDispatches != 0 {
		t.Fatal("unowned container start was dispatched")
	}
}

func TestGuidedWorkerRevalidatesPreparedPayloadOnResume(t *testing.T) {
	_, coordinator, claim, _, port := newGuidedWorkerFixture(t, false)
	if _, err := coordinator.PrepareFirstWrite(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.PrepareFirstWrite(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	if port.prepareCalls != 2 || port.resumeCalls != 1 {
		t.Fatal("resumed payload was not verified against its durable identity")
	}
}

func TestGuidedWorkerUnknownPreparationNeverReplays(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, false)
	port.prepareErr = errors.New("prepare response lost")
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); !errors.Is(err, ErrGuidedDeliveryUnknown) {
		t.Fatalf("unknown prepare: %v", err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery.Phase != "unknown" || delivery.FailureCode != "dispatch_unknown" || delivery.PublishedAt != nil || port.prepareCalls != 1 || len(source.opened) != 0 {
		t.Fatal("unknown prepare was treated as a safe or published payload")
	}
	_ = coordinator.ExecuteClaim(context.Background(), claim, newRecoveryRepositoryContractSource(t, fixture.db, claim.JobID), "")
	if port.prepareCalls != 1 {
		t.Fatal("unknown prepare was replayed")
	}
}

func TestGuidedWorkerRequestDoesNotExposePrivatePaths(t *testing.T) {
	request := GuidedDeliveryRequest{RootLocator: "/private/root", Destination: "private/destination", Parent: "private", Name: "destination"}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	for _, rendered := range []string{string(encoded), fmt.Sprintf("%+v", request), fmt.Sprintf("%#v", request)} {
		if strings.Contains(rendered, "private") || strings.Contains(rendered, "destination") {
			t.Fatalf("request disclosed a private path: %s", rendered)
		}
	}
}

func TestGuidedInspectionPreservesConflict(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, false)
	port.inspectErr = GuidedDeliveryFailure{Code: "conflict"}
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil {
		t.Fatal("expected conflict")
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery.Phase != "failed" || delivery.FailureCode != "conflict" || port.prepareCalls != 0 {
		t.Fatalf("delivery=%+v prepare=%d", delivery, port.prepareCalls)
	}
}

func TestGuidedExpirySettlesDurableOutcomesWithoutRetry(t *testing.T) {
	for _, tc := range []struct {
		name                                      string
		queued, prepare, publish, start, checking bool
		expiredSource                             bool
		phase, code                               string
		jobState                                  JobState
	}{
		{"queued", true, false, false, false, false, false, "failed", "execution_timeout", JobStateFailed},
		{"prepare", false, true, false, false, false, false, "unknown", "dispatch_unknown", JobStateNeedsAttention},
		{"publish", false, false, true, false, false, false, "unknown", "dispatch_unknown", JobStateNeedsAttention},
		{"start", false, false, false, true, false, true, "unknown", "dispatch_unknown", JobStateNeedsAttention},
		{"checking", false, false, false, false, true, false, "failed", "execution_timeout", JobStateNeedsAttention},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, coordinator, claim, source, port := newGuidedWorkerFixtureState(t, tc.start || tc.checking, !tc.queued)
			if tc.queued {
				var lease model.RecoveryPointLease
				if err := fixture.db.Where("owner_id = ? AND holder_type = ?", claim.JobID, backupasset.LeaseHolderRecoveryJob).Take(&lease).Error; err != nil {
					t.Fatal(err)
				}
				fixture.now = lease.AbsoluteDeadline.Add(-time.Nanosecond)
				if err := coordinator.settleExpiredGuidedJob(context.Background(), claim.JobID); !errors.Is(err, errRecoveryWorkerClaimConflict) {
					t.Fatalf("settlement before deadline: %v", err)
				}
				fixture.now = lease.AbsoluteDeadline
			} else {
				port.expireOnPrepare, port.expireOnPublish, port.expireOnStart, port.expireOnChecking = tc.prepare, tc.publish, tc.start, tc.checking
				if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil {
					t.Fatal("deadline accepted")
				}
			}
			if tc.expiredSource {
				if err := fixture.db.Model(&model.RecoveryPointLease{}).Where("owner_id = ? AND holder_type = ?", claim.JobID, backupasset.LeaseHolderRecoveryJob).Update("status", backupasset.LeaseExpired).Error; err != nil {
					t.Fatal(err)
				}
				if err := fixture.db.Model(&model.BackupAssetRecoveryNodeLease{}).Where("job_id = ?", claim.JobID).
					Updates(map[string]any{"state": "expired", "released_at": fixture.now, "updated_at": fixture.now}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if _, found, err := coordinator.TakeoverExpired(context.Background(), "expiry-worker"); err != nil || found {
				t.Fatalf("takeover found=%v err=%v", found, err)
			}
			var job model.BackupAssetRecoveryJob
			var delivery model.BackupAssetRecoveryDelivery
			var node model.BackupAssetRecoveryNodeLease
			var lease model.RecoveryPointLease
			for _, query := range []struct {
				model any
				where string
				args  []any
			}{
				{&job, "id = ?", []any{claim.JobID}}, {&delivery, "job_id = ?", []any{claim.JobID}},
				{&node, "job_id = ?", []any{claim.JobID}}, {&lease, "owner_id = ? AND holder_type = ?", []any{claim.JobID, backupasset.LeaseHolderRecoveryJob}},
			} {
				if err := fixture.db.Where(query.where, query.args...).Take(query.model).Error; err != nil {
					t.Fatal(err)
				}
			}
			if delivery.Phase != tc.phase || delivery.FailureCode != tc.code || job.State != string(tc.jobState) ||
				(node.State != "released" && node.State != "expired") || lease.Status == string(backupasset.LeaseActive) {
				t.Fatalf("job=%s delivery=%s/%s node=%s lease=%s", job.State, delivery.Phase, delivery.FailureCode, node.State, lease.Status)
			}
			if job.FailureCategory != "guided_delivery_failed" {
				t.Fatalf("failure category=%q", job.FailureCategory)
			}
			if (tc.start || tc.checking) && (delivery.PublishedAt == nil || !validDigest(delivery.PublicationEvidenceDigest)) {
				t.Fatal("expiry erased known publication evidence")
			}
			before := port.publishCalls
			if _, found, err := coordinator.TakeoverExpired(context.Background(), "expiry-worker"); err != nil || found || port.publishCalls != before {
				t.Fatalf("replayed expired job: found=%v err=%v", found, err)
			}
		})
	}
}

func TestGuidedStartRejectsDifferentBindIdentity(t *testing.T) {
	create := GuidedLaunchEffectReceipt{Effect: GuidedLaunchEffect{Kind: GuidedLaunchCreateContainer, Service: "service"}, ResourceID: strings.Repeat("c", 64), BindIdentities: []recoverytarget.Identity{{Inode: 1, MountID: 2}}}
	start := GuidedLaunchEffect{Kind: GuidedLaunchStart, Service: "service", EffectID: strings.Repeat("4", 64), ContainerID: create.ResourceID, BindIdentities: []recoverytarget.Identity{{Inode: 3, MountID: 2}}}
	if guidedEffectHasLineage(start, []GuidedLaunchEffectReceipt{create}) {
		t.Fatal("accepted different mount identity")
	}
	start.BindIdentities = create.BindIdentities
	if !guidedEffectHasLineage(start, []GuidedLaunchEffectReceipt{create}) {
		t.Fatal("rejected matching mount identity")
	}
	if validGuidedBindIdentities(nil) || !validGuidedBindIdentities([]recoverytarget.Identity{}) {
		t.Fatal("missing bind evidence must differ from an explicitly empty bind list")
	}
}

func TestGuidedScopedWorkerRequestUsesFrozenParentAndLeaf(t *testing.T) {
	fixture, start, plan := scopedGuidedStartFixture(t)
	ctx := context.Background()
	intent, err := fixture.service.GuidedStartIntentDigest(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	var user model.User
	if err := fixture.db.First(&user, start.RequesterID).Error; err != nil {
		t.Fatal(err)
	}
	start.Proof, _, err = start.JWTManager.GenerateBoundStepUpToken(user, start.Session.JTI, intent)
	if err != nil {
		t.Fatal(err)
	}
	started, err := fixture.service.StartGuidedRecovery(ctx, start)
	if err != nil {
		t.Fatalf("start scoped recovery: %v", err)
	}
	var job model.BackupAssetRecoveryJob
	if err := fixture.db.Where("id = ?", started.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", job.ID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	claim := RecoveryWorkerClaim{AttemptID: strings.Repeat("c", 32), NodeLeaseID: strings.Repeat("d", 32), WorkerID: "worker", AttemptFence: 2, NodeFence: 3, TransitionRevision: 4}
	request, err := guidedRequestFor(ctx, fixture.db, plan, job, delivery, claim)
	if err != nil || !request.Direct || request.RootLocator != "/private/restore-parent" || request.Parent != "" || request.Name != "app" || request.ExpectedParent != (recoverytarget.Identity{Device: 9, Inode: 10, MountID: 11}) {
		t.Fatalf("scoped worker request = %+v, %v", request, err)
	}
	if request.JobID != job.ID || request.PlanID != plan.ID || request.PlanBindingDigest != plan.BindingDigest ||
		request.NodeID != plan.TargetNodeID || request.RootID != plan.TargetRootID || request.RootLocatorDigest != plan.RootLocatorDigest ||
		request.RootRevision != plan.RootRevision || request.IntentDigest != delivery.IntentDigest || request.LaunchManifestDigest != delivery.LaunchManifestDigest ||
		request.AttemptID != claim.AttemptID || request.NodeLeaseID != claim.NodeLeaseID || request.WorkerID != claim.WorkerID ||
		request.AttemptFence != claim.AttemptFence || request.NodeFence != claim.NodeFence || request.TransitionRevision != claim.TransitionRevision {
		t.Fatal("worker request does not match its durable plan, job, delivery, and claim")
	}
	permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error { return nil }}
	changed := request
	changed.ExpectedParent.Inode++
	if err := permit.Validate(context.Background(), changed); !errors.Is(err, ErrRecoveryWorkerFenceLost) {
		t.Fatalf("changed parent retained permit: %v", err)
	}
	delivery.EncryptedDestination = "another-app"
	if _, err := guidedRequestFor(context.Background(), fixture.db, plan, job, delivery, RecoveryWorkerClaim{}); !errors.Is(err, ErrRecoveryWorkerFenceLost) {
		t.Fatalf("switched worker destination: %v", err)
	}
}
