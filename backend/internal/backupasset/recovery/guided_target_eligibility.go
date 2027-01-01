package recovery

import (
	"context"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"

	"gorm.io/gorm"
)

func captureGuidedEligibilityRootTx(ctx context.Context, tx *gorm.DB, binding RecoveryAuthorityBinding, now time.Time) (RecoveryEligibilityTargetRootSnapshot, bool, error) {
	var plan model.BackupAssetRecoveryPlan
	loaded := tx.WithContext(ctx).Where("id = ?", binding.PlanID).Limit(1).Find(&plan)
	if loaded.Error != nil || loaded.RowsAffected != 1 {
		return RecoveryEligibilityTargetRootSnapshot{}, false, ErrRecoveryTargetUnavailable
	}
	_, scoped, err := loadGuidedTargetTx(ctx, tx, plan)
	if err != nil || !scoped {
		return RecoveryEligibilityTargetRootSnapshot{}, scoped, err
	}
	if plan.ID != binding.PlanID || plan.BindingDigest != binding.PlanBindingDigest ||
		plan.TargetNodeID != binding.TargetNodeID || plan.TargetRootID != binding.TargetRootID ||
		plan.RootLocatorDigest != binding.RootLocatorDigest {
		return RecoveryEligibilityTargetRootSnapshot{}, true, ErrRecoveryTargetChanged
	}
	var split *splitTarget
	if plan.DatabaseTargetNodeID != 0 {
		if err := lockSplitNodesTx(ctx, tx, plan); err != nil {
			return RecoveryEligibilityTargetRootSnapshot{}, true, err
		}
		split, err = readSplitTarget(ctx, tx, plan.ID, plan.DatabaseTargetNodeID)
		if err != nil || split.X.Bytes == 0 || split.X.Bytes > uint64(plan.EstimatedBytes) || split.X.Inodes == 0 || split.X.Inodes > uint64(exactSelectionMaxItems+1) {
			return RecoveryEligibilityTargetRootSnapshot{}, true, ErrRecoveryTargetChanged
		}
	}
	candidate, err := capturePersistedGuidedCredentialTx(ctx, tx, plan.ID, plan.TargetNodeID, TargetPurposePreflight, now)
	if err != nil {
		return RecoveryEligibilityTargetRootSnapshot{}, true, err
	}
	root := settings.RecoveryTargetRootResolution{NodeID: plan.TargetNodeID, RootID: plan.TargetRootID,
		Locator: plan.EncryptedTargetRootLocator, LocatorDigest: plan.RootLocatorDigest,
		AuthorityRevision: plan.RootRevision, RootObservationRevision: plan.RootRevision,
		Policy: settings.RecoveryTargetRootPolicy{OverlapPolicyBinding: "guided-direct-v1"}}
	snapshot := recoveryEligibilityTargetRootSnapshot(root, candidate.revisions)
	if split != nil {
		registry, policy, err := splitRegistry(ctx, tx, plan.TargetNodeID, plan.EncryptedTargetRootLocator)
		if err != nil || registry != split.X.Registry {
			return RecoveryEligibilityTargetRootSnapshot{}, true, ErrRecoveryTargetChanged
		}
		snapshot.splitBytes, snapshot.splitInodes = int64(split.X.Bytes), int64(split.X.Inodes)
		snapshot.Policy.ReserveBytes, snapshot.Policy.ReserveInodes = policy.ReserveBytes, policy.ReserveInodes
	}
	if !recoveryEligibilityTargetRootSnapshotValid(snapshot) || !recoveryEligibilityTargetRootMatchesBinding(binding, snapshot) {
		return RecoveryEligibilityTargetRootSnapshot{}, true, ErrRecoveryTargetChanged
	}
	return snapshot, true, nil
}
