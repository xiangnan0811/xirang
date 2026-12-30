package processing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/model"
)

// PNGPreviewGate owns the native grant and exact-byte evidence for this workflow.
// RequestWork must bind the evidence atomically to the admitted work. A completed
// scan interest can authorize a continuation only if it was not canceled.
type PNGPreviewGate interface {
	Authorize(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset) error
	State(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset) (PNGPreviewState, error)
	RequestWork(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset, WorkRequest, string) (WorkResult, error)
	VerifyInterest(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset, string, string) error
	VerifyJob(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset, string, string) (PNGPreviewState, error)
	Cancel(context.Context, content.DeliveryActor, content.DeliverySession, content.AuthorizedAsset, string, string) error
}

type PNGPreviewState struct {
	ScanStatus     capabilityspec.ScanState
	ThumbnailReady bool
}

func isMutableEmptyMIME(asset content.AuthorizedAsset) bool {
	return asset.MutableRsync && asset.MediaType == ""
}

func (service *CapabilityService) authorizePNG(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, asset content.AuthorizedAsset) error {
	if service.pngPreviewGate == nil || backupasset.ValidateOpaqueID(session.JTI) != nil || session.UserID != actor.UserID ||
		session.Role != actor.Role || !session.ExpiresAt.After(service.now()) {
		return ErrProcessingHandleNotFound
	}
	return service.pngPreviewGate.Authorize(nonNilProcessingContext(ctx), actor, session, asset)
}

func validPNGState(state PNGPreviewState) bool {
	switch state.ScanStatus {
	case capabilityspec.ScanNotScanned, capabilityspec.ScanStale, capabilityspec.ScanFinding, capabilityspec.ScanNoFinding:
		return !state.ThumbnailReady || state.ScanStatus == capabilityspec.ScanNoFinding
	default:
		return false
	}
}

func pngProfile(capability, profile string) capabilityspec.Profile {
	result, _ := capabilityspec.Lookup(capability, profile, false)
	return result
}

func (service *CapabilityService) pngPreviewState(ctx context.Context, request PreviewStateRequest, asset content.AuthorizedAsset) (AssetProcessingState, error) {
	result := AssetProcessingState{SchemaVersion: 1, Representations: make([]PreviewJobResult, 0, 5)}
	var state PNGPreviewState
	authorized := false
	if err := service.authorizePNG(ctx, request.Actor, request.Session, asset); err != nil {
		if !errors.Is(err, ErrProcessingHandleNotFound) {
			return AssetProcessingState{}, err
		}
	} else {
		var err error
		state, err = service.pngPreviewGate.State(nonNilProcessingContext(ctx), request.Actor, request.Session, asset)
		if err != nil {
			return AssetProcessingState{}, err
		}
		if !validPNGState(state) {
			return AssetProcessingState{}, ErrInvalidContract
		}
		authorized = true
	}
	for _, representation := range []PreviewRepresentation{PreviewThumbnail, PreviewText, PreviewDocumentPages, PreviewMedia, PreviewArchiveIndex} {
		if representation != PreviewThumbnail || !authorized {
			result.Representations = append(result.Representations, unsupportedPreviewResult(representation, capabilityspec.Profile{}, ProcessingErrorUnsupportedFormat))
			continue
		}
		profile := pngProfile(capabilityspec.CapabilityImageThumbnail, capabilityspec.ProfileRasterThumbnailV1)
		item := nativeReadyPreviewResult(representation, profile)
		item.ScanStatus = string(state.ScanStatus)
		if state.ScanStatus == capabilityspec.ScanFinding {
			item = malwareBlockedPreviewResult(representation, profile, MalwareSafetyDecision{Active: true, Status: capabilityspec.ScanFinding})
		} else if state.ThumbnailReady {
			item.State, item.Coverage = ProcessingProductDerived, string(ArtifactComplete)
		} else {
			_, ready, err := service.readyCapability(ctx, profile)
			if err != nil {
				return AssetProcessingState{}, err
			}
			if ready && state.ScanStatus != capabilityspec.ScanNoFinding {
				_, ready, err = service.readyCapability(ctx, pngProfile(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1))
				if err != nil {
					return AssetProcessingState{}, err
				}
			}
			if !ready {
				item = notDeployedPreviewResult(representation, profile)
				item.ScanStatus = string(state.ScanStatus)
			}
		}
		result.Representations = append(result.Representations, item)
	}
	return result, nil
}

