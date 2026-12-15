package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
)

func TestGuidedProgressObservationsAreAttemptScoped(t *testing.T) {
	registry := NewGuidedProgressRegistry()
	claim := RecoveryWorkerClaim{JobID: "job", AttemptID: "one", AbsoluteDeadline: time.Now().Add(time.Hour)}
	ctx, finish := beginGuidedProgress(WithGuidedProgressRegistry(context.Background(), registry), claim, time.Now())
	defer finish()
	guidedItem(ctx, 1, 10)
	guidedStage(ctx, "verifying")
	guidedVerified(ctx, 12)
	guidedVerified(ctx, 7)
	guidedOperation(ctx, "check", true)
	at := time.Now().UTC()
	registry.Heartbeat(claim.JobID, "old", at)
	if registry.Snapshot(claim.JobID).HeartbeatAt != nil {
		t.Fatal("stale attempt updated heartbeat")
	}
	beforeHeartbeat := registry.Snapshot(claim.JobID).UpdatedAt
	registry.Heartbeat(claim.JobID, claim.AttemptID, at)
	progress := registry.Snapshot(claim.JobID)
	if !progress.UpdatedAt.Equal(beforeHeartbeat) {
		t.Fatal("heartbeat hid the last progress time")
	}
	if progress.HeartbeatAt == nil || !progress.HeartbeatAt.Equal(at) || progress.VerifiedBytes == nil || *progress.VerifiedBytes != 19 || progress.Checks == nil || *progress.Checks != 1 || len(progress.Events) != 2 {
		t.Fatalf("unexpected observation: %+v", progress)
	}
	progress.Events[0].Stage = "changed"
	if registry.Snapshot(claim.JobID).Events[0].Stage != "preparing" {
		t.Fatal("snapshot modified registry")
	}
}

func TestGuidedProgressKeepsNewestBoundedEvents(t *testing.T) {
	registry := NewGuidedProgressRegistry()
	claim := RecoveryWorkerClaim{JobID: "job", AttemptID: "attempt", AbsoluteDeadline: time.Now().Add(time.Hour)}
	ctx, finish := beginGuidedProgress(WithGuidedProgressRegistry(context.Background(), registry), claim, time.Now())
	defer finish()
	for index := range 151 {
		stage := "verifying"
		if index%2 != 0 {
			stage = "uploading"
		}
		guidedStage(ctx, stage)
	}
	progress := registry.Snapshot(claim.JobID)
	if len(progress.Events) != guidedProgressEventLimit || progress.Events[len(progress.Events)-1].Stage != "verifying" || progress.Stage != "verifying" {
		t.Fatalf("newest stages not retained: %+v", progress)
	}
	for i := 1; i < len(progress.Events); i++ {
		if progress.Events[i].At.Before(progress.Events[i-1].At) {
			t.Fatal("events are not chronological")
		}
	}
}

type unavailableAfterInspection struct {
	GuidedDeliveryPort
	coordinator *WorkerCoordinator
}

func (port unavailableAfterInspection) Inspect(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest) (GuidedDeliveryInspection, error) {
	inspection, err := port.GuidedDeliveryPort.Inspect(ctx, permit, request)
	port.coordinator.liveRevalidator = nil
	return inspection, err
}

func TestGuidedFailureSettlementDoesNotReobserveTarget(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, false)
	port.inspectErr = GuidedDeliveryFailure{Code: "conflict"}
	coordinator.guidedDelivery = unavailableAfterInspection{GuidedDeliveryPort: port, coordinator: coordinator}
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil {
		t.Fatal("expected inspection failure")
	}
	var job model.BackupAssetRecoveryJob
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("id = ?", claim.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if job.State != string(JobStateNeedsAttention) || delivery.Phase != "failed" || delivery.FailureCode != "conflict" {
		t.Fatalf("failure was not settled without target observation: %s %s/%s", job.State, delivery.Phase, delivery.FailureCode)
	}
}

