package repository

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/internal/authoritylock"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/config"
	"xirang/backend/internal/model"
	policyPkg "xirang/backend/internal/policy"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/util"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ActivateComposedBackup creates a managed full-copy repository for a fresh,
// paused composed Task. The caller authorizes the administrator request; the
// supplied revision is the same canonical Task edit token used by the API.
func (service *Service) ActivateComposedBackup(ctx context.Context, taskID uint, revision string, requestContext RequestContext) (resultErr error) {
	if err := service.ensureEnabled(requestContext.CorrelationID); err != nil {
		return err
	}
	if service.db == nil || service.keyring == nil || taskID == 0 {
		return fmt.Errorf("%w: composed setup dependencies unavailable", backupasset.ErrInvalidState)
	}
	expected, err := strconv.ParseInt(revision, 10, 64)
	if err != nil || expected <= 0 || strconv.FormatInt(expected, 10) != revision {
		return fmt.Errorf("%w: invalid Task revision", backupasset.ErrInvalidState)
	}
	transitioner, ok := service.admission.(managedDrainer)
	if !ok || transitioner == nil {
		return fmt.Errorf("%w: composed setup admission unavailable", backupasset.ErrInvalidState)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	defer func() {
		outcome := backupasset.AuditOutcomeSuccess
		if resultErr != nil {
			outcome = backupasset.AuditOutcomeBlocked
		}
		service.writeAudit(ctx, requestContext, backupasset.AuditActionRsyncVersioningActivate, outcome, "", &taskID, "commit", resultErr)
	}()
	unlock, err := service.lockRsyncVersioningPreflightTask(ctx, taskID)
	if err != nil {
		return err
	}
	defer unlock()

	var taskEntity model.Task
	if err := service.db.WithContext(ctx).Preload("Node").Where("archived_at IS NULL").First(&taskEntity, taskID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%w: composed Task", backupasset.ErrNotFound)
		}
		return err
	}
	if err := validateFreshComposedTask(taskEntity, expected); err != nil {
		return err
	}
	if err := verifyFreshComposedHistory(service.db.WithContext(ctx), taskID); err != nil {
		return err
	}
	if err := guardAutomationRisk(ctx, service.db, taskID); err != nil {
		return err
	}
	root := filepath.Clean(taskEntity.RsyncTarget)
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return err
	}
	if err := policy.ValidateTarget(root, "composed_target"); err != nil {
		return fmt.Errorf("%w: composed target is outside the configured policy", backupasset.ErrForbidden)
	}
	local, err := composedSourceLocations(service.db.WithContext(ctx), taskEntity)
	if err != nil {
		return err
	}
	if err := validateComposedLexicalSeparation(taskEntity, root, local); err != nil {
		return err
	}
	if err := ensureComposedTargetParent(root); err != nil {
		return err
	}
	workspace, err := backupsource.WorkspaceRoot()
	if err != nil {
		return fmt.Errorf("%w: composed workspace unavailable", backupasset.ErrInvalidState)
	}
	if err := provider.ValidateRsyncManagedRootBootstrapSeparation(ctx, root, workspace); err != nil {
		return rsyncVersioningFilesystemPreflightError(err)
	}
	if err := validateComposedLocalSourceSeparation(ctx, taskEntity, root, local); err != nil {
		return err
	}
	// Stable installation-keyed identity allows an authenticated root to be
	// adopted after an interrupted setup without ever adopting another Task's root.
	material, err := service.keyring.Ensure(ctx, backupasset.KeyDomainRecoveryCleanupOwnership)
	if err != nil {
		return err
	}
	identityParts := []string{strconv.FormatUint(uint64(taskID), 10), strconv.FormatInt(taskEntity.CreatedAt.UTC().UnixNano(), 10), root}
	repositoryID := hex.EncodeToString(rsyncOwnershipDigest(material.Key, "xirang.composed.repository.v1", identityParts...)[:16])
	markerKey, err := service.rsyncVersioningMarkerKey(ctx, repositoryID)
	if err != nil {
		return err
	}
	bootstrap, err := provider.BootstrapRsyncManagedRoot(ctx, provider.RsyncManagedRootBootstrapRequest{
		ManagedRoot: root, RepositoryID: repositoryID, MarkerKey: markerKey, CreatedAt: service.utcNow(),
	})
	if err != nil {
		return rsyncVersioningFilesystemPreflightError(err)
	}
	preflighter, err := provider.NewRsyncTreePreflighter(service.now, defaultRsyncVersioningPreflightTTL)
	if err != nil {
		return err
	}
	preflightRequest := provider.RsyncTreePreflightRequest{TaskID: taskID, ExpectedTaskRevision: uint64(expected), Mode: backupasset.PublicationVersionedFullCopy, LocalSourceRoot: workspace, RepositoryMarkerDigest: bootstrap.RepositoryMarkerDigest, CapabilityRevision: 1}
	evidence, err := preflighter.PreflightManagedRoot(ctx, root, preflightRequest)
	if err != nil {
		return rsyncVersioningFilesystemPreflightError(err)
	}
	if evidence.ManagedRootIdentityDigest != bootstrap.ManagedRootIdentityDigest {
		return fmt.Errorf("%w: composed root identity changed", backupasset.ErrConflict)
	}
	linkID, err := backupasset.NewOpaqueID()
	if err != nil {
		return err
	}
	salt := rsyncOwnershipDigest(material.Key, "xirang.composed.binding-salt.v1", identityParts...)
	document := managedRsyncBindingDocumentV2{
		Version: managedRsyncBindingDocumentVersion, Provider: backupasset.ProviderRsync, IdentityClass: provider.IdentityXirangManagedRepository,
		TaskID: taskID, NodeID: taskEntity.NodeID, RepositoryID: repositoryID, TaskRepositoryLinkID: linkID,
		LayoutRevision: managedRsyncLayoutRevisionV1, ManagedRootLocator: root, RootMarkerDigest: evidence.RepositoryMarkerDigest,
		ManagedRootIdentityDigest: evidence.DurableRootIdentityDigest, RootIdentityScheme: provider.RsyncRootIdentityDurableV1,
		PublicationMode: backupasset.PublicationVersionedFullCopy, SourceKind: backupsource.ExecutorType,
		PreflightID: evidence.ID, PreflightDigest: evidence.Digest, IdentitySalt: hex.EncodeToString(salt),
	}
	managedIdentity, err := managedRsyncRepositoryIdentity(document)
	if err != nil {
		return err
	}
	encoded, err := encodeManagedRsyncBindingDocumentV2(document)
	if err != nil {
		return err
	}
	fingerprint, err := provider.DeriveConfigFingerprint(salt, []byte(encoded))
	if err != nil {
		return err
	}
	bindingID, err := backupasset.NewOpaqueID()
	if err != nil {
		return err
	}
	config, err := backupasset.EncodeRsyncPublicationConfig(backupasset.PublicationVersionedFullCopy)
	if err != nil {
		return err
	}
	capabilities, err := json.Marshal(backupasset.CapabilitySet{List: true, SearchPath: true, OpenSequential: true, OpenRange: true, Download: true, Restore: true})
	if err != nil {
		return err
	}
	return transitioner.DrainManaged(ctx, func() error {
		if !evidence.ExpiresAt.After(service.utcNow()) {
			return fmt.Errorf("%w: composed preflight expired", backupasset.ErrConflict)
		}
		if err := validateComposedLocalSourceSeparation(ctx, taskEntity, root, local); err != nil {
			return err
		}
		currentPolicy, err := rsyncconfinement.LoadPolicyFromEnv()
		if err != nil {
			return err
		}
		if err := currentPolicy.ValidateTarget(root, "composed_target"); err != nil {
			return fmt.Errorf("%w: composed target policy changed", backupasset.ErrConflict)
		}
		currentRoot, err := backupsource.WorkspaceRoot()
		if err != nil || currentRoot != workspace {
			return fmt.Errorf("%w: composed workspace changed", backupasset.ErrConflict)
		}
		currentBootstrap, err := provider.RevalidateRsyncManagedRoot(ctx, provider.RsyncManagedRootBootstrapRequest{ManagedRoot: root, RepositoryID: repositoryID, MarkerKey: markerKey})
		if err != nil || currentBootstrap.RepositoryMarkerDigest != bootstrap.RepositoryMarkerDigest || currentBootstrap.ManagedRootIdentityDigest != bootstrap.ManagedRootIdentityDigest {
			return fmt.Errorf("%w: composed repository root changed", backupasset.ErrConflict)
		}
		current, err := preflighter.PreflightManagedRoot(ctx, root, preflightRequest)
		if err != nil || current.ManagedRootIdentityDigest != evidence.ManagedRootIdentityDigest || current.DurableRootIdentityDigest != evidence.DurableRootIdentityDigest || current.SourceIdentityDigest != evidence.SourceIdentityDigest || current.HardlinkVerified != evidence.HardlinkVerified || current.RenameNoReplaceVerified != evidence.RenameNoReplaceVerified || current.DirectoryFsyncVerified != evidence.DirectoryFsyncVerified {
			return fmt.Errorf("%w: composed preflight changed", backupasset.ErrConflict)
		}
		if service.beforePreflightCommit != nil {
			service.beforePreflightCommit()
		}
		return service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := lockAndGuardAutomation(ctx, tx, taskID); err != nil {
				return err
			}
			if err := authoritylock.LockRepository(ctx, tx, repositoryID); err != nil {
				return err
			}
			var existing model.BackupRepository
			if result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", repositoryID).Limit(1).Find(&existing); result.Error != nil {
				return result.Error
			} else if result.RowsAffected != 0 {
				return fmt.Errorf("%w: composed repository already exists", backupasset.ErrConflict)
			}
			var locked model.Task
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("archived_at IS NULL").First(&locked, taskID).Error; err != nil {
				return fmt.Errorf("%w: composed Task changed", backupasset.ErrConflict)
			}
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked.Node, locked.NodeID).Error; err != nil {
				return fmt.Errorf("%w: composed Node changed", backupasset.ErrConflict)
			}
			if err := validateFreshComposedTask(locked, expected); err != nil {
				return err
			}
			if locked.NodeID != taskEntity.NodeID || locked.Node.Host != taskEntity.Node.Host || locked.RsyncTarget != taskEntity.RsyncTarget || locked.BackupSourcesJSON != taskEntity.BackupSourcesJSON || !locked.CreatedAt.Equal(taskEntity.CreatedAt) {
				return fmt.Errorf("%w: composed Task changed", backupasset.ErrConflict)
			}
			currentLocal, err := composedSourceLocations(tx.Clauses(clause.Locking{Strength: "UPDATE"}), locked)
			if err != nil || !maps.Equal(currentLocal, local) {
				return fmt.Errorf("%w: composed source nodes changed", backupasset.ErrConflict)
			}
			if err := verifyFreshComposedHistory(tx, taskID); err != nil {
				return err
			}
			if !evidence.ExpiresAt.After(service.utcNow()) {
				return fmt.Errorf("%w: composed preflight expired", backupasset.ErrConflict)
			}
			now := service.utcNow()
			repository := model.BackupRepository{ID: repositoryID, ProviderKind: string(backupasset.ProviderRsync), RepositoryIdentity: &managedIdentity, DisplayName: locked.Name, VersionMode: string(backupasset.VersionFullCopyTree), Status: string(backupasset.RepositoryOnline), CapabilityRevision: 1, CapabilitiesJSON: string(capabilities), ImmutabilityLevel: string(backupasset.ImmutabilityXirangManaged), LastSeenAt: &now, LastReconciledAt: &now, CreatedAt: now, UpdatedAt: now}
			link := model.TaskRepositoryLink{ID: linkID, TaskID: &taskID, RepositoryID: repositoryID, TaskNameSnapshot: locked.Name, NodeIDSnapshot: locked.NodeID, NodeNameSnapshot: locked.Node.Name, PublicationMode: string(backupasset.PublicationVersionedFullCopy), LinkedAt: now, CreatedAt: now, UpdatedAt: now}
			binding := model.RepositoryAccessBinding{ID: bindingID, RepositoryID: repositoryID, BindingKind: "managed_rsync_v2", EncryptedConfig: encoded, ConfigFingerprint: fingerprint, Status: bindingStatusActive, CreatedAt: now, UpdatedAt: now}
			if err := tx.Create(&repository).Error; err != nil {
				return err
			}
			if err := tx.Create(&link).Error; err != nil {
				return err
			}
			if err := tx.Create(&binding).Error; err != nil {
				return err
			}
			locked.ExecutorConfig = config
			locked.Enabled = false
			locked.SkipNext = false
			locked.NextRunAt = nil
			return tx.Omit(clause.Associations).Save(&locked).Error
		})
	})
}