func (service *CapabilityService) requestPNGPreview(ctx context.Context, request PreviewJobRequest, asset content.AuthorizedAsset) (PreviewJobResult, error) {
	thumbnail := pngProfile(capabilityspec.CapabilityImageThumbnail, capabilityspec.ProfileRasterThumbnailV1)
	if request.Representation != PreviewThumbnail || (request.Profile != "" && request.Profile != thumbnail.OutputProfile) {
		return unsupportedPreviewResult(request.Representation, capabilityspec.Profile{}, ProcessingErrorUnsupportedFormat), nil
	}
	if request.ScanInterestID != "" && backupasset.ValidateOpaqueID(request.ScanInterestID) != nil {
		return PreviewJobResult{}, ErrProcessingHandleNotFound
	}
	if err := service.authorizePNG(ctx, request.Actor, request.Session, asset); err != nil {
		return PreviewJobResult{}, err
	}
	state, err := service.pngPreviewGate.State(nonNilProcessingContext(ctx), request.Actor, request.Session, asset)
	if err != nil {
		return PreviewJobResult{}, err
	}
	if !validPNGState(state) {
		return PreviewJobResult{}, ErrInvalidContract
	}
	if state.ScanStatus == capabilityspec.ScanFinding {
		return malwareBlockedPreviewResult(PreviewThumbnail, thumbnail, MalwareSafetyDecision{Active: true, Status: capabilityspec.ScanFinding}), nil
	}
	if state.ThumbnailReady {
		if request.ScanInterestID != "" {
			if err := service.verifyCompletedPNGScan(ctx, request, asset); err != nil {
				return PreviewJobResult{}, err
			}
		}
		result := nativeReadyPreviewResult(PreviewThumbnail, thumbnail)
		result.State, result.Coverage, result.ScanStatus = ProcessingProductDerived, string(ArtifactComplete), string(state.ScanStatus)
		return result, nil
	}
	profile := thumbnail
	if state.ScanStatus != capabilityspec.ScanNoFinding {
		if request.ScanInterestID != "" {
			return PreviewJobResult{}, ErrProcessingHandleNotFound
		}
		profile = pngProfile(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1)
	}
	advertisement, ready, err := service.readyCapability(ctx, profile)
	if err != nil {
		return PreviewJobResult{}, err
	}
	if !ready {
		return notDeployedPreviewResult(PreviewThumbnail, thumbnail), nil
	}
	policy, err := service.securityPolicyRevision(nonNilProcessingContext(ctx))
	if err != nil || policy == "" || len(policy) > 128 {
		return PreviewJobResult{}, errors.Join(ErrInvalidContract, err)
	}
	descriptor := WorkDescriptorV1{
		SchemaVersion: 1, Source: asset.Ref, CatalogGenerationID: asset.CatalogGenerationID,
		SourceFingerprint: asset.SourceFingerprint, EntryFingerprint: asset.EntryFingerprint,
		ProviderCapabilityRevision: asset.ProviderCapabilityRevision, Capability: advertisement.Capability,
		CapabilitySchema: advertisement.CapabilitySchema, PipelineFingerprint: advertisement.PipelineFingerprint,
		OutputProfile: advertisement.OutputProfile, SecurityPolicyRevision: policy, Parameters: CanonicalProductionParameters(profile),
	}
	if err := ValidateProductionWorkDescriptorV1(descriptor, false); err != nil {
		return PreviewJobResult{}, err
	}
	work, err := service.pngPreviewGate.RequestWork(nonNilProcessingContext(ctx), request.Actor, request.Session, asset, WorkRequest{
		Descriptor: descriptor, Interest: InterestRequest{OwnerKind: InterestWorkspace, OwnerKey: pngOwnerKey(request.Actor, request.Session), PriorityClass: PriorityInteractive, Priority: 1000},
	}, request.ScanInterestID)
	if errors.Is(err, ErrNotDeployed) {
		return notDeployedPreviewResult(PreviewThumbnail, thumbnail), nil
	}
	if err != nil {
		return PreviewJobResult{}, err
	}
	if backupasset.ValidateOpaqueID(work.InterestID) != nil || backupasset.ValidateOpaqueID(work.JobID) != nil {
		return PreviewJobResult{}, ErrInvalidContract
	}
	return PreviewJobResult{SchemaVersion: 1, JobID: work.InterestID, State: ProcessingProductQueued,
		Representation: PreviewThumbnail, Capability: profile.Capability, Profile: profile.OutputProfile,
		Freshness: "current", FallbackActions: processingFallbackActions(), PollAfterSeconds: service.pollAfterSeconds}, nil
}