func TestGuidedExpiryIgnoresLateAttemptProgress(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, true)
	port.expireOnChecking = true
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil {
		t.Fatal("expired checking accepted")
	}
	registry := NewGuidedProgressRegistry()
	oldClaim := claim
	oldClaim.AttemptID = "old-attempt"
	oldCtx, finishOld := beginGuidedProgress(WithGuidedProgressRegistry(context.Background(), registry), oldClaim, fixture.now)
	defer finishOld()
	guidedStage(oldCtx, "verifying")
	currentCtx, finishCurrent := beginGuidedProgress(WithGuidedProgressRegistry(context.Background(), registry), claim, fixture.now)
	defer finishCurrent()
	guidedStage(currentCtx, "checking")
	if err := coordinator.settleExpiredGuidedJob(oldCtx, claim.JobID); err != nil {
		t.Fatalf("settlement failed: %v", err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	progress := GuidedReceiptProgress(delivery)
	if progress == nil || progress.Stage != "checking" {
		t.Fatalf("stale attempt overwrote progress: %+v", progress)
	}
}

func TestGuidedCheckingSettlementUsesDurableDeadline(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, true)
	port.expireOnChecking = true
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil {
		t.Fatal("expired checking accepted")
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery.Phase != "checking" {
		t.Fatalf("phase = %s", delivery.Phase)
	}
	checkingStart := delivery.UpdatedAt.UTC()
	if !checkingStart.Add(guidedReadinessTimeout + guidedReadinessSettlementGrace).Before(claim.AbsoluteDeadline) {
		t.Fatal("fixture does not leave a checking window")
	}
	for _, elapsed := range []time.Duration{60 * time.Second, 120 * time.Second, 140*time.Second - time.Nanosecond} {
		fixture.now = checkingStart.Add(elapsed)
		if err := coordinator.SettleExpiredGuidedJobs(context.Background()); err != nil {
			t.Fatalf("scan at %s: %v", elapsed, err)
		}
		if err := coordinator.settleExpiredGuidedJob(context.Background(), claim.JobID); !errors.Is(err, errRecoveryWorkerClaimConflict) {
			t.Fatalf("premature settlement at %s: %v", elapsed, err)
		}
		if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
			t.Fatal(err)
		}
		if delivery.Phase != "checking" {
			t.Fatalf("scan settled at %s: %s", elapsed, delivery.Phase)
		}
	}
	fixture.now = checkingStart.Add(140 * time.Second)
	if err := coordinator.SettleExpiredGuidedJobs(context.Background()); err != nil {
		t.Fatalf("checking settlement scan: %v", err)
	}
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery.Phase != "failed" || delivery.FailureCode != "readiness_timeout" || delivery.PublishedAt == nil {
		t.Fatalf("settlement erased evidence or used wrong failure: %+v", delivery)
	}
}