// composedTargetBase is the configured Core backup root under which fresh
// standalone Task targets are allocated. Tests replace it with a private root.
var composedTargetBase = func() (string, error) { return policyPkg.CanonicalTargetPath(config.BackupRoot) }

// ensureComposedTargetParent creates only the Xirang-owned manual task
// namespace beneath the configured backup root. Any other target must already
// have an existing parent; the backup root itself is never created.
func ensureComposedTargetParent(root string) error {
	canonical, err := policyPkg.CanonicalTargetPath(root)
	if err != nil || canonical != root {
		return fmt.Errorf("%w: composed target must be canonical", backupasset.ErrConflict)
	}
	base, err := composedTargetBase()
	if err != nil || base == "" || base == string(filepath.Separator) {
		return fmt.Errorf("%w: composed backup root unavailable", backupasset.ErrInvalidState)
	}
	namespace := filepath.Join(base, policyPkg.TargetNamespace, "manual", "tasks")
	if filepath.Dir(root) != namespace {
		return nil
	}
	if info, err := os.Lstat(base); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: composed backup root unavailable", backupasset.ErrInvalidState)
	}
	current := base
	for _, component := range []string{policyPkg.TargetNamespace, "manual", "tasks"} {
		current = filepath.Join(current, component)
		if err := os.Mkdir(current, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: create composed target parent", backupasset.ErrInvalidState)
		}
		info, err := os.Lstat(current)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !composedOwnedByProcess(info) {
			return fmt.Errorf("%w: composed target parent is unsafe", backupasset.ErrConflict)
		}
	}
	return nil
}

