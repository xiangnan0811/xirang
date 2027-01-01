package recovery

import (
	"context"
	"strconv"
	"strings"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"

	"gorm.io/gorm"
)

const guidedWorkspaceLocatorDirectory = ".xirang-guided-jobs"

type guidedDirectTargetCandidate struct {
	parent     string
	leaf       string
	identity   recoverytarget.Identity
	credential guidedCredentialCandidate
}

func guidedDirectRootID(requesterID uint, idempotencyKey string) string {
	digest := framedDigest("xirang/recovery/guided-direct-root/v1", strconv.FormatUint(uint64(requesterID), 10), idempotencyKey)
	return "guided-" + digest[:25]
}

func guidedDirectRootRevision(locatorDigest string, identity recoverytarget.Identity, authenticatedNodeIdentity string) string {
	return framedDigest("xirang/recovery/guided-direct-parent/v1", locatorDigest,
		strconv.FormatUint(identity.Device, 10), strconv.FormatUint(identity.Inode, 10),
		strconv.FormatUint(identity.MountID, 10), authenticatedNodeIdentity)
}

func (authority *recoveryPlanTargetEnumerationAuthority) enumerateGuidedDirectTarget(ctx context.Context, request RecoveryPlanTargetEnumerationRequest, now time.Time) (RecoveryPlanTargetEnumeration, error) {
	parent, leaf, valid := splitGuidedAbsoluteDestination(request.directPath)
	if !valid || request.TargetMode != TargetModeIsolated || request.ConflictPolicy != ConflictFailOnConflict {
		return RecoveryPlanTargetEnumeration{}, ErrRecoveryTargetUnavailable
	}
	var candidate guidedCredentialCandidate
	var saved model.BackupAssetGuidedTarget
	err := authority.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var captureErr error
		if request.directPlanID != "" {
			candidate, captureErr = capturePersistedGuidedCredentialTx(ctx, tx, request.directPlanID, request.TargetNodeID, TargetPurposePreflight, now)
			if captureErr != nil {
				return captureErr
			}
			var plan model.BackupAssetRecoveryPlan
			found := tx.WithContext(ctx).Where("id = ?", request.directPlanID).Limit(1).Find(&plan)
			if found.Error != nil || found.RowsAffected != 1 || plan.TargetRootID != request.TargetRootID || plan.EncryptedTargetRootLocator != parent {
				return ErrRecoveryTargetChanged
			}
			request.split = plan.DatabaseTargetNodeID != 0
			var scoped bool
			saved, scoped, captureErr = loadGuidedTargetTx(ctx, tx, plan)
			if captureErr != nil || !scoped || saved.EncryptedLeaf != leaf {
				return ErrRecoveryTargetChanged
			}
			return nil
		}
		candidate, captureErr = captureGuidedCredentialCandidateTx(ctx, tx, request.TargetNodeID, TargetPurposePreflight, now)
		if captureErr != nil {
			return captureErr
		}
		return validateGuidedParent(ctx, tx, request.TargetNodeID, parent, request.split)
	})
	if err != nil {
		if err == ErrSplitTargetUnavailable && ctx.Err() == nil {
			return RecoveryPlanTargetEnumeration{}, err
		}
		return RecoveryPlanTargetEnumeration{}, recoveryPlanTargetEnumerationError(ctx, err)
	}
	observation, err := observeGuidedDirectTarget(ctx, candidate, parent, leaf)
	identity, availableBytes, availableInodes := observation.identity, observation.freeBytes, observation.freeInodes
	requiredBytes, requiredInodes, ok := recoveryPlanTargetRequirements(request)
	// Split plans measure each actual manifest (including shared images) in
	// prepareSplitPlan and LoadGuidedSplit. The logical point remains whole.
	if err != nil || !ok || observation.authenticatedNodeIdentity == "" || !request.split && (availableBytes < uint64(requiredBytes) || availableInodes < uint64(requiredInodes)) ||
		identity.Inode == 0 || identity.MountID == 0 {
		return RecoveryPlanTargetEnumeration{}, diagnosePreflightFailure(ctx, "", "target_state", err, recoveryPlanTargetEnumerationError(ctx, err))
	}
	if request.directPlanID != "" && (saved.ParentDevice != identity.Device || saved.ParentInode != identity.Inode || saved.ParentMountID != identity.MountID) {
		return RecoveryPlanTargetEnumeration{}, ErrRecoveryTargetChanged
	}
	digest, err := settings.RecoveryTargetRootLocatorDigest(request.TargetNodeID, request.TargetRootID, parent)
	if err != nil {
		return RecoveryPlanTargetEnumeration{}, ErrRecoveryTargetUnavailable
	}
	rootRevision := guidedDirectRootRevision(digest, identity, observation.authenticatedNodeIdentity)
	filesystemRevision := framedDigest("xirang/recovery/guided-direct-filesystem/v1", strconv.FormatUint(identity.Device, 10), strconv.FormatUint(identity.MountID, 10))
	root := RecoveryEligibilityTargetRootSnapshot{LocatorDigest: digest}
	products, err := enumerateRecoveryPlanTargetOperations(ctx, nil, root, recoveryEligibilityTargetState{}, request)
	if err != nil {
		return RecoveryPlanTargetEnumeration{}, err
	}
	anchor := request.Items[0].TargetRelativeLocator
	pathDigest, err := TargetPathDigest(request.TargetRootID, digest, anchor)
	if err != nil {
		return RecoveryPlanTargetEnumeration{}, ErrRecoveryTargetUnavailable
	}
	return RecoveryPlanTargetEnumeration{Target: TargetBinding{Mode: request.TargetMode, NodeID: request.TargetNodeID, RootID: request.TargetRootID,
		EncryptedRelativePath: anchor, RootLocatorDigest: digest, PathDigest: pathDigest,
		BaseNodeRevision: candidate.revisions.NodeRevision, CredentialScopeRevision: candidate.revisions.CredentialRevision,
		RootRevision: rootRevision, FilesystemRevision: filesystemRevision}, TargetRevision: rootRevision,
		Node: RecoveryPlanTargetNodeEvidence{Registered: true, Online: true, Authorized: true}, Operations: products,
		directTarget: &guidedDirectTargetCandidate{parent: parent, leaf: leaf, identity: identity, credential: candidate}}, nil
}

