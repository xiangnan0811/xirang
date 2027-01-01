package recovery

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
)

// ValidateSplitBackupSSHTx is called with both target nodes already locked.
// Reserve managed keys in a stable order, even when two nodes share one key.
// The same snapshot logic used by delivery also covers password and inline
// key changes. Recovery scope alone does not grant task_backup.
func ValidateSplitBackupSSHTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan, yRevision string) error {
	if plan.TargetNodeID == 0 || plan.DatabaseTargetNodeID == 0 || plan.TargetNodeID == plan.DatabaseTargetNodeID {
		return ErrSplitTargetUnavailable
	}
	nodes := []uint{plan.TargetNodeID, plan.DatabaseTargetNodeID}
	keys := tx.WithContext(ctx).Model(&model.Node{}).Select("ssh_key_id").Where("id IN ? AND ssh_key_id IS NOT NULL", nodes)
	var locked []uint
	if err := tx.WithContext(ctx).Model(&model.SSHKey{}).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where("id IN (?)", keys).Order("id ASC").Pluck("id", &locked).Error; err != nil {
		return err
	}
	expected := [2]string{plan.CredentialScopeRevision, yRevision}
	for i, nodeID := range nodes {
		current, err := captureGuidedCredentialSnapshotTx(ctx, tx, nodeID, TargetPurposeVerify, time.Now().UTC())
		if err != nil || current.revisions.CredentialRevision != expected[i] {
			return ErrSplitTargetUnavailable
		}
		if key := current.node.SSHKey; key != nil && sshutil.ValidateSSHKeyScope(*key, current.node, sshutil.PurposeTaskBackup) != nil {
			return ErrSplitTargetUnavailable
		}
	}
	return nil
}