// validateComposedLexicalSeparation rejects target overlap with the private
// workspace or configured local file sources before any directory is created.
func validateComposedLexicalSeparation(taskEntity model.Task, root string, local map[uint]bool) error {
	if parent, err := filepath.Abs(os.TempDir()); err == nil && composedPathsOverlap(root, filepath.Join(parent, "xirang-composed-backup")) {
		return fmt.Errorf("%w: composed workspace and target overlap", backupasset.ErrConflict)
	}
	sources, err := backupsource.Decode(taskEntity.BackupSourcesJSON)
	if err != nil {
		return fmt.Errorf("%w: invalid composed sources", backupasset.ErrInvalidState)
	}
	for _, source := range sources.Sources {
		if local[source.NodeID] && (source.Kind == backupsource.KindFiles || source.Kind == backupsource.KindSQLite) && composedPathsOverlap(root, source.Path) {
			return fmt.Errorf("%w: composed source and target overlap", backupasset.ErrConflict)
		}
	}
	return nil
}

// V1 inherits the primary node. A v2 source may be local even when the
// primary node is remote, or remote with the same path as the local target.
func composedSourceLocations(db *gorm.DB, task model.Task) (map[uint]bool, error) {
	cfg, err := backupsource.Decode(task.BackupSourcesJSON)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid composed sources", backupasset.ErrInvalidState)
	}
	if cfg.Version == 1 {
		return map[uint]bool{0: strings.TrimSpace(task.Node.Host) == ""}, nil
	}
	ids := make(map[uint]bool)
	for _, src := range cfg.Sources {
		ids[src.NodeID] = true
	}
	var rows []struct {
		ID   uint
		Host string
	}
	if err := db.Table("nodes").Select("id, host").Where("archived = ? AND id IN (SELECT node_id FROM task_backup_source_nodes WHERE task_id = ?)", false, task.ID).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) != len(ids) {
		return nil, fmt.Errorf("%w: incomplete source node binding", backupasset.ErrForbidden)
	}
	for _, row := range rows {
		if !ids[row.ID] {
			return nil, fmt.Errorf("%w: invalid source node binding", backupasset.ErrForbidden)
		}
		ids[row.ID] = strings.TrimSpace(row.Host) == ""
	}
	return ids, nil
}