// ReplayGuidedDirectPlan resolves a committed receipt before any absence
// probe. The frozen source selection and exact destination still have to match.
func (service *PlanService) ReplayGuidedDirectPlan(ctx context.Context, intent CreatePlanIntentRequest) (CreatePlanResult, bool, error) {
	if service == nil || service.db == nil || validateCreatePlanIntent(intent) != nil || intent.AbsoluteDestination == "" {
		return CreatePlanResult{}, false, ErrInvalidRecoveryPlan
	}
	key := planIdempotencyKeyDigest(intent.RequesterID, intent.Endpoint, intent.IdempotencyKey)
	var plan model.BackupAssetRecoveryPlan
	result := service.db.WithContext(ctx).Where("requester_id = ? AND endpoint = ? AND idempotency_key_digest = ?", intent.RequesterID, intent.Endpoint, key).Limit(1).Find(&plan)
	if result.Error != nil {
		return CreatePlanResult{}, false, ErrRecoveryPlanUnavailable
	}
	if result.RowsAffected == 0 {
		return CreatePlanResult{}, false, nil
	}
	if (plan.DatabaseTargetNodeID != 0) != (intent.DatabaseTarget != nil) {
		return CreatePlanResult{}, false, ErrPlanIdempotencyConflict
	}
	if y := intent.DatabaseTarget; y != nil {
		stored, err := readSplitTarget(ctx, service.db, plan.ID, plan.DatabaseTargetNodeID)
		if err != nil || stored.Y.NodeID != y.NodeID || stored.Y.Directory != y.Directory {
			return CreatePlanResult{}, false, ErrPlanIdempotencyConflict
		}
	}
	target, scoped, err := loadGuidedTargetTx(ctx, service.db, plan)
	parent, leaf, valid := splitGuidedAbsoluteDestination(intent.AbsoluteDestination)
	if err != nil || !scoped || !valid || plan.EncryptedTargetRootLocator != parent || target.EncryptedLeaf != leaf ||
		plan.TargetNodeID != intent.TargetNodeID || plan.RepositoryID != intent.RepositoryID ||
		plan.RecoveryPointID != intent.RecoveryPointID || plan.CatalogGenerationID != intent.CatalogGenerationID {
		return CreatePlanResult{}, false, ErrPlanIdempotencyConflict
	}
	validator, err := NewSourceValidator(service.db)
	if err != nil {
		return CreatePlanResult{}, false, ErrRecoveryPlanUnavailable
	}
	refs := make([]backupasset.AssetRef, len(intent.EntryIDs))
	for index, entryID := range intent.EntryIDs {
		refs[index] = backupasset.AssetRef{RecoveryPointID: intent.RecoveryPointID, EntryID: entryID}
	}
	selection, err := validator.FreezeSelection(ctx, SourceSelectionRequest{RepositoryID: intent.RepositoryID,
		RecoveryPointID: intent.RecoveryPointID, CatalogGenerationID: intent.CatalogGenerationID,
		AssetRefs: refs, MaxItems: int(service.policy.effectiveSelectionLimit()), TargetMode: TargetModeIsolated})
	if err != nil {
		return CreatePlanResult{}, false, err
	}
	if selection.wholeTree != plan.WholeTree || selection.SelectionDigest != plan.SelectionDigest || selection.SourceRevisionDigest != plan.SourceRevisionDigest || !PlanState(plan.State).Valid() {
		return CreatePlanResult{}, false, ErrPlanIdempotencyConflict
	}
	return CreatePlanResult{PlanID: plan.ID, State: PlanState(plan.State), Replay: true}, true, nil
}

