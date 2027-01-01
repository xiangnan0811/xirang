package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/model"
)

// A mutable directory has no durable entry digest. Never infer one from its
// work key, reuse unobserved publications, or change the Catalog fingerprint.
type pngSource struct {
	Ref                     backupasset.AssetRef
	Generation, Fingerprint string
	Revision, Size          int64
	Digest                  [sha256.Size]byte
}

func pngIdentity(a content.AuthorizedAsset, digest [sha256.Size]byte) pngSource {
	return pngSource{a.Ref, a.CatalogGenerationID, a.SourceFingerprint, a.ProviderCapabilityRevision, a.Size, digest}
}

type pngJob struct {
	source                   pngSource
	id, capability, pipeline string
	attempt                  string // only set after the complete, digest-matched worker input closed successfully
	artifact                 string // set only when the broker has rehashed the live source
	expires                  time.Time
}

type pngInterest struct {
	jobID, session string
	user           uint
}

type pngPreviewGate struct {
	runtime   *managedProcessingRuntime
	broker    *content.Broker
	mu        sync.Mutex
	jobs      map[string]*pngJob
	interests map[string]pngInterest
}

func newPNGPreviewGate(r *managedProcessingRuntime) *pngPreviewGate {
	return &pngPreviewGate{runtime: r, jobs: make(map[string]*pngJob), interests: make(map[string]pngInterest)}
}

func (g *pngPreviewGate) pruneLocked() {
	now := g.runtime.now()
	for id, job := range g.jobs {
		if !now.Before(job.expires) {
			delete(g.jobs, id)
		}
	}
	for id, interest := range g.interests {
		if g.jobs[interest.jobID] == nil {
			delete(g.interests, id)
		}
	}
}

func (g *pngPreviewGate) Authorize(ctx context.Context, actor content.DeliveryActor, s content.DeliverySession, a content.AuthorizedAsset) error {
	profile, _ := capabilityspec.Lookup(capabilityspec.CapabilityImageThumbnail, capabilityspec.ProfileRasterThumbnailV1, false)
	if g == nil || g.broker == nil || !a.MutableRsync || a.Provider != backupasset.ProviderRsync || !a.RangeProven ||
		a.MediaType != "" || a.Size < 8 || a.Size > profile.Limits.MaxInputBytes || a.EntryFingerprint != "" || a.FingerprintStrength != "none" {
		return processing.ErrProcessingHandleNotFound
	}
	_, err := g.source(ctx, actor, s, a)
	return err
}

func (g *pngPreviewGate) source(ctx context.Context, actor content.DeliveryActor, s content.DeliverySession, a content.AuthorizedAsset) (pngSource, error) {
	digest, err := g.broker.PNGReceipt(ctx, actor, s, a)
	if err != nil {
		return pngSource{}, processing.ErrProcessingHandleNotFound
	}
	return pngIdentity(a, digest), nil
}

func (g *pngPreviewGate) State(ctx context.Context, actor content.DeliveryActor, s content.DeliverySession, a content.AuthorizedAsset) (processing.PNGPreviewState, error) {
	src, err := g.source(ctx, actor, s, a)
	if err != nil {
		return processing.PNGPreviewState{}, err
	}
	state, _, err := g.lookup(ctx, a, src, "", "")
	return state, err
}

