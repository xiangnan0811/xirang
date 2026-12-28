package repository

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
)

// authorizeIsolatedRsyncBackup admits a newly created local directory or the
// exact directory previously recorded in this task's unchanged grant.
func (service *PublicationService) authorizeIsolatedRsyncBackup(ctx context.Context, run publication.Run) error {
	if service.bootstrapRepository == nil || service.bootstrapRepository.db != service.db || service.bootstrapRepository.registry == nil || !isolatedRsyncIdentitySupported() {
		return backupasset.ErrCapabilityUnavailable
	}
	if run.Task.RsyncCaptureLayout != model.TaskRunCaptureLayoutDirectoryRoot && run.Task.RsyncCaptureLayout != model.TaskRunCaptureLayoutDirectoryContents {
		return backupasset.ErrConflict
	}
	var access provider.AccessBinding
	salt, err := generateBindingSalt()
	if err != nil {
		return err
	}
	validate := func(tx *gorm.DB) error {
		if err := authoritylock.LockAutomation(ctx, tx); err != nil {
			return err
		}
		var task model.Task
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Preload("Node.SSHKey").Where("archived_at IS NULL").First(&task, run.Task.ID).Error; err != nil {
			return err
		}
		if task.Node.Archived || !policy.IsCoreLocalTarget(task.ExecutorType, task.RsyncTarget) || isComposedTask(task) {
			return backupasset.ErrConflict
		}
		if task.PolicyID != nil {
			var p model.Policy
			if err := tx.First(&p, *task.PolicyID).Error; err != nil {
				return err
			}
			task.Policy = &p
		}
		var taskRun model.TaskRun
		if err := tx.First(&taskRun, run.TaskRunID).Error; err != nil {
			return err
		}
		fingerprint := model.TaskRunBackupConfigFingerprint(task)
		if !authoritativeTaskRunForTask(taskRun, task) || !activeTaskRunStatus(taskRun.Status) || fingerprint == "" ||
			taskRun.BackupConfigFingerprint != fingerprint || model.TaskRunBackupConfigFingerprint(run.Task) != fingerprint ||
			!strings.EqualFold(taskRun.ExecutorTypeSnapshot, task.ExecutorType) || strings.EqualFold(taskRun.TriggerType, "restore") || strings.EqualFold(taskRun.TriggerType, "drill") {
			return backupasset.ErrConflict
		}
		var grant autoLinkGrant
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&grant, "task_id = ?", task.ID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return backupasset.ErrIsolatedRsyncGrantMissing
			}
			return err
		}
		var actor struct{ Role string }
		if err := tx.Table("users").Select("role").Where("id = ?", grant.ActorID).Take(&actor).Error; err != nil {
			return err
		}
		scope, err := autoLinkScope(tx, task.ID)
		if err != nil {
			return err
		}
		if grant.ActorID == 0 || actor.Role != "admin" || grant.Fingerprint != scope {
			return backupasset.ErrForbidden
		}
		var count int64
		if err := tx.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return backupasset.ErrConflict
		}
		previousRuns := tx.Model(&model.TaskRun{}).Where("task_id = ? AND id <> ? AND status IN ?", task.ID, taskRun.ID, model.TaskRunActiveStatuses())
		if err := previousRuns.Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return backupasset.ErrConflict
		}
		_, checkTombstones := service.history.tombstones.(*lifecycleManagedHistoryTombstones)
		return inspectRsyncIsolation(ctx, tx, task, checkTombstones, func(root, separationRoot string, checkSeparation func(string) error) error {
			if err := ensureComposedTargetParent(root); err != nil {
				return err
			}
			if separationRoot != root {
				if err := checkSeparation(root); err != nil {
					return err
				}
			}
			if err := ensureIsolatedDirectory(tx, task, grant, root, checkSeparation); err != nil {
				return err
			}
			_, access, err = bindingFromTask(task, task.Node, salt)
			return err
		})
	}
	if err := service.db.WithContext(ctx).Transaction(validate); err != nil {
		return err
	}
	// Record ownership before publishing the directory without replacement.
	if err := service.db.WithContext(ctx).Transaction(validate); err != nil {
		return err
	}
	prober, err := service.bootstrapRepository.registry.Prober(backupasset.ProviderRsync)
	if err != nil {
		return err
	}
	limits, err := service.bootstrapRepository.providerOperationLimits()
	if err != nil {
		return err
	}
	observation, err := prober.Probe(ctx, access, limits)
	if err != nil {
		return err
	}
	if err := validateObservation(access, observation); err != nil {
		return err
	}
	return service.db.WithContext(ctx).Transaction(validate)
}

// isolatedRsyncGrantBlocked preserves the public legacy-block error while
// allowing the task runner to recognize the proven absence of a grant.
type isolatedRsyncGrantBlocked struct {
	blocked error
}