// newRecoveryTargetSessionBindingTx carries the companion's immutable
// provenance into the private permit used for target effects and cleanup.
func newRecoveryTargetSessionBindingTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan) (recoveryTargetSessionBinding, error) {
	binding, err := newRecoveryTargetSessionBinding(plan)
	if err != nil {
		return binding, err
	}
	if plan.Endpoint != GuidedPlanEndpoint {
		return binding, nil
	}
	target, scoped, err := loadGuidedTargetTx(ctx, tx, plan)
	if err != nil {
		return recoveryTargetSessionBinding{}, err
	}
	if !scoped {
		return binding, nil
	}
	binding.Direct = true
	binding.DirectLeaf = target.EncryptedLeaf
	binding.ParentDevice = target.ParentDevice
	binding.ParentInode = target.ParentInode
	binding.ParentMountID = target.ParentMountID
	binding.bindingDigest = binding.digest()
	return binding, nil
}

// recoveryWorkspaceLocatorTx derives the workspace namespace from the exact
// persisted companion, never from the identifier alone.
func recoveryWorkspaceLocatorTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan, jobID string) (string, error) {
	if ctx == nil || tx == nil || !validOpaqueID(jobID) {
		return "", ErrRecoveryTargetUnavailable
	}
	directory := recoveryWorkspaceLocatorDirectory
	if plan.Endpoint == GuidedPlanEndpoint {
		_, scoped, err := loadGuidedTargetTx(ctx, tx, plan)
		if err != nil {
			return "", err
		}
		if scoped {
			directory = guidedWorkspaceLocatorDirectory
		}
	}
	return directory + "/" + jobID, nil
}

// loadGuidedTargetTx resolves a scoped target only from its exact durable plan.
// A root ID supplied by a caller is never sufficient to confer this authority.
// Absence means an ordinary registered target; a malformed companion is an
// error, not a reason to fall back to the registry.
func loadGuidedTargetTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan) (model.BackupAssetGuidedTarget, bool, error) {
	var target model.BackupAssetGuidedTarget
	if ctx == nil || tx == nil || !validOpaqueID(plan.ID) {
		return target, false, ErrRecoveryTargetUnavailable
	}
	result := tx.WithContext(ctx).Where("plan_id = ?", plan.ID).Limit(1).Find(&target)
	if result.Error != nil {
		return model.BackupAssetGuidedTarget{}, false, ErrRecoveryTargetUnavailable
	}
	if result.RowsAffected == 0 {
		return model.BackupAssetGuidedTarget{}, false, nil
	}
	if result.RowsAffected != 1 || ValidateGuidedTarget(plan, target) != nil {
		return model.BackupAssetGuidedTarget{}, false, ErrRecoveryTargetUnavailable
	}
	return target, true, nil
}

// ValidateGuidedTarget checks the same immutable direct-target evidence for batch readers.
func ValidateGuidedTarget(plan model.BackupAssetRecoveryPlan, target model.BackupAssetGuidedTarget) error {
	parent, leaf, valid := splitGuidedAbsoluteDestination(plan.EncryptedTargetRootLocator + "/" + target.EncryptedLeaf)
	digest, err := settings.RecoveryTargetRootLocatorDigest(plan.TargetNodeID, plan.TargetRootID, plan.EncryptedTargetRootLocator)
	if plan.Endpoint != GuidedPlanEndpoint ||
		TargetMode(plan.TargetMode) != TargetModeIsolated || ConflictPolicy(plan.ConflictPolicy) != ConflictFailOnConflict ||
		target.PlanID != plan.ID || target.TargetNodeID != plan.TargetNodeID || target.TargetRootID != plan.TargetRootID ||
		!strings.HasPrefix(target.TargetRootID, "guided-") || len(target.TargetRootID) != 32 ||
		!valid || parent != plan.EncryptedTargetRootLocator || leaf != target.EncryptedLeaf ||
		err != nil || digest != plan.RootLocatorDigest || target.ParentInode == 0 || target.ParentMountID == 0 {
		return ErrRecoveryTargetUnavailable
	}
	return nil
}