func TestGuidedCheckingAbsoluteDeadlinePrecedesGrace(t *testing.T) {
	fixture, coordinator, claim, source, port := newGuidedWorkerFixture(t, true)
	port.expireOnChecking = true
	if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil {
		t.Fatal("expired checking accepted")
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	// Model an absolute deadline reached during the checking window, before
	// its normal maintenance grace expires.
	if err := fixture.db.Model(&model.BackupAssetRecoveryDelivery{}).Where("job_id = ?", claim.JobID).
		Update("updated_at", claim.AbsoluteDeadline.Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	fixture.now = claim.AbsoluteDeadline
	if err := coordinator.SettleExpiredGuidedJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery.Phase != "failed" || delivery.FailureCode != "execution_timeout" || delivery.PublishedAt == nil || port.startDispatches != 1 {
		t.Fatalf("absolute deadline settlement: phase=%s code=%s starts=%d", delivery.Phase, delivery.FailureCode, port.startDispatches)
	}
}

func TestGuidedComposeReceiptPrecedesReadiness(t *testing.T) {
	request, _, inspection, payload, items := guidedTestValues()
	request.Management = "compose"
	permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error { return nil }}
	publication := GuidedPublicationReceipt{Identity: payload.Identity, ItemCount: 2, LogicalBytes: 4}
	id := strings.Repeat("c", 64)
	metadata := &recoverytarget.LaunchServiceMetadata{Image: "example/app:1", Restart: "unless-stopped", Ports: []recoverytarget.LaunchPort{{HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}}, Mounts: []recoverytarget.LaunchMount{{Source: "data", Target: "/data"}}}
	running := true
	evidence := recoverytarget.LaunchServiceEvidence{Service: "app", ContainerID: id, ImageID: "sha256:" + strings.Repeat("a", 64), NetworkID: strings.Repeat("b", 64), Metadata: metadata, Started: &running}
	confirmed := false
	helper := &guidedTestHelper{run: func(_ context.Context, wire recoverytarget.Request) (recoverytarget.Response, error) {
		response := guidedTestResponse(recoverytarget.Ready)
		response.Launch = &recoverytarget.LaunchResult{Status: recoverydocker.OK}
		switch wire.Launch.Action {
		case "describe":
			response.Launch.Services = []string{"app"}
		case "compose_up":
			response.Launch.ProjectName = "xirang-" + request.JobID
			response.Launch.ServicesEvidence = []recoverytarget.LaunchServiceEvidence{evidence}
		case "recheck":
			if !confirmed || wire.Launch.ContainerID != id || wire.Launch.ImageID != evidence.ImageID || wire.Launch.NetworkID != evidence.NetworkID || wire.Launch.Ports == nil || len(*wire.Launch.Ports) != 1 || (*wire.Launch.Ports)[0] != metadata.Ports[0] {
				t.Fatal("check did not use confirmed compose evidence")
			}
			response.Launch.Status, response.Launch.ObjectID, response.Launch.Ready = recoverydocker.Running, id, true
		default:
			t.Fatalf("unexpected action %q", wire.Launch.Action)
		}
		return response, nil
	}}
	callbacks := GuidedLaunchCallbacks{
		BeginEffect: func(_ context.Context, effect GuidedLaunchEffect) error {
			if effect.Kind != GuidedLaunchComposeUp {
				t.Fatal("wrong effect")
			}
			return nil
		},
		RecordReceipt: func(_ context.Context, receipt GuidedLaunchEffectReceipt) error {
			if !validGuidedComposeReceipt(receipt, request.JobID) {
				t.Fatal("invalid receipt")
			}
			confirmed = true
			return nil
		},
		BeginChecking: func(context.Context) (time.Time, error) {
			if !confirmed {
				t.Fatal("checking before receipt")
			}
			return time.Now().Add(guidedReadinessTimeout), nil
		},
	}
	outcome, err := guidedTestTransport(helper).Launch(context.Background(), permit, request, inspection, publication, items, callbacks)
	if err != nil || len(outcome.Services) != 1 || !outcome.Services[0].Ready {
		t.Fatalf("compose launch: %v", err)
	}
}

func TestGuidedComposeLostReplyLeavesUnconfirmedEffect(t *testing.T) {
	request, _, inspection, payload, items := guidedTestValues()
	request.Management = "compose"
	permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error { return nil }}
	publication := GuidedPublicationReceipt{Identity: payload.Identity, ItemCount: 2, LogicalBytes: 4}
	var pending bool
	helper := &guidedTestHelper{run: func(_ context.Context, wire recoverytarget.Request) (recoverytarget.Response, error) {
		if wire.Launch.Action == "compose_up" {
			if !pending {
				t.Fatal("compose dispatched before durable intent")
			}
			return recoverytarget.Response{}, recoveryhelpertransport.ErrUnknown
		}
		response := guidedTestResponse(recoverytarget.Ready)
		response.Launch = &recoverytarget.LaunchResult{Status: recoverydocker.OK, Services: []string{"app"}}
		return response, nil
	}}
	callbacks := GuidedLaunchCallbacks{
		BeginEffect: func(_ context.Context, effect GuidedLaunchEffect) error {
			pending = effect.Kind == GuidedLaunchComposeUp
			return nil
		},
		RecordReceipt: func(context.Context, GuidedLaunchEffectReceipt) error {
			t.Fatal("lost reply produced a receipt")
			return nil
		},
		BeginChecking: func(context.Context) (time.Time, error) {
			t.Fatal("checked after unknown dispatch")
			return time.Time{}, nil
		},
	}
	_, err := guidedTestTransport(helper).Launch(context.Background(), permit, request, inspection, publication, items, callbacks)
	if !errors.Is(err, ErrGuidedDeliveryUnknown) || !pending || len(helper.requests) != 2 {
		t.Fatalf("lost reply classification: %v", err)
	}
}

