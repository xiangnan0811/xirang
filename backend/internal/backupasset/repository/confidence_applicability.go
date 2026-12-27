package repository

import (
	"context"
	"errors"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

// ConfidenceManagedRsyncBinding is a non-secret summary of the validated
// current binding, scoped to the caller's read snapshot.
type ConfidenceManagedRsyncBinding struct {
	repositoryID string
	linkID       string
	taskID       uint
	rootDigest   string
}

// LoadConfidenceManagedRsyncBinding validates the persisted binding once for
// a task. It performs no provider or filesystem IO.
func LoadConfidenceManagedRsyncBinding(ctx context.Context, db *gorm.DB, taskID uint) (ConfidenceManagedRsyncBinding, bool, error) {
	runtime, err := loadExactManagedRsyncPublicationRuntime(ctx, db, taskID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, backupasset.ErrNotFound) ||
			errors.Is(err, backupasset.ErrConflict) || errors.Is(err, backupasset.ErrForbidden) || errors.Is(err, backupasset.ErrInvalidState) {
			return ConfidenceManagedRsyncBinding{}, false, nil
		}
		return ConfidenceManagedRsyncBinding{}, false, err
	}
	var bindings []model.RepositoryAccessBinding
	if err := db.WithContext(ctx).Select("id", "revoked_at").Where("repository_id = ? AND status = ?", runtime.repository.ID, bindingStatusActive).Limit(2).Find(&bindings).Error; err != nil {
		return ConfidenceManagedRsyncBinding{}, false, err
	}
	if len(bindings) != 1 || bindings[0].RevokedAt != nil {
		return ConfidenceManagedRsyncBinding{}, false, nil
	}
	return ConfidenceManagedRsyncBinding{repositoryID: runtime.repository.ID, linkID: runtime.link.ID, taskID: taskID, rootDigest: runtime.binding.ManagedRootIdentityDigest}, true, nil
}

// Applicable checks a point against an already validated binding.
func (binding ConfidenceManagedRsyncBinding) Applicable(point model.RecoveryPoint) bool {
	if point.RepositoryID != binding.repositoryID || point.ProducingTaskID == nil || *point.ProducingTaskID != binding.taskID {
		return false
	}
	lineage, err := backupasset.DecodePublicationLineage(point.LineageJSON)
	if err != nil || lineage.TaskRepositoryLinkID != binding.linkID || lineage.TaskID != binding.taskID || point.ProducingTaskRunID == nil || lineage.TaskRunID != *point.ProducingTaskRunID {
		return false
	}
	proof, err := backupasset.DecodePublicationConsistency(point.ConsistencyJSON)
	return err == nil && proof.Provider == backupasset.ProviderRsync && proof.RepositoryIdentityDigest == binding.rootDigest && proof.ProviderCommitDigest != ""
}
