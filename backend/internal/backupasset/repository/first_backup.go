package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
)

// authorizePristineResticBackup only opens the existing legacy executor for a
// current, administrator-approved run before this installation has managed
// history. The admission token remains held for the whole execution.
func (service *PublicationService) authorizePristineResticBackup(ctx context.Context, run publication.Run, previous *autoLinkGrant, identity string) (autoLinkGrant, error) {
	var authorized autoLinkGrant
	err := service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := authoritylock.LockAutomation(ctx, tx); err != nil {
			return err
		}
		tombstones := service.history.tombstones
		if _, ok := tombstones.(*lifecycleManagedHistoryTombstones); ok {
			tombstones = &lifecycleManagedHistoryTombstones{db: tx}
		}
		resolver, err := NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: tx, Tombstones: tombstones})
		if err != nil {
			return err
		}
		hasHistory, err := resolver.HasInstallationManagedHistory(ctx)
		if err != nil {
			return err
		}
		if hasHistory {
			return newLegacyFallbackBlocked("installation_managed_history")
		}
		var current model.Task
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Preload("Node.SSHKey").Where("archived_at IS NULL").First(&current, run.Task.ID).Error; err != nil {
			return err
		}
		if current.Node.Archived || bindingProviderForTask(current) != backupasset.ProviderRestic {
			return fmt.Errorf("%w: first backup task unavailable", backupasset.ErrConflict)
		}
		if current.PolicyID != nil {
			var policy model.Policy
			if err := tx.First(&policy, *current.PolicyID).Error; err != nil {
				return err
			}
			current.Policy = &policy
		}
		var taskRun model.TaskRun
		if err := tx.First(&taskRun, run.TaskRunID).Error; err != nil {
			return err
		}
		fingerprint := model.TaskRunBackupConfigFingerprint(current)
		if !authoritativeTaskRunForTask(taskRun, current) || !activeTaskRunStatus(taskRun.Status) ||
			fingerprint == "" || taskRun.BackupConfigFingerprint != fingerprint || model.TaskRunBackupConfigFingerprint(run.Task) != fingerprint ||
			!strings.EqualFold(taskRun.ExecutorTypeSnapshot, current.ExecutorType) ||
			strings.EqualFold(taskRun.TriggerType, "restore") || strings.EqualFold(taskRun.TriggerType, "drill") {
			return fmt.Errorf("%w: first backup execution scope changed", backupasset.ErrConflict)
		}
		var grant autoLinkGrant
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&grant, "task_id = ?", current.ID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: first backup authorization unavailable", backupasset.ErrForbidden)
			}
			return err
		}
		var actor struct{ Role string }
		if err := tx.Table("users").Select("role").Where("id = ?", grant.ActorID).Take(&actor).Error; err != nil {
			return err
		}
		scope, err := autoLinkScope(tx, current.ID)
		if err != nil {
			return err
		}
		if grant.ActorID == 0 || actor.Role != "admin" || grant.Fingerprint != scope {
			return fmt.Errorf("%w: first backup authorization changed", backupasset.ErrForbidden)
		}
		if grant.TargetIdentity != "" && (!strings.HasPrefix(grant.TargetIdentity, "restic:") || !isLowerHex64(strings.TrimPrefix(grant.TargetIdentity, "restic:"))) {
			return fmt.Errorf("%w: first backup identity invalid", backupasset.ErrConflict)
		}
		if previous != nil && *previous != grant {
			return fmt.Errorf("%w: first backup authorization changed", backupasset.ErrConflict)
		}
		var count int64
		if err := tx.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", current.ID).Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("%w: first backup has previous association", backupasset.ErrConflict)
		}
		// A different Task or a retained native binding may designate the same
		// repository. Remote aliases cannot be compared by their spelling, so
		// a retained Restic binding is ambiguous and remains blocked.
		if err := tx.Model(&model.Task{}).Where("id <> ? AND rsync_target = ?", current.ID, current.RsyncTarget).Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("%w: first backup target is already claimed", backupasset.ErrConflict)
		}
		if err := tx.Model(&model.BackupRepository{}).Where("provider_kind = ?", backupasset.ProviderRestic).Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("%w: first backup target is ambiguous", backupasset.ErrConflict)
		}
		var bindings []model.RepositoryAccessBinding
		if err := tx.Find(&bindings).Error; err != nil {
			return err
		}
		for _, binding := range bindings {
			document, err := decodeStoredBindingDocument(binding.EncryptedConfig)
			if err != nil || document.V1 == nil || document.V1.Provider == backupasset.ProviderRestic || document.V1.Locator == current.RsyncTarget {
				return fmt.Errorf("%w: first backup target is ambiguous", backupasset.ErrConflict)
			}
		}
		reason, err := resolver.legacyFallbackDecision(ctx, current)
		if err != nil {
			return err
		}
		if reason != "" {
			return newLegacyFallbackBlocked(reason)
		}
		if previous != nil {
			if !strings.HasPrefix(identity, "restic:") || !isLowerHex64(strings.TrimPrefix(identity, "restic:")) || (grant.TargetIdentity != "" && grant.TargetIdentity != identity) {
				return fmt.Errorf("%w: first backup identity changed", backupasset.ErrConflict)
			}
			if grant.TargetIdentity == "" {
				if err := tx.Model(&autoLinkGrant{}).Where("task_id = ?", grant.TaskID).Update("target_identity", identity).Error; err != nil {
					return err
				}
				grant.TargetIdentity = identity
			}
		}
		authorized = grant
		return nil
	})
	return authorized, err
}
