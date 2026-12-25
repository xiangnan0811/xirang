package task

import (
	"errors"
	"strings"

	"gorm.io/gorm"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
	"xirang/backend/internal/profile"
)

// CancelQueuedForDatabaseRepair supersedes only unstarted scheduler intents
// under the same task lock as the confirmed destination change.
func CancelQueuedForDatabaseRepair(tx *gorm.DB, taskID uint) error {
	return cancelQueuedCronOccurrencesTx(tx, taskID, "数据库备份配置已更新，原定时执行已取消")
}

func databaseOnlyWriter(t model.Task) bool {
	return t.ExecutorType == "rsync" && t.Source == "policy" && t.PolicyID != nil && t.Policy != nil && t.Policy.ID == *t.PolicyID && t.Policy.BackupScope == "database_only" && t.Policy.AppProfile != "" && t.Policy.SourcePath == "" && t.RsyncSource == ""
}

// Both reservation and worker admission pass this gate. A paused task can be
// re-enabled by policy synchronization, so Enabled alone is not a repair lock.
func validateDatabaseWriter(tx *gorm.DB, t model.Task, owner policy.TargetOwner, writingBackup bool) error {
	if err := policy.ValidateProtectedTargets(tx, []policy.TargetOwner{owner}); err != nil {
		return err
	}
	if t.ExecutorType != "rsync" {
		return nil
	}
	if writingBackup && t.Policy != nil && t.Source == "policy" && profile.LegacyExportSource(t.Policy.AppProfile, t.RsyncSource) {
		builtin := strings.TrimSpace(t.Policy.PreHook) == ""
		if !builtin && t.Policy.AppCredentialID != nil {
			access, err := profile.ResolveAppProfileAccess(tx, *t.Policy.AppCredentialID)
			if err != nil {
				return err
			}
			pre, _, err := profile.RenderHooks(t.Policy.AppProfile, access.Config())
			if err != nil {
				return err
			}
			builtin = t.Policy.PreHook == pre
		}
		if builtin {
			return errors.New("旧版数据库单文件备份需要先检查配置，原文件已保留")
		}
	}
	if !tx.Migrator().HasTable(&model.DatabaseBackupRepair{}) && !tx.Migrator().HasTable("schema_migrations") {
		return nil
	}
	var r model.DatabaseBackupRepair
	if err := tx.Where("task_id = ?", t.ID).Limit(1).Find(&r).Error; err != nil {
		return err
	}
	if r.TaskID != 0 {
		if r.State != "ready" || t.RsyncTarget != r.NewTarget || t.NodeID != r.NodeID || t.PolicyID == nil || *t.PolicyID != r.PolicyID {
			return errors.New("数据库备份目标尚未准备完成或归属发生变化")
		}
		identity, err := policy.DirectoryIdentity(t.RsyncTarget)
		if err != nil || identity != r.DirectoryIdentity {
			return errors.New("数据库备份目录已变化，请重新检查存储")
		}
	}
	if t.Policy != nil && t.Policy.BackupScope == "database_only" && (!databaseOnlyWriter(t) || r.TaskID == 0) {
		return errors.New("仅数据库备份需要先准备独立备份目录")
	}
	return nil
}