func (g *pngPreviewGate) RequestWork(ctx context.Context, actor content.DeliveryActor, s content.DeliverySession, a content.AuthorizedAsset, req processing.WorkRequest, scanID string) (processing.WorkResult, error) {
	var zero processing.WorkResult
	digest, err := g.broker.PNGSourceDigest(ctx, actor, s, a)
	if err != nil {
		return zero, processing.ErrProcessingHandleNotFound
	}
	src := pngIdentity(a, digest)
	d := req.Descriptor
	if d.Source != src.Ref || d.CatalogGenerationID != src.Generation || d.SourceFingerprint != src.Fingerprint || d.EntryFingerprint != "" || d.ProviderCapabilityRevision != src.Revision || d.SecurityPolicyRevision != processingSecurityPolicyRevision || req.Interest.PriorityClass != processing.PriorityInteractive || req.Interest.OwnerKind != processing.InterestWorkspace {
		return zero, processing.ErrInvalidContract
	}
	var scanJob string
	if scanID != "" {
		g.mu.Lock()
		interest := g.interests[scanID]
		g.mu.Unlock()
		if err = g.VerifyInterest(ctx, actor, s, a, scanID, interest.jobID); err != nil {
			return zero, err
		}
		scanJob = interest.jobID
		var n int64
		err = g.runtime.db.WithContext(ctx).Model(&model.BackupAssetProcessingInterest{}).Where("id = ? AND job_id = ? AND owner_kind = ? AND owner_key = ? AND active = ? AND removed_reason = ?", scanID, scanJob, processing.InterestWorkspace, req.Interest.OwnerKey, false, processing.InterestRemovedCompleted).Count(&n).Error
		if err != nil {
			return zero, err
		}
		if n != 1 {
			return zero, processing.ErrProcessingHandleNotFound
		}
	}
	switch d.Capability {
	case capabilityspec.CapabilityMalwareScan:
		if scanID != "" || !g.runtime.bundledScannerAvailable() {
			return zero, processing.ErrNotDeployed
		}
	case capabilityspec.CapabilityImageThumbnail:
		state, _, e := g.lookup(ctx, a, src, scanJob, "")
		if e != nil {
			return zero, e
		}
		if state.ScanStatus != capabilityspec.ScanNoFinding {
			return zero, processing.ErrProcessingHandleNotFound
		}
	default:
		return zero, processing.ErrInvalidContract
	}
	return g.admit(ctx, actor, s, req, src, scanID, scanJob)
}

func (g *pngPreviewGate) admit(ctx context.Context, actor content.DeliveryActor, s content.DeliverySession, req processing.WorkRequest, src pngSource, scanID, scanJob string) (processing.WorkResult, error) {
	var zero processing.WorkResult
	d := req.Descriptor
	g.runtime.mu.RLock()
	coordinator := g.runtime.coordinator
	g.runtime.mu.RUnlock()
	if coordinator == nil {
		return zero, processing.ErrNotDeployed
	}
	// Serialize admission with activation: a fast worker must not receive an
	// unbound session between the coordinator commit and registration below.
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneLocked()
	if scanID != "" && g.interests[scanID].jobID != scanJob {
		return zero, processing.ErrProcessingHandleNotFound
	}
	if len(g.interests) >= 1024 || len(g.jobs) >= 1024 {
		return zero, processing.ErrQueueFull
	}
	work, err := coordinator.RequestWork(ctx, req)
	if err != nil {
		return zero, err
	}
	job := g.jobs[work.JobID]
	if work.Created {
		job = &pngJob{source: src, id: work.JobID, capability: d.Capability, pipeline: d.PipelineFingerprint, expires: g.runtime.now().Add(10 * time.Minute)}
		g.jobs[work.JobID] = job
	}
	if job == nil || job.source != src || job.capability != d.Capability || job.pipeline != d.PipelineFingerprint {
		// An unrelated in-flight background job has no witnessed input. Do not
		// borrow its result or remove an already registered owner's interest.
		if _, exists := g.interests[work.InterestID]; !exists {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if e := coordinator.RemoveInterest(cleanup, work.JobID, req.Interest.OwnerKind, req.Interest.OwnerKey, processing.InterestRemovedCanceled); e != nil {
				return zero, e
			}
		}
		return zero, processing.ErrProcessingHandleNotFound
	}
	g.interests[work.InterestID] = pngInterest{work.JobID, s.JTI, actor.UserID}
	// Retire only after admission succeeds, under the same mutex that checks
	// the scan receipt. A failed/canceled thumbnail cannot replay this POST.
	if scanID != "" {
		delete(g.interests, scanID)
	}
	return work, nil
}

