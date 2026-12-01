package task

import (
	"context"
	"fmt"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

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