func TestGuidedReceiptServiceProjectsOnlyValidatedMetadata(t *testing.T) {
	metadata := &recoverytarget.LaunchServiceMetadata{Image: "example/app:1", Restart: "unless-stopped", Ports: []recoverytarget.LaunchPort{{HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}}, Mounts: []recoverytarget.LaunchMount{{Source: "data", Target: "/data"}}}
	service := guidedReceiptService("app", "container", metadata)
	if service.Image != metadata.Image || service.Restart != metadata.Restart || len(service.Ports) != 1 || service.Ports[0].HostPort != 8080 || len(service.Mounts) != 1 || service.Mounts[0].Source != "data" {
		t.Fatalf("missing confirmed service details: %+v", service)
	}
	metadata.Ports = nil
	service = guidedReceiptService("app", "container", metadata)
	if service.Image != "" || len(service.Ports) != 0 || len(service.Mounts) != 0 {
		t.Fatal("partial metadata was projected")
	}
}

func TestGuidedStartupRequiresEveryService(t *testing.T) {
	id1, id2 := strings.Repeat("a", 64), strings.Repeat("b", 64)
	binds := []recoverytarget.Identity{}
	yes, no := true, false
	create := func(name, id string) GuidedLaunchEffectReceipt {
		return GuidedLaunchEffectReceipt{Effect: GuidedLaunchEffect{Kind: GuidedLaunchCreateContainer, Service: name}, ResourceID: id, BindIdentities: binds}
	}
	start := func(name, id string, running *bool) GuidedLaunchEffectReceipt {
		return GuidedLaunchEffectReceipt{Effect: GuidedLaunchEffect{Kind: GuidedLaunchStart, Service: name, EffectID: framedDigest("test", name), ContainerID: id, BindIdentities: binds}, ResourceID: id, Started: running}
	}
	delivery := model.BackupAssetRecoveryDelivery{Phase: "failed"}
	receipts := guidedReceipts{Effects: []GuidedLaunchEffectReceipt{create("alpha", id1), create("beta", id2), start("alpha", id1, &yes)}}
	started, services, _ := guidedStartedFacts(delivery, receipts)
	if started != nil || len(services) != 1 {
		t.Fatal("partial start treated as a complete group")
	}
	receipts.Effects = append(receipts.Effects, start("beta", id2, &no))
	started, services, _ = guidedStartedFacts(delivery, receipts)
	if started == nil || *started || len(services) != 1 {
		t.Fatal("stopped service treated as started")
	}
	receipts.Effects[3].Started = &yes
	started, _, _ = guidedStartedFacts(delivery, receipts)
	if started == nil || !*started {
		t.Fatal("confirmed group not reported")
	}
	receipts.Effects[3].Started = nil
	started, _, _ = guidedStartedFacts(delivery, receipts)
	if started != nil {
		t.Fatal("legacy failure was guessed successful")
	}
	delivery.Phase = "checking"
	started, _, _ = guidedStartedFacts(delivery, receipts)
	if started == nil || !*started {
		t.Fatal("legacy checking did not confirm start")
	}
}

func TestGuidedEngineNotRunningIsRecordedBeforeFailure(t *testing.T) {
	request, permit, inspection, payload, items := guidedTestValues()
	publication := GuidedPublicationReceipt{Identity: payload.Identity, ItemCount: 2, LogicalBytes: 4}
	image, network, container := "sha256:"+strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	helper := &guidedTestHelper{run: func(_ context.Context, wire recoverytarget.Request) (recoverytarget.Response, error) {
		response := guidedTestResponse(recoverytarget.Ready)
		response.Launch = &recoverytarget.LaunchResult{Status: recoverydocker.OK}
		switch wire.Launch.Action {
		case "describe":
			response.Launch.Services = []string{"app"}
		case "resolve_image":
			response.Launch.ObjectID = image
		case "create_network":
			response.Launch.ObjectID = network
		case "create_container":
			response.Launch.ObjectID = container
			binds := []recoverytarget.Identity{}
			response.Launch.BindIdentities = &binds
		case "start":
			response.Launch.Status, response.Launch.ObjectID = recoverydocker.NotRunning, container
		default:
			t.Fatalf("unexpected action %q", wire.Launch.Action)
		}
		return response, nil
	}}
	var observed *bool
	callbacks := GuidedLaunchCallbacks{
		BeginEffect: func(context.Context, GuidedLaunchEffect) error { return nil },
		RecordReceipt: func(_ context.Context, receipt GuidedLaunchEffectReceipt) error {
			if receipt.Effect.Kind == GuidedLaunchStart {
				observed = receipt.Started
			}
			return nil
		},
		BeginChecking: func(context.Context) (time.Time, error) {
			t.Fatal("checking began for a stopped container")
			return time.Time{}, nil
		},
	}
	_, err := guidedTestTransport(helper).Launch(context.Background(), permit, request, inspection, publication, items, callbacks)
	code, unknown := guidedFailureCode(err)
	if code != "launch_failed" || unknown || observed == nil || *observed {
		t.Fatalf("stopped startup result: %v, observed=%v", err, observed)
	}
}

