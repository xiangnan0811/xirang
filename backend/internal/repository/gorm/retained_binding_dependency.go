package gorm

import (
	"fmt"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/repository/bindingcodec"
	"xirang/backend/internal/model"
	"xirang/backend/internal/repository"

	"gorm.io/gorm"
)

// retainedBindingDependency must run after the nodes and their Tasks have been
// locked. It uses ordinary reads: deletion must never wait for the repository
// locks held by publication and lifecycle operations while holding node locks.
func retainedBindingDependency(tx *gorm.DB, ids []uint) (*repository.NodeDeletionDependency, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	states := []string{
		string(backupasset.RecoveryPointPreparing), string(backupasset.RecoveryPointVerifying),
		string(backupasset.RecoveryPointCommitted), string(backupasset.RecoveryPointDegraded),
		string(backupasset.RecoveryPointExpiring), string(backupasset.RecoveryPointPurgeBlocked),
	}
	// Connect creates a native link for the binding owner, and archive keeps
	// its Task ID on that historical link. Restrict decoding to repositories
	// linked to an affected Task, including unlinked and archived history.
	candidateRepositories := tx.Table("task_repository_links").Select("task_repository_links.repository_id").
		Joins("JOIN tasks AS candidate_tasks ON candidate_tasks.id = task_repository_links.task_id").
		Where("candidate_tasks.node_id IN ? AND task_repository_links.publication_mode = ?", ids, backupasset.PublicationNativeSnapshot)
	var bindings []model.RepositoryAccessBinding
	if err := tx.Where("status = ? AND repository_id IN (?)", "active",
		tx.Model(&model.BackupRepository{}).Select("id").Where("provider_kind = ? AND version_mode = ?", backupasset.ProviderRestic, backupasset.VersionNativeSnapshot).
			Where("id IN (?)", candidateRepositories).
			Where("id IN (?)", tx.Model(&model.RecoveryPoint{}).Select("repository_id").Where("semantics = ? AND state IN ?", backupasset.PointNativeSnapshot, states)),
	).Order("repository_id").Find(&bindings).Error; err != nil {
		return nil, fmt.Errorf("load retained Restic bindings: %w", err)
	}
	for _, binding := range bindings {
		document, err := bindingcodec.Decode(binding.EncryptedConfig)
		if err != nil {
			return nil, fmt.Errorf("decode retained Restic binding: %w", err)
		}
		if document.Provider != backupasset.ProviderRestic {
			continue
		}
		var owner model.Task
		if err := tx.Select("node_id").Where("id = ? AND node_id IN ?", document.TaskID, ids).Limit(1).Find(&owner).Error; err != nil {
			return nil, fmt.Errorf("load retained Restic binding owner: %w", err)
		}
		if owner.NodeID == 0 {
			continue
		}
		var point model.RecoveryPoint
		result := tx.Select("id").Where("repository_id = ? AND semantics = ? AND state IN ?", binding.RepositoryID, backupasset.PointNativeSnapshot, states).Order("id").Limit(1).Find(&point)
		if result.Error != nil {
			return nil, fmt.Errorf("load retained Restic point: %w", result.Error)
		}
		if result.RowsAffected != 0 {
			return &repository.NodeDeletionDependency{NodeID: owner.NodeID, TaskID: document.TaskID, PointID: point.ID, Kind: "repository_binding"}, nil
		}
	}
	return nil, nil
}
