package recovery

import (
	"context"
	"math"
	"strconv"
	"time"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func (target *recoverySFTPTarget) probeGuidedPreflight(ctx context.Context, binding recoveryTargetPreflightSessionBinding, permit TargetPreflightPermit, now time.Time) (TargetRootProbeFacts, bool, error) {
	resolver, ok := target.sessions.resolver.(*productionRecoveryTargetNodeSessionResolver)
	if !ok || resolver.db == nil {
		return TargetRootProbeFacts{}, false, ErrRecoveryTargetUnavailable
	}
	var plan model.BackupAssetRecoveryPlan
	var saved model.BackupAssetGuidedTarget
	var candidate guidedCredentialCandidate
	var scoped bool
	err := resolver.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		found := tx.WithContext(ctx).Where("id = ?", binding.planID).Limit(1).Find(&plan)
		if found.Error != nil || found.RowsAffected != 1 {
			return ErrRecoveryTargetUnavailable
		}
		var loadErr error
		saved, scoped, loadErr = loadGuidedTargetTx(ctx, tx, plan)
		if loadErr != nil || !scoped {
			return loadErr
		}
		candidate, loadErr = capturePersistedGuidedCredentialTx(ctx, tx, plan.ID, binding.nodeID, TargetPurposePreflight, now)
		return loadErr
	})
	if err != nil || !scoped {
		return TargetRootProbeFacts{}, scoped, err
	}
	if plan.BindingDigest != binding.planBindingDigest || plan.TransitionRevision != binding.planTransitionRevision ||
		plan.EncryptedTargetRootLocator != binding.rootLocator || plan.TargetRootID != binding.rootID {
		return TargetRootProbeFacts{}, true, ErrRecoveryTargetChanged
	}
	observation, err := observeGuidedDirectTarget(ctx, candidate, binding.rootLocator, saved.EncryptedLeaf)
	identity, availableBytes, availableInodes := observation.identity, observation.freeBytes, observation.freeInodes
	if err != nil {
		return TargetRootProbeFacts{}, true, diagnosePreflightFailure(ctx, "", "", err, ErrRecoveryTargetChanged)
	}
	if observation.authenticatedNodeIdentity == "" || identity.Device != saved.ParentDevice || identity.Inode != saved.ParentInode || identity.MountID != saved.ParentMountID ||
		availableBytes > math.MaxInt64 || availableInodes > math.MaxInt64 {
		return TargetRootProbeFacts{}, true, ErrRecoveryTargetChanged
	}
	rootRevision := guidedDirectRootRevision(binding.rootLocatorDigest, identity, observation.authenticatedNodeIdentity)
	filesystemRevision := framedDigest("xirang/recovery/guided-direct-filesystem/v1", strconv.FormatUint(identity.Device, 10), strconv.FormatUint(identity.MountID, 10))
	if rootRevision != binding.rootRevision || filesystemRevision != binding.filesystemRevision || rootRevision != binding.targetRevision {
		return TargetRootProbeFacts{}, true, ErrRecoveryTargetChanged
	}
	return TargetRootProbeFacts{ObservedAt: now, ExpiresAt: permit.permit.ExpiresAt, RootRevision: rootRevision,
		FilesystemRevision: filesystemRevision, TargetRevision: rootRevision, CredentialRevision: candidate.revisions.CredentialRevision,
		RequiredToolsAvailable: true, RootReal: true, RootCanonical: true, DeviceValid: true, MountValid: true,
		OwnerValid: true, ModeValid: true, FreeBytes: int64(availableBytes), FreeInodes: int64(availableInodes)}, true, nil
}
