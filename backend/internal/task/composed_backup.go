package task

import (
	"context"
	"fmt"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task/executor"
)

// Resolve only nodes still assigned by the persisted task. The request's
// primary node cannot supply credentials for another source.
func (m *Manager) composedNodes(task model.Task) executor.ComposedNodeResolver {
	return func(ctx context.Context, id uint) (model.Node, error) {
		var node model.Node
		authorized := m.db.WithContext(ctx).Table("task_backup_source_nodes AS refs").
			Select("refs.node_id").Joins("JOIN tasks ON tasks.id = refs.task_id").
			Where("refs.task_id = ? AND tasks.archived_at IS NULL AND tasks.node_id = ? AND tasks.backup_sources_json = ?", task.ID, task.NodeID, task.BackupSourcesJSON)
		err := m.db.WithContext(ctx).Preload("SSHKey").Where("archived = ? AND id IN (?)", false, authorized).First(&node, id).Error
		if err != nil {
			return model.Node{}, fmt.Errorf("%w: composed source node unavailable", backupasset.ErrForbidden)
		}
		return node, nil
	}
}

func (m *Manager) loadComposedCredential(ctx context.Context, id uint) (model.AppCredential, error) {
	var credential model.AppCredential
	err := m.db.WithContext(ctx).First(&credential, id).Error
	return credential, err
}

func (m *Manager) requireComposedActivation(taskEntity model.Task) error {
	config, err := ParseRsyncPublicationConfigV1(taskEntity.ExecutorConfig)
	if err != nil || config.PublicationMode != backupasset.PublicationVersionedFullCopy {
		return fmt.Errorf("%w: 多来源备份需先完成存储设置", backupasset.ErrConflict)
	}
	var count int64
	err = m.db.Model(&model.TaskRepositoryLink{}).
		Where("task_id = ? AND publication_mode = ? AND unlinked_at IS NULL", taskEntity.ID, string(config.PublicationMode)).
		Count(&count).Error
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("%w: 多来源备份需先完成存储设置", backupasset.ErrConflict)
	}
	return nil
}
