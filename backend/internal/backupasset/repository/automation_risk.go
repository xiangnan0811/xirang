package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

// AutomationRisk reports tasks whose currently permitted legacy execution
// would be blocked by managed admission or the first protected history. It
// examines durable facts only and does not contact a provider.
func AutomationRisk(ctx context.Context, db *gorm.DB) ([]uint, error) {
	return automationRisk(ctx, db, false)
}

// ActivationRisk reports the subset whose execution is blocked by entering
// managed admission itself, before any protected link or history is created.
func ActivationRisk(ctx context.Context, db *gorm.DB) ([]uint, error) {
	return automationRisk(ctx, db, true)
}

func automationRisk(ctx context.Context, db *gorm.DB, admissionOnly bool) ([]uint, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: automation risk database unavailable", backupasset.ErrInvalidState)
	}
	tombstones, err := NewLifecycleManagedHistoryTombstones(db)
	if err != nil {
		return nil, err
	}
	resolver, err := NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: db, Tombstones: tombstones})
	if err != nil {
		return nil, err
	}
	history, err := resolver.HasInstallationManagedHistory(ctx)
	if err != nil {
		return nil, err
	}
	var tasks []model.Task
	if err := db.WithContext(ctx).Select("id", "executor_type").Where("archived_at IS NULL").
		Where("NOT EXISTS (SELECT 1 FROM task_repository_links WHERE task_repository_links.task_id = tasks.id AND task_repository_links.unlinked_at IS NULL)").
		Order("id ASC").Find(&tasks).Error; err != nil {
		return nil, fmt.Errorf("load automation risk tasks: %w", err)
	}
	ids := make([]uint, 0)
	for _, task := range tasks {
		provider := bindingProviderForTask(task)
		if isComposedTask(task) || (provider != backupasset.ProviderRestic && provider != backupasset.ProviderRsync && provider != backupasset.ProviderRclone) {
			continue
		}
		// Linked managed or mismatched bindings are already blocked; an exact
		// mutable binding remains safe after installation history.
		if !history && (!admissionOnly || provider == backupasset.ProviderRestic) {
			ids = append(ids, task.ID)
		}
	}
	// A legacy Restic link can be a proven mutable binding on older data.
	// Disabled publication permits it, while managed Restic requires a native
	// snapshot link. Check the same persisted authority used by that path.
	var linkedRestic []model.Task
	if err := db.WithContext(ctx).Select("id", "executor_type", "node_id", "rsync_target").
		Where("archived_at IS NULL AND LOWER(TRIM(executor_type)) = ?", string(backupasset.ProviderRestic)).
		Where("EXISTS (SELECT 1 FROM task_repository_links WHERE task_repository_links.task_id = tasks.id AND task_repository_links.unlinked_at IS NULL)").
		Find(&linkedRestic).Error; err != nil {
		return nil, fmt.Errorf("load linked Restic automation risk tasks: %w", err)
	}
	for _, task := range linkedRestic {
		state, err := resolver.legacyFallbackBindingState(ctx, task)
		if err != nil {
			return nil, err
		}
		if state == legacyFallbackExactPristine {
			ids = append(ids, task.ID)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// BlockedBackupTasks reports unlinked legacy tasks blocked under the supplied
// admission mode and linked Restic tasks whose retained binding owner is
// unavailable. Paused tasks are included; archived tasks are excluded.
func BlockedBackupTasks(ctx context.Context, db *gorm.DB, managed bool) ([]uint, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: blocked backup database unavailable", backupasset.ErrInvalidState)
	}
	tombstones, err := NewLifecycleManagedHistoryTombstones(db)
	if err != nil {
		return nil, err
	}
	resolver, err := NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: db, Tombstones: tombstones})
	if err != nil {
		return nil, err
	}
	history, err := resolver.HasInstallationManagedHistory(ctx)
	if err != nil {
		return nil, err
	}
	lease, err := resolver.HasActivePublicationLease(ctx)
	if err != nil {
		return nil, err
	}
	var tasks []model.Task
	if err := db.WithContext(ctx).Select("id", "executor_type").Where("archived_at IS NULL").
		Where("NOT EXISTS (SELECT 1 FROM task_repository_links WHERE task_repository_links.task_id = tasks.id AND task_repository_links.unlinked_at IS NULL)").
		Order("id ASC").Find(&tasks).Error; err != nil {
		return nil, fmt.Errorf("load blocked backup tasks: %w", err)
	}
	ids := make([]uint, 0)
	for _, task := range tasks {
		provider := bindingProviderForTask(task)
		if isComposedTask(task) || (provider != backupasset.ProviderRestic && provider != backupasset.ProviderRsync && provider != backupasset.ProviderRclone) {
			continue
		}
		if history && !lease && provider == backupasset.ProviderRsync {
			allowed, err := canReuseIsolatedTarget(ctx, db, task.ID)
			if err != nil {
				return nil, err
			}
			if allowed {
				continue
			}
		}
		if history || lease || (managed && provider == backupasset.ProviderRestic) {
			ids = append(ids, task.ID)
		}
	}
	// The binding is repository-scoped: even a task with an active link cannot
	// publish if the task retained as its binding owner is no longer available.
	var links []struct {
		TaskID       uint
		RepositoryID string
	}
	if err := db.WithContext(ctx).Table("task_repository_links AS l").Select("l.task_id, l.repository_id").
		Joins("JOIN tasks AS t ON t.id = l.task_id").
		Joins("JOIN backup_repositories AS r ON r.id = l.repository_id").
		Where("t.archived_at IS NULL AND LOWER(TRIM(t.executor_type)) = ?", backupasset.ProviderRestic).
		Where("l.unlinked_at IS NULL AND l.publication_mode = ?", backupasset.PublicationNativeSnapshot).
		Where("r.provider_kind = ? AND r.version_mode = ?", backupasset.ProviderRestic, backupasset.VersionNativeSnapshot).
		Scan(&links).Error; err != nil {
		return nil, fmt.Errorf("load linked Restic blocked tasks: %w", err)
	}
	unavailable := make(map[string]bool)
	for _, link := range links {
		blocked, checked := unavailable[link.RepositoryID]
		if !checked {
			var binding model.RepositoryAccessBinding
			err := db.WithContext(ctx).Where("repository_id = ? AND status = ?", link.RepositoryID, bindingStatusActive).First(&binding).Error
			if err == nil {
				err = ensureRetainedBindingTaskAvailable(db.WithContext(ctx), binding)
			}
			if err == nil {
				var document bindingDocument
				document, err = decodeBindingDocument(binding.EncryptedConfig)
				if err == nil && document.Provider != backupasset.ProviderRestic {
					err = backupasset.ErrConflict
				}
			}
			if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, backupasset.ErrConflict) || errors.Is(err, backupasset.ErrInvalidState) {
				blocked = true
			} else if err != nil {
				return nil, fmt.Errorf("check retained Restic binding owner: %w", err)
			}
			unavailable[link.RepositoryID] = blocked
		}
		if blocked {
			ids = append(ids, link.TaskID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func canReuseIsolatedTarget(ctx context.Context, db *gorm.DB, taskID uint) (bool, error) {
	tx := db.WithContext(ctx)
	var grant autoLinkGrant
	result := tx.Table("backup_asset_auto_links AS g").Select("g.*").Joins("JOIN users AS u ON u.id = g.actor_id AND u.role = ?", "admin").Where("g.task_id = ? AND g.target_identity <> ''", taskID).Limit(1).Find(&grant)
	if result.Error != nil || result.RowsAffected == 0 {
		return false, result.Error
	}
	var task model.Task
	if err := tx.Preload("Node").First(&task, taskID).Error; err != nil {
		return false, err
	}
	if task.ArchivedAt != nil || task.Node.Archived {
		return false, nil
	}
	var linked int64
	if err := tx.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", taskID).Count(&linked).Error; err != nil {
		return false, err
	}
	if linked != 0 {
		return false, nil
	}
	scope, err := autoLinkScope(tx, taskID)
	if err != nil || grant.Fingerprint != scope {
		return false, err
	}
	if !verifiedIsolatedRsyncTarget(task, grant.TargetIdentity) {
		return false, nil
	}
	// For a published, verified directory the first ancestor check uses the
	// directory itself. No preparation or provider work is needed here.
	err = inspectRsyncIsolation(ctx, tx, task, true, func(root, ancestor string, _ func(string) error) error {
		if root != ancestor {
			return backupasset.ErrConflict
		}
		return nil
	})
	if errors.Is(err, backupasset.ErrConflict) {
		return false, nil
	}
	return err == nil, err
}

// guardAutomationRisk must run before protected link writes, with the shared
// automation lock already held by the surrounding write transaction.
func guardAutomationRisk(ctx context.Context, tx *gorm.DB, intendedTask uint) error {
	ids, err := AutomationRisk(ctx, tx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if id != intendedTask {
			return fmt.Errorf("%w: another Task's legacy backup would be blocked", backupasset.ErrConflict)
		}
	}
	return nil
}

func lockAndGuardAutomation(ctx context.Context, tx *gorm.DB, intendedTask uint) error {
	if err := authoritylock.LockAutomation(ctx, tx); err != nil {
		return err
	}
	return guardAutomationRisk(ctx, tx, intendedTask)
}

// managedDrainer closes managed admission and drains in-flight operations
// without changing the caller-owned feature settings or admission mode.
type managedDrainer interface {
	DrainManaged(context.Context, func() error) error
}
