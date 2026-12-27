package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
)

type autoLinkGrant struct {
	TaskID         uint `gorm:"primaryKey"`
	Fingerprint    string
	ActorID        uint
	TargetIdentity string `gorm:"not null;default:''"`
}

func (autoLinkGrant) TableName() string { return "backup_asset_auto_links" }

const unverifiedRsyncTarget = "rsync:unverified"

var errAutoLinkTargetIdentity = errors.New("automatic link target identity changed")

// Bind the recorded staging name to the intended path even while a volume
// is offline. The directory identity still has to match on every use.
func isolatedStagePrefix(root string) string {
	return ".xirang-first-" + digestText(filepath.Clean(root)) + "-"
}

// verifiedIsolatedRsyncTarget is read-only and verifies the published target,
// never its unpublished staging directory. The caller must separately validate
// the grant's administrator, scope, and other isolation requirements.
func verifiedIsolatedRsyncTarget(task model.Task, identity string) bool {
	if !isolatedRsyncIdentitySupported() || !policy.IsCoreLocalTarget(task.ExecutorType, task.RsyncTarget) || isComposedTask(task) {
		return false
	}
	root, err := policy.CanonicalTargetPath(task.RsyncTarget)
	if err != nil || root != filepath.Clean(task.RsyncTarget) || root == string(filepath.Separator) {
		return false
	}
	parts := strings.Split(identity, "|")
	if len(parts) != 2 || parts[0] == "" || !strings.HasPrefix(parts[1], isolatedStagePrefix(root)) || filepath.Base(parts[1]) != parts[1] {
		return false
	}
	beforePath, err := os.Lstat(root)
	if err != nil || !beforePath.IsDir() {
		return false
	}
	file, err := openIsolatedRsyncTarget(root)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	before, err := file.Stat()
	if err != nil || !before.IsDir() || !os.SameFile(beforePath, before) {
		return false
	}
	actual, err := isolatedRsyncDirectoryIdentity(file)
	if err != nil || actual != parts[0] {
		return false
	}
	after, err := os.Lstat(root)
	return err == nil && after.IsDir() && os.SameFile(before, after)
}