func (err *isolatedRsyncGrantBlocked) Error() string { return err.blocked.Error() }
func (err *isolatedRsyncGrantBlocked) Unwrap() error { return err.blocked }
func (err *isolatedRsyncGrantBlocked) Is(target error) bool {
	return target == backupasset.ErrIsolatedRsyncGrantMissing
}

func legacyFallbackAfterIsolatedRsync(reason string, bootstrapErr error) error {
	blocked := newLegacyFallbackBlocked(reason)
	if errors.Is(bootstrapErr, backupasset.ErrIsolatedRsyncGrantMissing) {
		return &isolatedRsyncGrantBlocked{blocked: blocked}
	}
	return blocked
}

// Inspection is read-only. Reporting never creates a directory, probes a
// provider, refreshes a credential or admits work on behalf of a task.
func inspectRsyncIsolation(ctx context.Context, tx *gorm.DB, task model.Task, checkTombstones bool, after func(string, string, func(string) error) error) error {
	var count int64
	root, err := policy.CanonicalTargetPath(task.RsyncTarget)
	if err != nil || root != filepath.Clean(task.RsyncTarget) || root == string(filepath.Separator) {
		return backupasset.ErrConflict
	}
	var tasks []model.Task
	if err := tx.Preload("Node").Find(&tasks).Error; err != nil {
		return err
	}
	var owners []policy.TargetOwner
	var protected []string
	for _, other := range tasks {
		if other.ID != task.ID {
			if policy.IsCoreLocalTarget(other.ExecutorType, other.RsyncTarget) {
				owners = append(owners, policy.TargetOwner{TaskID: other.ID, Target: other.RsyncTarget})
				protected = append(protected, other.RsyncTarget)
			} else {
				kind := bindingProviderForTask(other)
				if kind == backupasset.ProviderRestic || kind == backupasset.ProviderRclone || kind == backupasset.ProviderRsync {
					// An unknown remote writer can alias a Core mount.
					return backupasset.ErrConflict
				}
			}
		}
		if strings.TrimSpace(other.Node.Host) == "" && filepath.IsAbs(other.RsyncSource) {
			protected = append(protected, other.RsyncSource)
		}
	}
	if _, err := policy.ValidateTargetOwnership(root, policy.TargetOwner{TaskID: task.ID, Target: root}, owners); err != nil {
		return backupasset.ErrConflict
	}
	var bindings []model.RepositoryAccessBinding
	if err := tx.Find(&bindings).Error; err != nil {
		return err
	}
	bound := make(map[string]bool, len(bindings))
	for _, binding := range bindings {
		bound[binding.RepositoryID] = true
		doc, err := decodeStoredBindingDocument(binding.EncryptedConfig)
		if err != nil {
			return backupasset.ErrConflict
		}
		if doc.ManagedRsyncV2 != nil {
			protected = append(protected, doc.ManagedRsyncV2.ManagedRootLocator)
		} else if doc.V1 != nil && doc.V1.Provider == backupasset.ProviderRsync {
			protected = append(protected, doc.V1.Locator)
		} else {
			// A remote provider may alias a Core mount; its locator cannot
			// prove separation from this filesystem.
			return backupasset.ErrConflict
		}
	}
	var repositories []model.BackupRepository
	if err := tx.Find(&repositories).Error; err != nil {
		return err
	}
	for _, repository := range repositories {
		if !bound[repository.ID] {
			return backupasset.ErrConflict
		}
	}
	var historyRepositoryIDs []string
	if err := tx.Model(&model.RecoveryPoint{}).Where("semantics IN ?", managedHistoryPointSemantics()).Distinct("repository_id").Pluck("repository_id", &historyRepositoryIDs).Error; err != nil {
		return err
	}
	for _, id := range historyRepositoryIDs {
		if !bound[id] {
			return backupasset.ErrConflict
		}
	}
	var latches []model.BackupAssetManagedHistoryLatch
	if err := tx.Where("scope = ?", managedHistoryLatchScopeRepository).Find(&latches).Error; err != nil {
		return err
	}
	for _, latch := range latches {
		if latch.RepositoryID == nil || !bound[*latch.RepositoryID] {
			return backupasset.ErrConflict
		}
	}
	if checkTombstones {
		var tombstones []model.RecoveryPointLifecycleTombstone
		if err := tx.Where("managed_history = ?", true).Find(&tombstones).Error; err != nil {
			return err
		}
		for _, tombstone := range tombstones {
			if !bound[tombstone.RepositoryID] {
				return backupasset.ErrConflict
			}
		}
	}
	if err := tx.Model(&model.RecoveryPointLease{}).Where("holder_type IN ? AND status = ?", managedHistoryLeaseHolderTypes(), backupasset.LeaseActive).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return backupasset.ErrConflict
	}
	var links []model.TaskRepositoryLink
	if err := tx.Find(&links).Error; err != nil {
		return err
	}
	for _, link := range links {
		if link.EncryptedLegacyLocator != "" {
			if !filepath.IsAbs(link.EncryptedLegacyLocator) {
				return backupasset.ErrConflict
			}
			protected = append(protected, link.EncryptedLegacyLocator)
		}
	}
	// Check the first missing ancestor before creating the standard target
	// namespace. This prevents even parent creation inside a protected root.
	separationRoot := root
	for {
		_, err := os.Lstat(filepath.Dir(separationRoot))
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(separationRoot) == separationRoot {
			return backupasset.ErrConflict
		}
		separationRoot = filepath.Dir(separationRoot)
	}
	checkSeparation := func(candidate string) error {
		for _, other := range protected {
			canonical, err := policy.CanonicalTargetPath(other)
			if err != nil {
				return backupasset.ErrConflict
			}
			if _, err := os.Lstat(canonical); errors.Is(err, os.ErrNotExist) {
				if _, err := policy.ValidateTargetOwnership(root, policy.TargetOwner{TaskID: task.ID, Target: root}, []policy.TargetOwner{{TaskID: 0, Target: canonical}}); err != nil {
					return backupasset.ErrConflict
				}
				continue
			} else if err != nil {
				return err
			}
			if err := provider.ValidateRsyncManagedRootBootstrapSourceSeparation(ctx, candidate, canonical); err != nil {
				return backupasset.ErrConflict
			}
		}
		return nil
	}
	if err := checkSeparation(separationRoot); err != nil {
		return err
	}
	return after(root, separationRoot, checkSeparation)
}