func composedOwnedByProcess(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid() && info.Mode().Perm()&0o022 == 0
}

func validateFreshComposedTask(taskEntity model.Task, expected int64) error {
	if !isComposedTask(taskEntity) || taskEntity.Enabled || taskEntity.NodeID == 0 || taskEntity.Node.ID != taskEntity.NodeID || taskEntity.UpdatedAt.UTC().UnixNano() != expected {
		return fmt.Errorf("%w: composed Task preconditions changed", backupasset.ErrConflict)
	}
	if taskEntity.RsyncSource != "" || taskEntity.Command != "" || taskEntity.PolicyID != nil || taskEntity.DependsOnTaskID != nil {
		return fmt.Errorf("%w: composed Task contains legacy execution inputs", backupasset.ErrInvalidState)
	}
	if _, err := backupsource.Decode(taskEntity.BackupSourcesJSON); err != nil {
		return fmt.Errorf("%w: invalid composed sources", backupasset.ErrInvalidState)
	}
	root := strings.TrimSpace(taskEntity.RsyncTarget)
	if root == "" || root != taskEntity.RsyncTarget || util.IsRemotePathSpec(root) || !filepath.IsAbs(root) || filepath.Clean(root) == string(filepath.Separator) {
		return fmt.Errorf("%w: composed target must be a local managed root", backupasset.ErrInvalidState)
	}
	return nil
}