func (service *CapabilityService) verifyCompletedPNGScan(ctx context.Context, request PreviewJobRequest, asset content.AuthorizedAsset) error {
	var interest model.BackupAssetProcessingInterest
	query := service.db.WithContext(nonNilProcessingContext(ctx)).Where(
		"id = ? AND owner_kind = ? AND owner_key = ? AND active = ? AND removed_reason = ?",
		request.ScanInterestID, InterestWorkspace, pngOwnerKey(request.Actor, request.Session), false, InterestRemovedCompleted,
	).Limit(1).Find(&interest)
	if query.Error != nil {
		return query.Error
	}
	if query.RowsAffected != 1 {
		return ErrProcessingHandleNotFound
	}
	var job model.BackupAssetProcessingJob
	query = service.db.WithContext(nonNilProcessingContext(ctx)).Where(
		"id = ? AND recovery_point_id = ? AND entry_id = ? AND catalog_generation_id = ? AND source_fingerprint = ? AND entry_fingerprint = ? AND provider_capability_revision = ? AND capability = ? AND output_profile = ? AND state = ?",
		interest.JobID, asset.Ref.RecoveryPointID, asset.Ref.EntryID, asset.CatalogGenerationID, asset.SourceFingerprint,
		asset.EntryFingerprint, asset.ProviderCapabilityRevision, capabilityspec.CapabilityMalwareScan,
		capabilityspec.ProfileSignatureScanV1, ProcessingSucceeded,
	).Limit(1).Find(&job)
	if query.Error != nil {
		return query.Error
	}
	if query.RowsAffected != 1 {
		return ErrProcessingHandleNotFound
	}
	state, err := service.pngPreviewGate.VerifyJob(nonNilProcessingContext(ctx), request.Actor, request.Session, asset, interest.ID, job.ID)
	if err != nil {
		return err
	}
	if !validPNGState(state) || state.ScanStatus != capabilityspec.ScanNoFinding {
		return ErrProcessingHandleNotFound
	}
	return nil
}

func pngOwnerKey(actor content.DeliveryActor, session content.DeliverySession) string {
	digest := sha256.Sum256([]byte("xirang.processing.png-workspace-owner.v1\x00" + strconv.FormatUint(uint64(actor.UserID), 10) + "\x00" + session.JTI))
	return "workspace:png:" + hex.EncodeToString(digest[:])
}

