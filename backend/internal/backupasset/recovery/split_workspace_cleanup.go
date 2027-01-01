package recovery

import (
	"context"
	"path"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/model"
)

// splitCleanupStateTx loads the frozen split authority and the encrypted
// delivery receipt while the caller holds the job and cleanup lease locks.
func splitCleanupStateTx(ctx context.Context, tx *gorm.DB, job model.BackupAssetRecoveryJob, node model.BackupAssetRecoveryNodeLease) (*splitTarget, model.BackupAssetRecoveryDelivery, guidedReceipts, error) {
	var delivery model.BackupAssetRecoveryDelivery
	var receipts guidedReceipts
	if _, err := recoveryLeasePlanTx(ctx, tx, job, node); err != nil {
		return nil, delivery, receipts, ErrRecoveryResultCleanupConflict
	}
	var plan model.BackupAssetRecoveryPlan
	loaded := tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where("id = ?", job.PlanID).Limit(1).Find(&plan)
	if loaded.Error != nil {
		return nil, delivery, receipts, loaded.Error
	}
	if loaded.RowsAffected != 1 || !matchesRecoveryLeasePlan(plan, job, node) {
		return nil, delivery, receipts, ErrRecoveryResultCleanupConflict
	}
	if plan.DatabaseTargetNodeID == 0 {
		return nil, delivery, receipts, nil
	}
	row, err := splitTargetForPlanTx(tx.WithContext(ctx), plan)
	if err != nil {
		return nil, delivery, receipts, err
	}
	target, err := decodeSplitTarget(row, plan.ID, plan.DatabaseTargetNodeID)
	if err != nil || plan.Endpoint != GuidedPlanEndpoint || plan.TargetMode != string(TargetModeIsolated) ||
		target.X.NodeID != plan.TargetNodeID || target.X.RootID != plan.TargetRootID ||
		target.X.RootRevision != plan.RootRevision || path.Dir(target.X.Directory) != plan.EncryptedTargetRootLocator ||
		target.SelectionDigest != plan.SelectionDigest {
		return nil, delivery, receipts, ErrRecoveryResultCleanupConflict
	}
	delivery, found, err := loadGuidedDeliveryTx(ctx, tx, plan, job)
	if err != nil {
		return nil, delivery, receipts, err
	}
	if !found {
		return nil, delivery, receipts, ErrRecoveryResultCleanupConflict
	}
	receipts, err = readGuidedReceipts(delivery)
	if err != nil {
		return nil, delivery, receipts, err
	}
	s := receipts.Split
	if s == nil || s.TargetDigest != target.digest() || s.NodeID != target.Y.NodeID ||
		s.Directory != target.Y.Directory || s.NetworkID != target.Y.Network.ID || delivery.LaunchManifestDigest != target.ManifestDigest ||
		(s.Workspace && (s.Inspection == nil || s.Inspection.Identity.Root != target.Y.Parent || s.Inspection.Identity.Parent != target.Y.Parent)) {
		return nil, delivery, receipts, ErrRecoveryResultCleanupConflict
	}
	return target, delivery, receipts, nil
}

// Publication moves the payload out of the workspace. A later lost launch
// response cannot invalidate a completed cleanup or authorize another delete.
func splitCleanupEvidence(r guidedReceipts) (bool, error) {
	s := r.Split
	if s == nil {
		return false, ErrRecoveryResultCleanupConflict
	}
	pending := s.Pending != "" || r.PendingEffect != nil
	if pending && !s.Cleaned {
		return false, ErrGuidedDeliveryUnknown
	}
	if !s.Workspace {
		if s.Marker != "" || s.Inspection != nil || s.Payload != nil || len(s.Files) != 0 || s.Publication != nil || s.Cleaned {
			return false, ErrRecoveryResultCleanupConflict
		}
		return true, nil
	}
	if !validDigest(s.Marker) || s.Inspection == nil || !guidedInspectionValid(*s.Inspection) {
		return false, ErrRecoveryResultCleanupConflict
	}
	if pending {
		if !validGuidedDatabaseState(r) || s.Payload == nil || s.Publication == nil || r.Publication == nil ||
			!guidedIdentityValid(r.Publication.Identity) || len(s.Files) != 0 || len(r.Effects) != 0 {
			return false, ErrRecoveryResultCleanupConflict
		}
		if s.Pending != "" {
			if s.Pending != "pg_verify" || r.PendingEffect != nil || r.EffectClaimDigest != "" {
				return false, ErrGuidedDeliveryUnknown
			}
		} else if !validGuidedEffect(*r.PendingEffect) || !validDigest(r.EffectClaimDigest) ||
			(r.PendingEffect.Kind != guidedLaunchPGImport && r.PendingEffect.Kind != GuidedLaunchComposeUp) {
			return false, ErrGuidedDeliveryUnknown
		}
	}
	return s.Cleaned, nil
}

// splitCleanupConfirmedTx runs before the final workspace CAS. The caller holds
// the job and live node-lease locks; it must invoke this before releasing them.
func splitCleanupConfirmedTx(ctx context.Context, tx *gorm.DB, job model.BackupAssetRecoveryJob, node model.BackupAssetRecoveryNodeLease) error {
	target, _, receipts, err := splitCleanupStateTx(ctx, tx, job, node)
	if err != nil || target == nil {
		return err
	}
	confirmed, err := splitCleanupEvidence(receipts)
	if err != nil {
		return err
	}
	if !confirmed {
		return ErrRecoveryResultCleanupConflict
	}
	return nil
}

