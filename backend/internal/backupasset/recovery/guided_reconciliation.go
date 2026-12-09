package recovery

import (
	"context"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

// With no registered roots, a durable job is safe to resume only if its
// exact guided companion remains available for the per-job cleanup owner.
func (service *RecoveryReconciliationService) validateUnregisteredScopedJobs(ctx context.Context) error {
	return service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var jobs []model.BackupAssetRecoveryJob
		if err := tx.WithContext(ctx).
			Where(recoveryReconciliationNonTombstoneJobScope,
				string(WorkspacePhaseCleaned), string(CleanupPhaseTombstoned),
				string(ResultSetStateCleaned), string(CleanupPhaseTombstoned)).
			Where(`NOT (workspace_phase = 'none'
				AND state IN ('succeeded', 'degraded', 'needs_attention', 'failed', 'canceled')
				AND workspace_marker_binding_digest = '' AND workspace_owner = '' AND workspace_fence = 0
				AND workspace_marker_validation_attempt_id = '' AND workspace_marker_validation_attempt_fence = 0
				AND workspace_marker_validation_node_fence = 0 AND plaintext_deadline IS NULL
				AND workspace_cleanup_phase = 'claimed' AND workspace_cleanup_owner = ''
				AND workspace_cleanup_lease_expires_at IS NULL AND workspace_cleanup_fence = 0
				AND workspace_cleanup_node_lease_id IS NULL AND workspace_cleanup_node_fence = 0
				AND workspace_cleanup_attempt = 0
				AND NOT EXISTS (SELECT 1 FROM backup_asset_recovery_result_sets AS rs WHERE rs.job_id = backup_asset_recovery_jobs.id)
				AND NOT EXISTS (SELECT 1 FROM backup_asset_recovery_results AS r WHERE r.job_id = backup_asset_recovery_jobs.id))`).
			Order("id ASC").Limit(recoveryReconciliationExpectedLimit + 1).Find(&jobs).Error; err != nil || len(jobs) > recoveryReconciliationExpectedLimit {
			return ErrRecoveryReconciliationUnavailable
		}
		for _, job := range jobs {
			var plan model.BackupAssetRecoveryPlan
			loaded := tx.WithContext(ctx).Where("id = ?", job.PlanID).Limit(1).Find(&plan)
			if loaded.Error != nil || loaded.RowsAffected != 1 || plan.ID != job.PlanID ||
				plan.TargetNodeID != job.TargetNodeID || plan.TargetRootID != job.TargetRootID ||
				plan.RootLocatorDigest != job.RootLocatorDigest || plan.BindingDigest != job.PlanBindingDigest ||
				TargetMode(job.TargetMode) != TargetModeIsolated {
				return ErrRecoveryReconciliationUnavailable
			}
			_, scoped, err := loadGuidedTargetTx(ctx, tx, plan)
			if err != nil || !scoped {
				return ErrRecoveryReconciliationUnavailable
			}
			locator, err := recoveryWorkspaceLocatorTx(ctx, tx, plan, job.ID)
			if err != nil || job.EncryptedWorkspaceRelativeLocator != locator ||
				job.WorkspaceBindingDigest != recoveryWorkspaceBindingDigest(plan, job.ID, locator) {
				return ErrRecoveryReconciliationUnavailable
			}
		}
		return nil
	})
}