func (g *pngPreviewGate) VerifyInterest(_ context.Context, actor content.DeliveryActor, s content.DeliverySession, a content.AuthorizedAsset, id, jobID string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneLocked()
	j := g.jobs[jobID]
	if j == nil || g.interests[id] != (pngInterest{jobID, s.JTI, actor.UserID}) || j.source != pngIdentity(a, j.source.Digest) {
		return processing.ErrProcessingHandleNotFound
	}
	return nil
}

func (g *pngPreviewGate) Cancel(ctx context.Context, actor content.DeliveryActor, s content.DeliverySession, a content.AuthorizedAsset, id, jobID string) error {
	if err := g.VerifyInterest(ctx, actor, s, a, id, jobID); err != nil {
		return err
	}
	g.mu.Lock()
	delete(g.interests, id)
	g.mu.Unlock()
	return nil
}

func (g *pngPreviewGate) VerifyJob(ctx context.Context, actor content.DeliveryActor, s content.DeliverySession, a content.AuthorizedAsset, id, jobID string) (processing.PNGPreviewState, error) {
	var zero processing.PNGPreviewState
	if err := g.VerifyInterest(ctx, actor, s, a, id, jobID); err != nil {
		return zero, err
	}
	src, err := g.source(ctx, actor, s, a)
	if err != nil {
		return zero, err
	}
	g.mu.Lock()
	j := g.jobs[jobID]
	g.mu.Unlock()
	if j == nil || src != j.source {
		return zero, processing.ErrProcessingHandleNotFound
	}
	var scan, thumb string
	if j.capability == capabilityspec.CapabilityMalwareScan {
		scan = jobID
	} else {
		thumb = jobID
	}
	state, _, err := g.lookup(ctx, a, src, scan, thumb)
	return state, err
}

// Only successful Pull attempts witnessed by this Core can confer evidence.
// The active pipeline, references and scanner definition are rechecked on use.
func (g *pngPreviewGate) lookup(ctx context.Context, a content.AuthorizedAsset, src pngSource, scanID, thumbID string) (processing.PNGPreviewState, string, error) {
	state := processing.PNGPreviewState{ScanStatus: capabilityspec.ScanNotScanned}
	var scan, thumb pngJob
	g.mu.Lock()
	g.pruneLocked()
	for _, job := range g.jobs {
		if job.source != src || job.attempt == "" {
			continue
		}
		if job.capability == capabilityspec.CapabilityMalwareScan && (scanID == "" || scanID == job.id) && job.expires.After(scan.expires) {
			scan = *job
		}
		if job.capability == capabilityspec.CapabilityImageThumbnail && (thumbID == "" || thumbID == job.id) && job.expires.After(thumb.expires) {
			thumb = *job
		}
	}
	g.mu.Unlock()
	if scan.id == "" {
		return state, "", nil
	}
	r := g.runtime
	if !r.bundledScannerAvailable() {
		return state, "", nil
	}
	pipeline, bundle, err := r.currentMalwareIdentity(ctx)
	if err != nil || pipeline == "" || bundle == "" || pipeline != scan.pipeline {
		return state, "", err
	}
	profile, _ := capabilityspec.Lookup(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1, false)
	ev, found, err := r.malwareEvidenceFor(ctx, a, profile, pipeline, scan.id, scan.attempt, nil)
	if err != nil || !found {
		return state, "", err
	}
	r.mu.RLock()
	reader := r.malwareEvidence
	r.mu.RUnlock()
	if reader == nil || r.stopped.Load() || !r.ready.Load() {
		return state, "", processing.ErrNotDeployed
	}
	var payload bytes.Buffer
	err = reader.ReadAuthorized(ctx, processing.DerivedArtifactAuthorization{
		ArtifactID: ev.ArtifactID, RecoveryPointID: src.Ref.RecoveryPointID,
		CatalogGenerationID: src.Generation, EntryID: src.Ref.EntryID, SourceFingerprint: src.Fingerprint,
	}, &payload)
	if err != nil {
		return state, "", err
	}
	result, err := processing.DecodeCanonicalMalwareResult(payload.Bytes())
	if err != nil || result.SignatureBundleFingerprint != bundle || result.Completeness != capabilityspec.CoverageComplete || result.ScannedBytes != src.Size {
		return state, "", processing.ErrInvalidContract
	}
	current, defs, err := r.currentMalwareIdentity(ctx)
	if err != nil || current != pipeline || defs != bundle {
		return state, "", err
	}
	state.ScanStatus = result.Result
	if state.ScanStatus != capabilityspec.ScanNoFinding || thumb.id == "" {
		return state, "", nil
	}
	active, err := r.activePipelineFingerprint(ctx, thumb.capability, capabilityspec.ProfileRasterThumbnailV1)
	if err != nil || active != thumb.pipeline {
		return state, "", err
	}
	var artifact string
	query := r.db.WithContext(ctx).Table("backup_asset_processing_jobs AS j").Select("a.id").
		Joins("JOIN backup_asset_processing_attempts AS t ON t.job_id=j.id AND t.id=j.current_attempt_id").
		Joins("JOIN backup_asset_derived_artifact_sets AS s ON s.job_id=j.id AND s.id=j.current_artifact_set_id AND s.attempt_id=t.id AND s.work_key=j.work_key").
		Joins("JOIN backup_asset_derived_artifacts AS a ON a.artifact_set_id=s.id").
		Where("j.id=? AND t.id=? AND j.state='succeeded' AND t.state='succeeded' AND j.is_current=? AND t.is_current=? AND j.finished_at IS NOT NULL AND t.finished_at IS NOT NULL", thumb.id, thumb.attempt, false, false).
		Where("j.pipeline_fingerprint=? AND j.security_policy_revision=? AND s.state='active' AND s.completeness='complete' AND a.ordinal=0 AND a.role='thumbnail' AND a.media_type='image/png' AND a.completeness='complete'", active, processingSecurityPolicyRevision).Limit(1).Scan(&artifact)
	if query.Error != nil {
		return state, "", query.Error
	}
	state.ThumbnailReady = artifact != ""
	return state, artifact, nil
}