// confirmSplitCleanup records the dispatch before contacting Y and records its
// receipt afterwards. Failure or loss after dispatch leaves the pending record.
func (service *ResultLifecycleService) confirmSplitCleanup(ctx context.Context, claim RecoveryWorkspaceCleanupClaim) error {
	ctx = nonNilRecoveryContext(ctx)
	// Cleanup is not part of the terminal delivery attempt. Preserve its
	// historical progress even if the caller carries a live tracker.
	ctx = context.WithValue(ctx, guidedProgressContextKey{}, struct{}{})
	ctx = context.WithValue(ctx, guidedProgressRegistryKey{}, struct{}{})
	if service == nil || service.db == nil || service.now == nil || !validRecoveryWorkspaceCleanupClaim(claim) || claim.Phase != CleanupPhaseDeleted {
		return ErrInvalidResultLifecycle
	}
	var request GuidedDeliveryRequest
	var receipt splitDeliveryReceipt
	var dispatch, planID string
	transaction := func(ctx context.Context, fn func(*gorm.DB, *splitTarget, model.BackupAssetRecoveryDelivery, *guidedReceipts) error) error {
		return service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			now := service.now().UTC()
			var job model.BackupAssetRecoveryJob
			loaded := tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where("id = ?", claim.JobID).Limit(1).Find(&job)
			if loaded.Error != nil {
				return loaded.Error
			}
			if now.IsZero() || loaded.RowsAffected != 1 || !currentRecoveryWorkspaceCleanupClaim(job, claim, CleanupPhaseDeleted, now) {
				return ErrRecoveryResultCleanupConflict
			}
			node, err := lockRecoveryCleanupNodeLeaseTx(ctx, tx, job.ID, job.TargetNodeID, claim.WorkerID, claim.NodeLeaseID, claim.NodeFence, claim.LeaseExpiresAt, now)
			if err != nil {
				return err
			}
			planID = job.PlanID
			target, delivery, receipts, err := splitCleanupStateTx(ctx, tx, job, node)
			if err != nil {
				return err
			}
			return fn(tx, target, delivery, &receipts)
		})
	}
	err := transaction(ctx, func(tx *gorm.DB, target *splitTarget, delivery model.BackupAssetRecoveryDelivery, r *guidedReceipts) error {
		if target == nil {
			return nil
		}
		confirmed, err := splitCleanupEvidence(*r)
		if err != nil || confirmed {
			return err
		}
		if service.splitCleanup == nil {
			return ErrRecoveryTargetUnavailable
		}
		if _, err := target.Y.credential(ctx, tx, planID, TargetPurposeCleanup, service.now().UTC()); err != nil {
			return err
		}
		x := GuidedDeliveryRequest{JobID: claim.JobID, PlanID: planID, PlanBindingDigest: targetBindingForCleanup(tx, ctx, planID), DatabaseNodeID: target.Y.NodeID, IntentDigest: delivery.IntentDigest, Management: r.Management, LaunchManifestDigest: delivery.LaunchManifestDigest}
		if !validDigest(x.PlanBindingDigest) {
			return ErrRecoveryResultCleanupConflict
		}
		request = target.request(x)
		dispatch = framedDigest("xirang/recovery/split-cleanup-claim/v1", claim.JobID, claim.WorkerID, claim.NodeLeaseID, strconv.FormatUint(claim.NodeFence, 10), strconv.FormatUint(claim.CleanupFence, 10), strconv.FormatUint(claim.CleanupAttempt, 10), r.Split.Marker)
		receipt = *r.Split
		if err := r.Split.begin("cleanup", dispatch); err != nil {
			return err
		}
		return saveGuidedDeliveryTx(ctx, tx, delivery, delivery.Phase, *r, delivery.PublicationEvidenceDigest, delivery.PublishedAt, delivery.FailureCode, service.now().UTC())
	})
	if err != nil || dispatch == "" {
		return err
	}
	validate := func(ctx context.Context) error {
		return transaction(ctx, func(tx *gorm.DB, target *splitTarget, delivery model.BackupAssetRecoveryDelivery, r *guidedReceipts) error {
			if target == nil || r.Split.Pending != "cleanup" || r.Split.ClaimDigest != dispatch || r.PendingEffect != nil || r.Split.Cleaned || r.Split.Marker != receipt.Marker || r.Split.PublicationDigest != receipt.PublicationDigest {
				return ErrRecoveryResultCleanupConflict
			}
			_, err := target.Y.credential(ctx, tx, planID, TargetPurposeCleanup, service.now().UTC())
			return err
		})
	}
	permit := GuidedDeliveryPermit{request: request, validate: validate}
	if err := service.splitCleanup(ctx, permit, request, nil, &receipt); err != nil {
		return ErrGuidedDeliveryUnknown
	}
	return transaction(ctx, func(tx *gorm.DB, target *splitTarget, delivery model.BackupAssetRecoveryDelivery, r *guidedReceipts) error {
		if target == nil || r.PendingEffect != nil || r.Split.Marker != receipt.Marker || r.Split.PublicationDigest != receipt.PublicationDigest {
			return ErrRecoveryResultCleanupConflict
		}
		if err := r.Split.finish("cleanup", dispatch); err != nil {
			return err
		}
		r.Split.Cleaned = true
		return saveGuidedDeliveryTx(ctx, tx, delivery, delivery.Phase, *r, delivery.PublicationEvidenceDigest, delivery.PublishedAt, delivery.FailureCode, service.now().UTC())
	})
}

func targetBindingForCleanup(tx *gorm.DB, ctx context.Context, planID string) string {
	var plan model.BackupAssetRecoveryPlan
	if err := tx.WithContext(ctx).Select("binding_digest").Where("id = ?", planID).Take(&plan).Error; err != nil {
		return ""
	}
	return plan.BindingDigest
}
