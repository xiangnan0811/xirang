package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recovery"
)

// Special recovery scans retain the catalog fingerprint and bind their own
// verified representation or resource policy to the exact work key.
type recoveryScanBinding struct {
	descriptor processing.WorkDescriptorV1
	workKey    string
}

func (s *recoveryScanBinding) restrictEvidence(q *gorm.DB) (*gorm.DB, string) {
	if s == nil {
		return q, processingSecurityPolicyRevision
	}
	return q.Where("jobs.work_key = ? AND artifact_sets.work_key = jobs.work_key", s.workKey), s.descriptor.SecurityPolicyRevision
}

// Construct these only after the complete selection and namespace have been
// authorized. Never keep decrypted contents in a plan or transaction snapshot.
func (runtime *managedProcessingRuntime) recoveryScanBindings(ctx context.Context, assets []content.AuthorizedAsset, entries map[backupasset.AssetRef]provider.RsyncComposedEntry) (map[string]*recoveryScanBinding, error) {
	var scans map[string]*recoveryScanBinding
	var pipeline string
	for _, asset := range assets {
		entry := entries[asset.Ref]
		if entry.SealedConfig == nil && !recovery.IsManagedImageArchive(entry) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if scans == nil {
			active, bundle, err := runtime.currentMalwareIdentity(ctx)
			if err != nil || active == "" || bundle == "" {
				return nil, managedRecoveryEligibilityDependencyError(ctx, err)
			}
			pipeline = active
			scans = make(map[string]*recoveryScanBinding)
		}
		profile, ok := capabilityspec.Lookup(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1, false)
		if !ok {
			return nil, managedRecoveryEligibilityUnavailable()
		}
		descriptor, err := malwareWorkDescriptor(asset, profile, pipeline)
		if err != nil {
			return nil, managedRecoveryEligibilityUnavailable()
		}
		if asset.Size > profile.Limits.MaxInputBytes {
			return nil, recovery.ErrGuidedScanLimit
		}
		if entry.SealedConfig != nil {
			plain, err := entry.SealedConfig.OpenVerified(asset.Path, uint64(asset.Size), asset.EntryFingerprint)
			if err != nil {
				return nil, managedRecoveryEligibilityUnavailable()
			}
			sum := sha256.Sum256(plain)
			descriptor.FinalSizeV1 = int64(len(plain))
			clear(plain)
			descriptor.FinalSHA256V1 = hex.EncodeToString(sum[:])
			descriptor.SecurityPolicyRevision = processing.FinalScanPolicy(processingSecurityPolicyRevision)
		} else {
			descriptor.SecurityPolicyRevision = processing.ManagedImageScanPolicy(processingSecurityPolicyRevision)
		}
		key, err := processing.ComputeWorkKey(descriptor)
		if err != nil {
			return nil, managedRecoveryEligibilityUnavailable()
		}
		scans[asset.Ref.EntryID] = &recoveryScanBinding{descriptor: descriptor, workKey: key}
	}
	return scans, nil
}

func (runtime *managedProcessingRuntime) admitBoundRecoveryScan(ctx context.Context, asset content.AuthorizedAsset, scan *recoveryScanBinding, owner string) (bool, error) {
	d := scan.descriptor
	profile, ok := capabilityspec.Lookup(d.Capability, d.OutputProfile, false)
	if !ok || runtime.malwareEvidence == nil {
		return false, managedRecoveryEligibilityUnavailable()
	}
	_, found, err := runtime.malwareEvidenceFor(ctx, asset, profile, d.PipelineFingerprint, "", "", scan)
	if err != nil {
		return false, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	// Even on a cache hit the caller validates the actual artifact and bundle
	// between two matching DB observations before making a security decision.
	if found {
		return false, nil
	}
	if owner != "" {
		return runtime.requestGuidedScan(ctx, d, owner)
	}
	if runtime.malwareWork == nil {
		return false, managedRecoveryEligibilityUnavailable()
	}
	return false, runtime.enqueueMalwareContinuation(ctx, d)
}
