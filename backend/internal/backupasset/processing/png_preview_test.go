package processing

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/model"
)

type pngPreviewGateFake struct {
	coordinator  *Coordinator
	state        PNGPreviewState
	authorizeErr error
	verifyErr    error
	cancelErr    error
	onCancel     func()
	requests     []WorkRequest
	scanIDs      []string
	verifyCalls  int
	cancelCalls  int
}

func (f *pngPreviewGateFake) Authorize(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset) error {
	return f.authorizeErr
}
func (f *pngPreviewGateFake) State(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset) (PNGPreviewState, error) {
	return f.state, nil
}
func (f *pngPreviewGateFake) RequestWork(ctx context.Context, _ content.DeliveryActor, _ content.DeliverySession, _ content.AuthorizedAsset, request WorkRequest, scanID string) (WorkResult, error) {
	f.requests = append(f.requests, request)
	f.scanIDs = append(f.scanIDs, scanID)
	return f.coordinator.RequestWork(ctx, request)
}
func (f *pngPreviewGateFake) VerifyInterest(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset, string, string) error {
	return f.verifyErr
}
func (f *pngPreviewGateFake) VerifyJob(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset, string, string) (PNGPreviewState, error) {
	f.verifyCalls++
	return f.state, f.verifyErr
}
func (f *pngPreviewGateFake) Cancel(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset, string, string) error {
	f.cancelCalls++
	if f.onCancel != nil {
		f.onCancel()
	}
	return f.cancelErr
}