// The broker authenticates the viewer and observes the digest and the
// classification prefix in a single budgeted stream before delivery.
func (g *pngPreviewGate) delivery(ctx context.Context, a content.AuthorizedAsset, digest [32]byte) (string, error) {
	var candidates []pngJob
	g.mu.Lock()
	g.pruneLocked()
	for _, j := range g.jobs {
		if j.capability == capabilityspec.CapabilityImageThumbnail && j.attempt != "" && j.source == pngIdentity(a, j.source.Digest) {
			candidates = append(candidates, *j)
		}
	}
	g.mu.Unlock()
	if len(candidates) == 0 || !a.MutableRsync || a.Provider != backupasset.ProviderRsync || a.MediaType != "" {
		return "", content.ErrDerivedRepresentationUnavailable
	}
	// Resolver checks inside one issuance/GET already have a server-selected
	// artifact. Recheck the exact publications without rereading the entire
	// original at every internal stat, read and close.
	if a.PNGArtifactID != "" {
		for _, j := range candidates {
			if j.artifact != a.PNGArtifactID {
				continue
			}
			state, id, e := g.lookup(ctx, a, j.source, "", j.id)
			if e == nil && state.ThumbnailReady && id == a.PNGArtifactID {
				return id, nil
			}
		}
		return "", content.ErrDerivedRepresentationUnavailable
	}
	src := pngIdentity(a, digest)
	state, id, err := g.lookup(ctx, a, src, "", "")
	if err != nil || !state.ThumbnailReady {
		return "", errors.Join(content.ErrDerivedRepresentationUnavailable, err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, candidate := range candidates {
		if j := g.jobs[candidate.id]; j != nil && j.source == src && j.attempt == candidate.attempt {
			j.artifact = id
		}
	}
	return id, nil
}
