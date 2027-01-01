package recovery

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/model"
)

// beginFile authorizes one private file and pins its delivery CAS revision.
// During that stream recheck revocable facts only. The full file permit still
// observes the source, selection, target and security evidence at the boundaries.
func (l *splitLaunch) validateUploadChunk(ctx context.Context) error {
	c, claim := l.coordinator, l.claim
	if l.uploadRevision == 0 || !validRecoveryWorkerClaim(claim) || !c.now().Before(claim.AbsoluteDeadline) {
		return ErrRecoveryWorkerFenceLost
	}
	return c.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Session(&gorm.Session{})
		var plan model.BackupAssetRecoveryPlan
		if err := locked.Select("id, state, binding_digest, target_node_id, database_target_node_id, recovery_point_id").Take(&plan, "id = ?", l.x.PlanID).Error; err != nil {
			return err
		}
		if plan.State != string(PlanStateExecuted) || plan.BindingDigest != l.x.PlanBindingDigest || plan.TargetNodeID != l.target.X.NodeID || plan.DatabaseTargetNodeID != l.target.Y.NodeID || plan.DatabaseTargetNodeID == 0 {
			return ErrRecoveryWorkerFenceLost
		}
		var job model.BackupAssetRecoveryJob
		if err := locked.Select("id, plan_id, plan_binding_digest, state, transition_revision, target_node_id, authority_grant_id, authority_binding_digest, authority_consumed_at, authority_expires_at").Take(&job, "id = ?", claim.JobID).Error; err != nil {
			return err
		}
		if job.State != string(JobStateRunning) || job.TransitionRevision != claim.TransitionRevision || job.PlanBindingDigest != plan.BindingDigest || job.PlanID != plan.ID {
			return ErrRecoveryWorkerFenceLost
		}
		var grant model.BackupAssetRecoveryGrant
		if err := locked.Select("binding_digest, consumed_at, expires_at, revoked_at, authority_category").Take(&grant, "id = ? AND plan_id = ?", job.AuthorityGrantID, plan.ID).Error; err != nil {
			return err
		}
		// Admission has already consumed the grant. Its execution deadline is
		// the one bound to the source lease, not the preview's expiry time.
		if grant.RevokedAt != nil || grant.ConsumedAt == nil || !grant.ConsumedAt.Equal(job.AuthorityConsumedAt) || !grant.ExpiresAt.Equal(job.AuthorityExpiresAt) || grant.BindingDigest != job.AuthorityBindingDigest || grant.AuthorityCategory != string(AuthorityWrite) {
			return ErrRecoveryWorkerFenceLost
		}
		var source model.RecoveryPointLease
		if err := locked.Take(&source, "id = ?", claim.SourceFence.LeaseID).Error; err != nil {
			return err
		}
		var node model.BackupAssetRecoveryNodeLease
		if err := locked.Take(&node, "id = ?", claim.NodeLeaseID).Error; err != nil {
			return err
		}
		var attempt model.BackupAssetRecoveryAttempt
		if err := locked.Take(&attempt, "id = ?", claim.AttemptID).Error; err != nil {
			return err
		}
		if !attempt.MutationArmed || !matchesRecoveryLeasePlan(plan, job, node) || !source.AbsoluteDeadline.Equal(claim.AbsoluteDeadline) {
			return ErrRecoveryWorkerFenceLost
		}
		if err := revalidateGuidedEligibilityDeliveryTx(ctx, tx, job.ID, l.uploadRevision); err != nil {
			return err
		}
		// Use the same node order as split admission. Do not serialize the
		// whole manifest or reconnect to either SSH server for a chunk.
		x, y := &l.target.X, &l.target.Y
		if x.NodeID > y.NodeID {
			x, y = y, x
		}
		for _, side := range []*splitEndpoint{x, y} {
			if _, err := side.credential(ctx, tx, plan.ID, TargetPurposeWrite, c.now().UTC()); err != nil {
				return err
			}
		}
		now := c.now().UTC()
		if !matchesCurrentRecoverySourceFence(source, claim.SourceFence, plan.RecoveryPointID, now) || !matchesCurrentRecoveryNodeFence(node, claim, job, now) || !matchesCurrentRecoveryAttemptFence(attempt, claim, now) {
			return ErrRecoveryWorkerFenceLost
		}
		return ctx.Err()
	})
}