func newPNGPreviewFixture(t *testing.T) (*coordinatorHarness, *CapabilityService, content.AuthorizedAsset, content.DeliveryActor, content.DeliverySession, *pngPreviewGateFake) {
	t.Helper()
	harness := newCoordinatorHarness(t)
	asset := content.AuthorizedAsset{
		Ref: validWorkDescriptor().Source, CatalogGenerationID: validWorkDescriptor().CatalogGenerationID,
		Provider: backupasset.ProviderRsync, MutableRsync: true, ProviderCapabilityRevision: 1,
		SourceFingerprint: validWorkDescriptor().SourceFingerprint, FingerprintStrength: "none", Size: 277456, RangeProven: true,
	}
	service := newCapabilityServiceForTest(t, harness, asset)
	service.malwareSafety = func(context.Context, content.AuthorizedAsset) (MalwareSafetyDecision, error) {
		t.Fatal("mutable PNG called background malware path")
		return MalwareSafetyDecision{}, nil
	}
	registerCapabilityForTest(t, harness, productionCapabilityForTest(t, capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1))
	ad := productionCapabilityForTest(t, capabilityspec.CapabilityImageThumbnail, capabilityspec.ProfileRasterThumbnailV1)
	if err := harness.db.Create(&model.BackupAssetWorkerCapability{
		ID: strings.Repeat("5", 32), WorkerID: strings.Repeat("9", 32), Capability: ad.Capability,
		CapabilitySchema: ad.CapabilitySchema, PipelineFingerprint: ad.PipelineFingerprint, OutputProfile: ad.OutputProfile,
		InputModes: "stat,sequential,range", LimitsCanonical: []byte{1}, AdvertisementDigest: strings.Repeat("4", 64),
		HealthState: "ready", CreatedAt: harness.clock.Now(), UpdatedAt: harness.clock.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	actor := content.DeliveryActor{UserID: 7, Role: "operator"}
	session := content.DeliverySession{JTI: strings.Repeat("a", 32), UserID: actor.UserID, Role: actor.Role, ExpiresAt: harness.clock.Now().Add(time.Hour)}
	gate := &pngPreviewGateFake{coordinator: harness.coordinator, state: PNGPreviewState{ScanStatus: capabilityspec.ScanNotScanned}}
	service.pngPreviewGate = gate
	return harness, service, asset, actor, session, gate
}

func TestPNGPreviewScanContinuationAndSessionIsolation(t *testing.T) {
	h, service, asset, actor, session, gate := newPNGPreviewFixture(t)
	ctx := context.Background()
	state, err := service.State(ctx, PreviewStateRequest{Actor: actor, Session: session, Ref: asset.Ref})
	if err != nil || state.Representations[0].State != ProcessingProductNative || state.Representations[0].ScanStatus != "not_scanned" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	req := PreviewJobRequest{Actor: actor, Session: session, Ref: asset.Ref, Representation: PreviewThumbnail}
	scan, err := service.RequestPreview(ctx, req)
	if err != nil || scan.State != ProcessingProductQueued || scan.Capability != capabilityspec.CapabilityMalwareScan {
		t.Fatalf("scan=%+v err=%v", scan, err)
	}
	lookup := PreviewJobLookup{Actor: actor, Session: session, Ref: asset.Ref, JobID: scan.JobID}
	other := lookup
	other.Session.JTI = strings.Repeat("b", 32)
	if _, err := service.PollPreview(ctx, other); !errors.Is(err, ErrProcessingHandleNotFound) {
		t.Fatalf("other session poll: %v", err)
	}
	queued, err := service.PollPreview(ctx, lookup)
	if err != nil || queued.State != ProcessingProductQueued || gate.verifyCalls != 0 {
		t.Fatalf("queued=%+v err=%v", queued, err)
	}
	var interest model.BackupAssetProcessingInterest
	if err := h.db.First(&interest, "id = ?", scan.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", interest.JobID).Updates(map[string]any{"state": string(ProcessingSucceeded), "is_current": false, "transition_revision": 2}).Error; err != nil {
		t.Fatal(err)
	}
	gate.state.ScanStatus = capabilityspec.ScanNoFinding
	gate.verifyErr = errors.New("evidence changed")
	if _, err := service.PollPreview(ctx, lookup); err == nil {
		t.Fatal("unverified scan succeeded")
	}
	gate.verifyErr = nil
	done, err := service.PollPreview(ctx, lookup)
	if err != nil || done.State != ProcessingProductNative || done.ScanStatus != "no_finding" || done.JobID != scan.JobID {
		t.Fatalf("done=%+v err=%v", done, err)
	}
	req.ScanInterestID = scan.JobID
	thumb, err := service.RequestPreview(ctx, req)
	if err != nil || thumb.State != ProcessingProductQueued || thumb.Capability != capabilityspec.CapabilityImageThumbnail || gate.scanIDs[len(gate.scanIDs)-1] != scan.JobID {
		t.Fatalf("thumbnail=%+v err=%v", thumb, err)
	}
	if thumb.JobID == scan.JobID {
		t.Fatal("thumbnail reused scan interest")
	}
	gate.state.ThumbnailReady = true
	req.ScanInterestID = strings.Repeat("e", 32)
	if _, err := service.RequestPreview(ctx, req); !errors.Is(err, ErrProcessingHandleNotFound) {
		t.Fatalf("forged completed scan accepted: %v", err)
	}
	req.ScanInterestID = scan.JobID
	derived, err := service.RequestPreview(ctx, req)
	if err != nil || derived.State != ProcessingProductDerived || derived.ScanStatus != "no_finding" {
		t.Fatalf("verified existing thumbnail=%+v err=%v", derived, err)
	}
}

func TestPNGPreviewOwnerKeyUsesNonSensitivePNGNamespace(t *testing.T) {
	_, service, asset, actor, session, gate := newPNGPreviewFixture(t)
	_, err := service.RequestPreview(context.Background(), PreviewJobRequest{Actor: actor, Session: session, Ref: asset.Ref, Representation: PreviewThumbnail})
	if err != nil {
		t.Fatal(err)
	}
	key := gate.requests[0].Interest.OwnerKey
	if !strings.HasPrefix(key, "workspace:png:") || !validOwnerKey(key) || strings.Contains(key, session.JTI) || key != pngOwnerKey(actor, session) {
		t.Fatalf("invalid PNG owner key: %q", key)
	}
	other := session
	other.JTI = strings.Repeat("b", 32)
	if key == pngOwnerKey(actor, other) {
		t.Fatal("different sessions share an owner key")
	}
}

type failingPNGRemoveCoordinator struct {
	capabilityCoordinator
	err error
}

func (c *failingPNGRemoveCoordinator) RemoveInterest(ctx context.Context, jobID string, kind InterestOwnerKind, key string, reason InterestRemovedReason) error {
	if c.err != nil {
		return c.err
	}
	return c.capabilityCoordinator.RemoveInterest(ctx, jobID, kind, key, reason)
}

func TestPNGPreviewCancelRetriesAfterPersistenceFailure(t *testing.T) {
	h, service, asset, actor, session, gate := newPNGPreviewFixture(t)
	ctx := context.Background()
	created, err := service.RequestPreview(ctx, PreviewJobRequest{Actor: actor, Session: session, Ref: asset.Ref, Representation: PreviewThumbnail})
	if err != nil {
		t.Fatal(err)
	}
	lookup := PreviewJobLookup{Actor: actor, Session: session, Ref: asset.Ref, JobID: created.JobID}
	failure := errors.New("persistence unavailable")
	coordinator := &failingPNGRemoveCoordinator{capabilityCoordinator: service.coordinator, err: failure}
	service.coordinator = coordinator
	if err := service.CancelPreview(ctx, lookup); !errors.Is(err, failure) {
		t.Fatalf("cancel error = %v", err)
	}
	var interest model.BackupAssetProcessingInterest
	if err := h.db.First(&interest, "id = ?", created.JobID).Error; err != nil || !interest.Active || gate.cancelCalls != 0 {
		t.Fatalf("failed removal: interest=%+v gate calls=%d err=%v", interest, gate.cancelCalls, err)
	}
	gate.onCancel = func() {
		if err := h.db.First(&interest, "id = ?", created.JobID).Error; err != nil || interest.Active || interest.RemovedReason != string(InterestRemovedCanceled) {
			t.Fatalf("gate cleanup preceded persisted removal: interest=%+v err=%v", interest, err)
		}
	}
	coordinator.err = nil
	if err := service.CancelPreview(ctx, lookup); err != nil || gate.cancelCalls != 1 {
		t.Fatalf("retry error=%v gate calls=%d", err, gate.cancelCalls)
	}
}

func TestPNGPreviewCancelPreservesOtherSessionInterest(t *testing.T) {
	h, service, asset, actor, session, _ := newPNGPreviewFixture(t)
	ctx := context.Background()
	request := PreviewJobRequest{Actor: actor, Session: session, Ref: asset.Ref, Representation: PreviewThumbnail}
	first, err := service.RequestPreview(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Session.JTI = strings.Repeat("b", 32)
	second, err := service.RequestPreview(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	var a, b model.BackupAssetProcessingInterest
	if err := h.db.First(&a, "id = ?", first.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.First(&b, "id = ?", second.JobID).Error; err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID || a.JobID != b.JobID {
		t.Fatalf("shared job interests: %+v %+v", a, b)
	}
	if err := service.CancelPreview(ctx, PreviewJobLookup{Actor: actor, Session: session, Ref: asset.Ref, JobID: first.JobID}); err != nil {
		t.Fatal(err)
	}
	if err := h.db.First(&b, "id = ?", second.JobID).Error; err != nil || !b.Active {
		t.Fatalf("other interest lost: %+v err=%v", b, err)
	}
	result, err := service.PollPreview(ctx, PreviewJobLookup{Actor: actor, Session: request.Session, Ref: asset.Ref, JobID: second.JobID})
	if err != nil || result.State != ProcessingProductQueued {
		t.Fatalf("other session poll=%+v err=%v", result, err)
	}
}

func TestPNGPreviewRequiresBoundLiveSession(t *testing.T) {
	h, service, asset, actor, session, gate := newPNGPreviewFixture(t)
	for _, mutate := range []func(*content.DeliverySession){
		func(s *content.DeliverySession) { s.JTI = "" },
		func(s *content.DeliverySession) { s.UserID++ },
		func(s *content.DeliverySession) { s.Role = "admin" },
		func(s *content.DeliverySession) { s.ExpiresAt = h.clock.Now() },
	} {
		invalid := session
		mutate(&invalid)
		_, err := service.RequestPreview(context.Background(), PreviewJobRequest{Actor: actor, Session: invalid, Ref: asset.Ref, Representation: PreviewThumbnail})
		if !errors.Is(err, ErrProcessingHandleNotFound) {
			t.Fatalf("invalid session accepted: %v", err)
		}
	}
	if len(gate.requests) != 0 {
		t.Fatalf("invalid session created work: %+v", gate.requests)
	}
}

func TestPNGPreviewStateRequiresConsistentEvidence(t *testing.T) {
	_, service, asset, actor, session, gate := newPNGPreviewFixture(t)
	ctx := context.Background()
	request := PreviewStateRequest{Actor: actor, Session: session, Ref: asset.Ref}
	gate.state.ScanStatus = capabilityspec.ScanStale
	state, err := service.State(ctx, request)
	if err != nil || state.Representations[0].State != ProcessingProductNative || state.Representations[0].ScanStatus != "stale" {
		t.Fatalf("stale state=%+v err=%v", state, err)
	}
	gate.state.ScanStatus = capabilityspec.ScanFinding
	state, err = service.State(ctx, request)
	if err != nil || state.Representations[0].State != ProcessingProductUnsupported || state.Representations[0].ScanStatus != "finding" {
		t.Fatalf("finding state=%+v err=%v", state, err)
	}
	gate.state.ThumbnailReady = true
	if _, err := service.State(ctx, request); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("inconsistent evidence accepted: %v", err)
	}
	if len(gate.requests) != 0 {
		t.Fatalf("state created work: %+v", gate.requests)
	}
}

func TestPNGPreviewAuthorizationAndCancellation(t *testing.T) {
	h, service, asset, actor, session, gate := newPNGPreviewFixture(t)
	ctx := context.Background()
	gate.authorizeErr = ErrProcessingHandleNotFound
	state, err := service.State(ctx, PreviewStateRequest{Actor: actor, Session: session, Ref: asset.Ref})
	if err != nil || state.Representations[0].State != ProcessingProductUnsupported || len(gate.requests) != 0 {
		t.Fatalf("ungranted state=%+v err=%v", state, err)
	}
	gate.authorizeErr = nil
	request := PreviewJobRequest{Actor: actor, Session: session, Ref: asset.Ref, Representation: PreviewThumbnail}
	created, err := service.RequestPreview(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	lookup := PreviewJobLookup{Actor: actor, Session: session, Ref: asset.Ref, JobID: created.JobID}
	gate.cancelErr = errors.New("binding unavailable")
	if err := service.CancelPreview(ctx, lookup); err == nil {
		t.Fatal("cancel ignored gate failure")
	}
	var interest model.BackupAssetProcessingInterest
	if err := h.db.First(&interest, "id = ?", created.JobID).Error; err != nil || interest.Active || interest.RemovedReason != string(InterestRemovedCanceled) {
		t.Fatalf("gate failure left active interest: %+v %v", interest, err)
	}
	if _, err := service.PollPreview(ctx, lookup); !errors.Is(err, ErrProcessingHandleNotFound) {
		t.Fatalf("canceled poll: %v", err)
	}
}
