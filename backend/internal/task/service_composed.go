package task

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"gorm.io/gorm"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/repository"
	"xirang/backend/internal/rsyncconfinement"
)

// SyncBackupSourceCredentials updates references in the caller's transaction.
func SyncBackupSourceCredentials(tx *gorm.DB, taskID uint, config backupsource.Config) error {
	normalized, err := backupsource.Normalize(config)
	if err != nil {
		return err
	}
	return backupsource.SyncCredentials(tx, taskID, normalized)
}

type sourceReferenceRepository interface {
	SyncBackupSourceCredentials(context.Context, uint, backupsource.Config) error
}

func syncSourceRefs(ctx context.Context, repo repository.TaskRepository, taskID uint, raw string) error {
	cfg, err := backupsource.Decode(raw)
	if err != nil {
		return newValidationError("无效的备份来源")
	}
	writer, ok := repo.(sourceReferenceRepository)
	if !ok {
		return fmt.Errorf("source credential reference storage unavailable")
	}
	if err := writer.SyncBackupSourceCredentials(ctx, taskID, cfg); err != nil {
		return newValidationError("无效或不可用的来源凭据")
	}
	return nil
}

type composedHistoryRepository interface {
	HasTaskRepositoryHistory(context.Context, uint) (bool, error)
}

// The caller holds the Task row lock. Activation takes the same lock before
// creating a link, so the history read cannot race its commit. Unlinked history
// also matters: activation cannot be repeated once a Task has had a link.
func validateComposedIdentityChange(ctx context.Context, repo repository.TaskRepository, taskID uint) error {
	history, ok := repo.(composedHistoryRepository)
	if !ok {
		return fmt.Errorf("composed repository history storage unavailable")
	}
	hasHistory, err := history.HasTaskRepositoryHistory(ctx, taskID)
	if err != nil {
		return fmt.Errorf("查询组合备份仓库历史失败: %w", err)
	}
	if hasHistory {
		return newValidationError("已设置存储的组合备份任务不能更改节点或备份目标")
	}
	return nil
}

func validateComposedTaskInput(req CreateTaskInput, requireTarget bool) error {
	if req.PolicyID != nil || req.DependsOnTaskID != nil || req.Command != "" || req.RsyncSource != "" {
		return newValidationError("组合备份不支持策略、依赖、命令或单一源路径")
	}
	if req.ExecutorConfig != "" && !json.Valid([]byte(req.ExecutorConfig)) {
		return newValidationError("executor_config 必须是合法的 JSON 格式")
	}
	cfg, err := backupsource.Decode(req.BackupSourcesJSON)
	if err != nil {
		return newValidationError("无效的备份来源: " + err.Error())
	}
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return newValidationError("Rsync 路径策略配置无效")
	}
	for _, source := range cfg.Sources {
		if source.Kind != backupsource.KindPostgres {
			if err := policy.ValidateSource(source.Path, "backup_sources.path"); err != nil {
				return newValidationError(err.Error())
			}
		}
	}
	target := strings.TrimSpace(req.RsyncTarget)
	if requireTarget && target == "" {
		return newValidationError("备份目标路径不能为空")
	}
	if target != "" {
		if !filepath.IsAbs(target) || strings.Contains(target, ":") {
			return newValidationError("备份目标必须是本地绝对路径")
		}
		if err := policy.ValidateTarget(target, "rsync_target"); err != nil {
			return newValidationError(err.Error())
		}
	}
	return nil
}