func ensureIsolatedDirectory(tx *gorm.DB, task model.Task, grant autoLinkGrant, root string, checkSeparation func(string) error) error {
	scope := grant.Fingerprint
	var err error
	syncParent := func() error {
		parent, err := os.Open(filepath.Dir(root))
		if err != nil {
			return err
		}
		defer func() { _ = parent.Close() }()
		return parent.Sync()
	}
	newTarget := grant.TargetIdentity == "" || grant.TargetIdentity == unverifiedRsyncTarget
	stagePrefix := isolatedStagePrefix(root)
	candidate := root
	stageName := ""
	var expectedIdentity string
	_, rootErr := os.Lstat(root)
	if rootErr != nil && !errors.Is(rootErr, os.ErrNotExist) {
		return rootErr
	}
	if newTarget {
		if rootErr == nil {
			return backupasset.ErrConflict
		}
		candidate, err = os.MkdirTemp(filepath.Dir(root), stagePrefix)
		if err != nil {
			return err
		}
		if err := syncParent(); err != nil {
			return err
		}
		stageName = filepath.Base(candidate)
	} else {
		parts := strings.Split(grant.TargetIdentity, "|")
		if len(parts) != 2 || parts[0] == "" || !strings.HasPrefix(parts[1], stagePrefix) || filepath.Base(parts[1]) != parts[1] {
			return backupasset.ErrConflict
		}
		expectedIdentity, stageName = parts[0], parts[1]
		if errors.Is(rootErr, os.ErrNotExist) {
			candidate = filepath.Join(filepath.Dir(root), stageName)
		}
	}
	if err := checkSeparation(candidate); err != nil {
		return err
	}
	file, err := openIsolatedRsyncTarget(candidate)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	before, err := file.Stat()
	if err != nil {
		return err
	}
	if newTarget {
		if _, err := file.Readdirnames(1); !errors.Is(err, io.EOF) {
			return backupasset.ErrConflict
		}
	}
	identity, err := isolatedRsyncDirectoryIdentity(file)
	if err != nil {
		return err
	}
	after, err := os.Lstat(candidate)
	if err != nil || !after.IsDir() || !os.SameFile(before, after) || (!newTarget && expectedIdentity != identity) {
		return fmt.Errorf("%w: first backup target changed", backupasset.ErrConflict)
	}
	if newTarget {
		updated := tx.Model(&autoLinkGrant{}).Where("task_id = ? AND fingerprint = ? AND target_identity = ?", task.ID, scope, grant.TargetIdentity).Update("target_identity", identity+"|"+stageName)
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return backupasset.ErrConflict
		}
	} else if candidate != root {
		if err := publishIsolatedRsyncDirectory(candidate, root); err != nil {
			return fmt.Errorf("%w: first backup target publication failed", backupasset.ErrConflict)
		}
		after, err = os.Lstat(root)
		if err != nil || !after.IsDir() || !os.SameFile(before, after) {
			return fmt.Errorf("%w: first backup target changed", backupasset.ErrConflict)
		}
		if err := checkSeparation(root); err != nil {
			return err
		}
		if err := syncParent(); err != nil {
			return err
		}
	}
	return nil
}