// autoLinkScope uses the encrypted database values for secrets, never their
// plaintext. Owner membership is part of the grant, not inferred at use time.
func autoLinkScope(tx *gorm.DB, taskID uint) (string, error) {
	var task struct {
		ID, NodeID                                                                        uint
		PolicyID                                                                          *uint
		Source, RsyncSource, RsyncTarget, ExecutorType, ExecutorConfig, BackupSourcesJSON string
		ArchivedAt                                                                        *string
	}
	result := tx.Table("tasks").Where("id = ?", taskID).Take(&task)
	if result.Error != nil {
		return "", result.Error
	}
	var node struct {
		ID                                                            uint
		Name, Host                                                    string
		Port                                                          int
		Username, AuthType, Password, PrivateKey, BasePath, BackupDir string
		SSHKeyID                                                      *uint
		Archived, UseSudo                                             bool
	}
	if err := tx.Table("nodes").Where("id = ?", task.NodeID).Take(&node).Error; err != nil {
		return "", err
	}
	var key any
	if node.SSHKeyID != nil {
		var k struct {
			ID                                                                                           uint
			Username, KeyType, PrivateKey, Fingerprint, AllowedPurposes, AllowedNodeIDs, AllowedNodeTags string
			Disabled                                                                                     bool
			ExpiresAt                                                                                    *string
		}
		if err := tx.Table("ssh_keys").Where("id = ?", *node.SSHKeyID).Take(&k).Error; err != nil {
			return "", err
		}
		key = k
	}
	var owners []uint
	if err := tx.Table("node_owners").Where("node_id = ?", node.ID).Order("user_id").Pluck("user_id", &owners).Error; err != nil {
		return "", err
	}
	var policySnapshot map[string]any
	var policyNodes []uint
	if task.PolicyID != nil {
		if err := tx.Table("policies").Where("id = ?", *task.PolicyID).Take(&policySnapshot).Error; err != nil {
			return "", err
		}
		delete(policySnapshot, "updated_at")
		if err := tx.Table("policy_nodes").Where("policy_id = ?", *task.PolicyID).Order("node_id").Pluck("node_id", &policyNodes).Error; err != nil {
			return "", err
		}
	}
	payload, err := json.Marshal([]any{task, node, key, owners, policySnapshot, policyNodes})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

// ValidateAutoLinkScopeTx checks an import rollback's restored scope while its
// caller holds the automation and Task locks. It never restores a grant itself.
func ValidateAutoLinkScopeTx(ctx context.Context, tx *gorm.DB, taskID uint, fingerprint string) error {
	if tx == nil || taskID == 0 || !isLowerHex64(fingerprint) {
		return fmt.Errorf("%w: invalid automatic authorization scope", backupasset.ErrInvalidState)
	}
	current, err := autoLinkScope(tx.WithContext(ctx), taskID)
	if err != nil {
		return err
	}
	if current != fingerprint {
		return fmt.Errorf("%w: automatic authorization scope changed", backupasset.ErrConflict)
	}
	return nil
}

// SetAutoLinkGrantTx records exactly the scope approved by an authenticated
// administrator, or revokes it for an operator mutation. The caller holds the
// automation lock and the Task write lock in the mutation transaction.
func SetAutoLinkGrantTx(ctx context.Context, tx *gorm.DB, taskID, actorID uint) error {
	if tx == nil || taskID == 0 {
		return fmt.Errorf("%w: invalid auto-link grant", backupasset.ErrInvalidState)
	}
	db := tx.WithContext(ctx)
	if actorID == 0 {
		// Revocation must not turn a previously proven target into a legacy
		// task with no identity checks on its next approval.
		if err := db.Where("task_id = ? AND target_identity = ''", taskID).Delete(&autoLinkGrant{}).Error; err != nil {
			return err
		}
		return db.Model(&autoLinkGrant{}).Where("task_id = ?", taskID).Update("actor_id", 0).Error
	}
	var actor struct{ Role string }
	if err := db.Table("users").Clauses(clause.Locking{Strength: "UPDATE"}).Select("role").Where("id = ?", actorID).Take(&actor).Error; err != nil {
		return err
	}
	if actor.Role != "admin" {
		return fmt.Errorf("%w: automatic authorization requires an administrator", backupasset.ErrForbidden)
	}
	fingerprint, err := autoLinkScope(db, taskID)
	if err != nil {
		return err
	}
	var previous autoLinkGrant
	err = db.Clauses(clause.Locking{Strength: "UPDATE"}).First(&previous, "task_id = ?", taskID).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	identity := ""
	if err == nil {
		if previous.Fingerprint == fingerprint {
			identity = previous.TargetIdentity
		} else if previous.TargetIdentity != "" {
			var task model.Task
			if err := db.First(&task, taskID).Error; err != nil {
				return err
			}
			if bindingProviderForTask(task) == backupasset.ProviderRsync {
				identity = unverifiedRsyncTarget
				_, stage, ok := strings.Cut(previous.TargetIdentity, "|")
				if ok && strings.HasPrefix(stage, isolatedStagePrefix(task.RsyncTarget)) {
					identity = previous.TargetIdentity
				}
			}
		}
	}
	grant := autoLinkGrant{TaskID: taskID, Fingerprint: fingerprint, ActorID: actorID, TargetIdentity: identity}
	return db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "task_id"}}, DoUpdates: clause.AssignmentColumns([]string{"fingerprint", "actor_id", "target_identity"})}).Create(&grant).Error
}