func TestGuidedComposeStartedRequiresCompleteRunningEvidence(t *testing.T) {
	yes, no := true, false
	jobID := strings.Repeat("1", 32)
	delivery := model.BackupAssetRecoveryDelivery{JobID: jobID, Phase: "failed"}
	receipt := GuidedLaunchEffectReceipt{Effect: GuidedLaunchEffect{Kind: GuidedLaunchComposeUp, EffectID: strings.Repeat("a", 64)}, ProjectName: "xirang-" + jobID,
		ServicesEvidence: []recoverytarget.LaunchServiceEvidence{
			{Service: "alpha", ContainerID: strings.Repeat("a", 64), ImageID: "sha256:" + strings.Repeat("c", 64), NetworkID: strings.Repeat("d", 64), Started: &yes},
			{Service: "beta", ContainerID: strings.Repeat("b", 64), ImageID: "sha256:" + strings.Repeat("c", 64), NetworkID: strings.Repeat("d", 64), Started: &no},
		}}
	receipts := guidedReceipts{Effects: []GuidedLaunchEffectReceipt{receipt}}
	started, services, _ := guidedStartedFacts(delivery, receipts)
	if started == nil || *started || len(services) != 1 {
		t.Fatal("stopped compose service projected as started")
	}
	receipts.Effects[0].ServicesEvidence[1].Started = nil
	started, _, _ = guidedStartedFacts(delivery, receipts)
	if started != nil {
		t.Fatal("unknown compose state projected as started")
	}
	delivery.Phase = "checking"
	started, _, _ = guidedStartedFacts(delivery, receipts)
	if started == nil || !*started {
		t.Fatal("legacy compose checking was not honored")
	}
	receipts.Effects[0].ServicesEvidence[1].Started = &no
	started, _, _ = guidedStartedFacts(delivery, receipts)
	if started == nil || *started {
		t.Fatal("checking overrode explicit stopped state")
	}
}

func TestGuidedReceiptSummaryRequiresConfirmedStart(t *testing.T) {
	receipts := guidedReceipts{Version: 1, IntentDigest: "intent"}
	encode := func() model.BackupAssetRecoveryDelivery {
		data, err := json.Marshal(receipts)
		if err != nil {
			t.Fatal(err)
		}
		return model.BackupAssetRecoveryDelivery{IntentDigest: "intent", EncryptedExecutionReceipts: string(data), Phase: "checking"}
	}
	if facts := GuidedReceiptSummary(encode()); facts == nil || facts.AppStarted != nil {
		t.Fatal("unconfirmed start projected")
	}
	id := strings.Repeat("a", 64)
	binds := []recoverytarget.Identity{}
	receipts.Effects = []GuidedLaunchEffectReceipt{
		{Effect: GuidedLaunchEffect{Kind: GuidedLaunchCreateContainer, Service: "app"}, ResourceID: id, BindIdentities: binds},
		{Effect: GuidedLaunchEffect{Kind: GuidedLaunchStart, Service: "app", EffectID: strings.Repeat("b", 64), ContainerID: id, BindIdentities: binds}, ResourceID: id},
	}
	if facts := GuidedReceiptSummary(encode()); facts == nil || facts.AppStarted != nil {
		t.Fatal("legacy checking without a start status projected as started")
	}
	receipts.Effects[1].Started = new(true)
	if facts := GuidedReceiptSummary(encode()); facts == nil || facts.AppStarted == nil || !*facts.AppStarted {
		t.Fatal("confirmed start missing")
	}
}