func (service *CapabilityService) loadPNGInterest(ctx context.Context, lookup PreviewJobLookup, asset content.AuthorizedAsset) (model.BackupAssetProcessingInterest, model.BackupAssetProcessingJob, error) {
	if err := service.authorizePNG(ctx, lookup.Actor, lookup.Session, asset); err != nil {
		return model.BackupAssetProcessingInterest{}, model.BackupAssetProcessingJob{}, err
	}
	interest, job, err := service.loadInterest(ctx, lookup, pngOwnerKey(lookup.Actor, lookup.Session))
	if err != nil {
		return interest, job, err
	}
	scan := job.Capability == capabilityspec.CapabilityMalwareScan && job.OutputProfile == capabilityspec.ProfileSignatureScanV1
	thumbnail := job.Capability == capabilityspec.CapabilityImageThumbnail && job.OutputProfile == capabilityspec.ProfileRasterThumbnailV1
	if job.CatalogGenerationID != asset.CatalogGenerationID || job.SourceFingerprint != asset.SourceFingerprint ||
		job.EntryFingerprint != asset.EntryFingerprint || job.ProviderCapabilityRevision != asset.ProviderCapabilityRevision ||
		!scan && !thumbnail {
		return interest, job, ErrProcessingHandleNotFound
	}
	profile := pngProfile(job.Capability, job.OutputProfile)
	if profile.CapabilitySchema != job.CapabilitySchema {
		return interest, job, ErrProcessingHandleNotFound
	}
	if err := service.pngPreviewGate.VerifyInterest(nonNilProcessingContext(ctx), lookup.Actor, lookup.Session, asset, interest.ID, job.ID); err != nil {
		return interest, job, err
	}
	return interest, job, nil
}

func (service *CapabilityService) pollPNGPreview(ctx context.Context, lookup PreviewJobLookup, asset content.AuthorizedAsset) (PreviewJobResult, error) {
	interest, job, err := service.loadPNGInterest(ctx, lookup, asset)
	if err != nil {
		return PreviewJobResult{}, err
	}
	result := previewResultForJob(job, interest.ID, service.pollAfterSeconds)
	result.Representation = PreviewThumbnail
	if !isTerminalState(ProcessingState(job.State)) {
		return result, nil
	}
	if ProcessingState(job.State) == ProcessingSucceeded {
		state, err := service.pngPreviewGate.VerifyJob(nonNilProcessingContext(ctx), lookup.Actor, lookup.Session, asset, interest.ID, job.ID)
		if err != nil {
			return PreviewJobResult{}, err
		}
		if !validPNGState(state) {
			return PreviewJobResult{}, ErrInvalidContract
		}
		result.ScanStatus = string(state.ScanStatus)
		if job.Capability == capabilityspec.CapabilityMalwareScan && state.ScanStatus == capabilityspec.ScanNoFinding {
			result.State = ProcessingProductNative
		} else if job.Capability == capabilityspec.CapabilityMalwareScan && state.ScanStatus == capabilityspec.ScanFinding {
			result.State, result.Reason = ProcessingProductUnsupported, string(ProcessingErrorInvalidOutput)
		} else if job.Capability == capabilityspec.CapabilityImageThumbnail && state.ThumbnailReady {
			result.State, result.Coverage = ProcessingProductDerived, string(ArtifactComplete)
		} else {
			result.State, result.Reason = ProcessingProductFailed, string(ProcessingErrorInvalidOutput)
		}
	}
	if err := service.consumeTerminalInterest(ctx, interest, job); err != nil {
		return PreviewJobResult{}, err
	}
	return result, nil
}

func (service *CapabilityService) cancelPNGPreview(ctx context.Context, lookup PreviewJobLookup, asset content.AuthorizedAsset) error {
	interest, job, err := service.loadPNGInterest(ctx, lookup, asset)
	if err != nil {
		return err
	}
	if err := service.coordinator.RemoveInterest(nonNilProcessingContext(ctx), job.ID, InterestWorkspace, interest.OwnerKey, InterestRemovedCanceled); err != nil {
		return fmt.Errorf("cancel PNG preview interest: %w", err)
	}
	return service.pngPreviewGate.Cancel(nonNilProcessingContext(ctx), lookup.Actor, lookup.Session, asset, interest.ID, job.ID)
}