func validateAutoLinkCommit(tx *gorm.DB, request ConnectRequest, task model.Task, resolved model.BackupRepository, created bool) error {
	if request.autoLinkFingerprint == "" {
		return nil
	}
	if !created {
		if err := validateAutoLinkSharedRestic(tx, task, resolved); err != nil {
			return err
		}
	}
	var grant autoLinkGrant
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("task_id = ?", task.ID).First(&grant).Error; err != nil {
		return err
	}
	var actor struct{ Role string }
	if err := tx.Table("users").Clauses(clause.Locking{Strength: "UPDATE"}).Select("role").Where("id = ?", grant.ActorID).Take(&actor).Error; err != nil {
		return err
	}
	if actor.Role != "admin" {
		return fmt.Errorf("%w: automatic authorization issuer is no longer an administrator", backupasset.ErrForbidden)
	}
	current, err := autoLinkScope(tx, task.ID)
	if err != nil {
		return err
	}
	if grant.ActorID == 0 || (request.autoLinkActorID != 0 && (grant.ActorID != request.autoLinkActorID || grant.TargetIdentity != request.autoLinkTargetIdentity)) || grant.Fingerprint != request.autoLinkFingerprint || current != grant.Fingerprint || task.ArchivedAt != nil || task.Node.Archived {
		return fmt.Errorf("%w: automatic link authorization changed", backupasset.ErrConflict)
	}
	var count int64
	if err := tx.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return fmt.Errorf("%w: automatic link has historical linkage", backupasset.ErrConflict)
	}
	if err := tx.Model(&model.TaskRun{}).Where("task_id = ? AND status IN ?", task.ID, []string{"pending", "running", "retrying"}).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return fmt.Errorf("%w: task has active execution", backupasset.ErrConflict)
	}
	kind := bindingProviderForTask(task)
	// Only the commit pass has a repository resolved from the probe.
	if kind == backupasset.ProviderRestic && grant.TargetIdentity != "" && resolved.ID != "" {
		nativeID, ok := strings.CutPrefix(grant.TargetIdentity, "restic:")
		if !ok || !isLowerHex64(nativeID) || resolved.RepositoryIdentity == nil || *resolved.RepositoryIdentity != provider.NativeResticIdentityPrefix+nativeID {
			return fmt.Errorf("%w: initialized Restic repository changed", backupasset.ErrConflict)
		}
	}
	if kind == backupasset.ProviderRsync && grant.TargetIdentity != "" && !verifiedIsolatedRsyncTarget(task, grant.TargetIdentity) {
		return fmt.Errorf("%w: %w", backupasset.ErrConflict, errAutoLinkTargetIdentity)
	}
	if kind == backupasset.ProviderRsync || kind == backupasset.ProviderRclone || kind == backupasset.ProviderRestic {
		if task.PolicyID != nil {
			var policy model.Policy
			if err := tx.First(&policy, *task.PolicyID).Error; err != nil {
				return err
			}
			task.Policy = &policy
		}
		fingerprint := model.TaskRunBackupConfigFingerprint(task)
		if fingerprint == "" {
			return fmt.Errorf("%w: task execution provenance unavailable", backupasset.ErrConflict)
		}
		// Retain the task-specific fence, including older unkeyed attempts;
		// shared Rclone writers are separately ordered by completion time.
		query := tx.Model(&model.TaskRun{}).Where("LOWER(trigger_type) NOT IN ?", []string{"restore", "drill"})
		if kind == backupasset.ProviderRestic {
			// A failed Restic backup cannot overwrite a committed native snapshot.
			query = query.Where("task_id = ? AND node_id_snapshot = ? AND status = ? AND backup_config_fingerprint = ?", task.ID, task.NodeID, model.TaskRunStatusSuccess, fingerprint)
		} else {
			query = query.Where("task_id = ?", task.ID)
		}
		var latest model.TaskRun
		result := query.Select("task_id", "node_id_snapshot", "status", "backup_generation_state", "backup_config_fingerprint", "resource_key").Order("id DESC").Limit(1).Find(&latest)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 || latest.TaskID != task.ID || latest.NodeIDSnapshot != task.NodeID || latest.Status != model.TaskRunStatusSuccess || latest.BackupConfigFingerprint != fingerprint ||
			(kind != backupasset.ProviderRestic && latest.BackupGenerationState != model.TaskRunGenerationStateVerified) {
			return fmt.Errorf("%w: no current verified backup", backupasset.ErrConflict)
		}
		if kind == backupasset.ProviderRclone {
			identity, ok := model.TaskRunResourceIdentityForTask(task)
			if !ok || latest.ResourceKey != identity.Key {
				return backupasset.ErrConflict
			}
			heads, err := VerifiedMutableRcloneHeads(tx.Statement.Context, tx, []string{identity.Key})
			if err != nil {
				return err
			}
			head, ok := heads[identity.Key]
			if !ok || head.TaskID != task.ID || head.NodeIDSnapshot != task.NodeID || head.BackupConfigFingerprint != fingerprint {
				return fmt.Errorf("%w: no current verified backup", backupasset.ErrConflict)
			}
		}
	}
	return nil
}