// Local filesystem sources must remain outside the repository. The provider
// checks directory ancestry and regular files through trusted descriptors.
func validateComposedLocalSourceSeparation(ctx context.Context, taskEntity model.Task, root string, local map[uint]bool) error {
	config, err := backupsource.Decode(taskEntity.BackupSourcesJSON)
	if err != nil {
		return fmt.Errorf("%w: invalid composed sources", backupasset.ErrInvalidState)
	}
	for _, source := range config.Sources {
		if !local[source.NodeID] || source.Kind != backupsource.KindFiles && source.Kind != backupsource.KindSQLite {
			continue
		}
		if composedPathsOverlap(root, source.Path) {
			return fmt.Errorf("%w: composed source and target overlap", backupasset.ErrConflict)
		}
		canonical, err := filepath.EvalSymlinks(source.Path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%w: composed source cannot be validated", backupasset.ErrConflict)
		}
		if composedPathsOverlap(root, canonical) {
			return fmt.Errorf("%w: composed source and target overlap", backupasset.ErrConflict)
		}
		if source.Kind == backupsource.KindFiles {
			if err := provider.ValidateRsyncManagedRootBootstrapSourceSeparation(ctx, root, canonical); err != nil {
				return rsyncVersioningFilesystemPreflightError(err)
			}
		}
	}
	return nil
}

func composedPathsOverlap(left, right string) bool {
	left, right = filepath.Clean(left), filepath.Clean(right)
	within := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return within(left, right) || within(right, left)
}

func verifyFreshComposedHistory(db *gorm.DB, taskID uint) error {
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", taskID).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return fmt.Errorf("%w: composed Task has repository history", backupasset.ErrConflict)
	}
	if err := db.Model(&model.TaskRun{}).Where("task_id = ?", taskID).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return fmt.Errorf("%w: composed Task has run history", backupasset.ErrConflict)
	}
	return nil
}