// A native repository may be shared only when it is already in active use and
// has no import, disconnection, or access-replacement history. The new Task's
// independently probed native identity is checked by Connect before this call.
func validateAutoLinkSharedRestic(tx *gorm.DB, task model.Task, repository model.BackupRepository) error {
	blocked := func() error {
		return fmt.Errorf("%w: automatic shared repository is not proven", backupasset.ErrConflict)
	}
	if bindingProviderForTask(task) != backupasset.ProviderRestic || repository.ProviderKind != string(backupasset.ProviderRestic) || repository.VersionMode != string(backupasset.VersionNativeSnapshot) || repository.Status != string(backupasset.RepositoryOnline) || repository.RepositoryIdentity == nil || !strings.HasPrefix(*repository.RepositoryIdentity, provider.NativeResticIdentityPrefix) {
		return blocked()
	}
	var count int64
	if err := tx.Model(&model.TaskRepositoryLink{}).Where("repository_id = ? AND (unlinked_at IS NOT NULL OR publication_mode <> ?)", repository.ID, backupasset.PublicationNativeSnapshot).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return blocked()
	}
	if err := tx.Model(&model.TaskRepositoryLink{}).Where("repository_id = ? AND unlinked_at IS NULL AND task_id IS NOT NULL", repository.ID).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return blocked()
	}
	if err := tx.Model(&model.RepositoryAccessBinding{}).Where("repository_id = ? AND (status <> ? OR revoked_at IS NOT NULL)", repository.ID, bindingStatusActive).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return blocked()
	}
	var binding model.RepositoryAccessBinding
	if err := tx.Where("repository_id = ? AND status = ?", repository.ID, bindingStatusActive).First(&binding).Error; err != nil {
		return err
	}
	if err := ensureRetainedBindingTaskAvailable(tx, binding); err != nil {
		return err
	}
	if err := tx.Model(&model.BackupAssetConfigImportRef{}).Where("entity_kind = ? AND local_entity_id = ?", "repository", repository.ID).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return blocked()
	}
	if err := tx.Table("backup_repository_import_candidates").Where("repository_id = ?", repository.ID).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return blocked()
	}
	return nil
}

// loadAutoLinkTaskSnapshot ensures the provider sees only the exact scope
// approved by an administrator, even when a Task is concurrently edited.
func (service *Service) loadAutoLinkTaskSnapshot(ctx context.Context, request ConnectRequest) (model.Task, error) {
	var task model.Task
	err := service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := authoritylock.LockAutomation(ctx, tx); err != nil {
			return err
		}
		if service.autoConnectAdmission == nil {
			return fmt.Errorf("%w: automatic admission unavailable", backupasset.ErrInvalidState)
		}
		if err := service.autoConnectAdmission(ctx, tx); err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&task, request.TaskID).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&task.Node, task.NodeID).Error; err != nil {
			return err
		}
		if task.Node.SSHKeyID != nil {
			var key model.SSHKey
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&key, *task.Node.SSHKeyID).Error; err != nil {
				return err
			}
			task.Node.SSHKey = &key
		}
		return validateAutoLinkCommit(tx, request, task, model.BackupRepository{}, true)
	})
	return task, err
}
