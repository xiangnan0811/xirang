package policy

import (
	"context"
	"errors"
	"fmt"
	pathpkg "path"
	"strings"

	"xirang/backend/internal/apperr"
	"xirang/backend/internal/config"
	"xirang/backend/internal/model"
	"xirang/backend/internal/profile"
	"xirang/backend/internal/repository"

	"gorm.io/gorm"
)

const (
	BackupScopeDatabaseOnly     = "database_only"
	BackupScopeDatabaseAndFiles = "database_and_files"
)

// ErrBackupScopeChangeBlocked prevents reusing an established destination for
// a different capture layout. The dedicated legacy repair path owns its own
// explicitly confirmed target transition.
var ErrBackupScopeChangeBlocked = errors.New("已有备份使用此策略，不能直接切换仅数据库范围；请新建策略并确认新备份后再停用旧策略")

// ValidateBackupScopeTransition is called under the target ownership lock by
// writers and against the read snapshot by import preview.
func ValidateBackupScopeTransition(db *gorm.DB, current, next model.Policy) error {
	if (current.BackupScope == BackupScopeDatabaseOnly) == (next.BackupScope == BackupScopeDatabaseOnly) {
		return nil
	}
	if current.ID == 0 {
		return nil
	}
	var count int64
	if err := db.Model(&model.Task{}).Where("policy_id = ?", current.ID).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return ErrBackupScopeChangeBlocked
	}
	if db.Migrator().HasTable(&model.DatabaseBackupRepair{}) || db.Migrator().HasTable("schema_migrations") {
		if err := db.Model(&model.DatabaseBackupRepair{}).Where("policy_id = ?", current.ID).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return ErrBackupScopeChangeBlocked
		}
	}
	if !current.IsTemplate {
		if err := db.Model(&model.PolicyNode{}).Where("policy_id = ?", current.ID).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return ErrBackupScopeChangeBlocked
		}
	}
	return nil
}

// ValidateBackupScope validates explicit database capture semantics. The empty
// scope retains legacy behavior and does not claim database-only authority.
func ValidateBackupScope(p model.Policy) error {
	source := strings.TrimSpace(p.SourcePath)
	switch p.BackupScope {
	case "":
		if source == "" {
			return fmt.Errorf("策略源路径不能为空")
		}
		return nil
	case BackupScopeDatabaseOnly, BackupScopeDatabaseAndFiles:
		if _, ok := profile.GetProfile(p.AppProfile); !ok || p.AppCredentialID == nil || *p.AppCredentialID == 0 {
			return fmt.Errorf("数据库备份范围需要内置数据库类型和凭据")
		}
		if strings.TrimSpace(p.PreHook) != "" {
			return fmt.Errorf("数据库备份范围不能与自定义前置钩子同时使用")
		}
		if p.BackupScope == BackupScopeDatabaseOnly && source != "" {
			return fmt.Errorf("仅数据库备份不能指定文件源路径")
		}
		if p.BackupScope == BackupScopeDatabaseAndFiles && source == "" {
			return fmt.Errorf("数据库和文件备份需要文件源路径")
		}
		return nil
	default:
		return fmt.Errorf("不支持的备份范围")
	}
}

// ValidateBackupScopeCredential confirms that an explicit database scope can
// use the selected credential for its built-in exporter.
func ValidateBackupScopeCredential(db *gorm.DB, p model.Policy) error {
	if err := ValidateBackupScope(p); err != nil {
		return err
	}
	if p.BackupScope == "" {
		return nil
	}
	var credential model.AppCredential
	if err := db.First(&credential, *p.AppCredentialID).Error; err != nil {
		return fmt.Errorf("无法读取数据库凭据: %w", err)
	}
	if credential.Type != p.AppProfile {
		return fmt.Errorf("内置数据库类型与凭据类型不匹配")
	}
	return nil
}

// ErrTemplateNotFound is returned when a template policy is not found by ID.
var ErrTemplateNotFound = errors.New("模板策略不存在")

// ErrNotTemplate is returned when the requested policy is not a template.
var ErrNotTemplate = errors.New("该策略不是模板")

// PolicyService provides policy-related business logic (validation, cloning, etc.).
type PolicyService struct {
	repo   repository.PolicyRepository
	runner TaskRunner
}

// NewPolicyService creates a new PolicyService.
func NewPolicyService(repo repository.PolicyRepository, runner TaskRunner) *PolicyService {
	return &PolicyService{repo: repo, runner: runner}
}

// CloneFromTemplate clones a template policy into a new non-template policy.
// The new policy has Enabled=false, DrillEnabled=false, IsTemplate=false, and
// TargetPath set to config.BackupRoot. Node associations are copied from the template.
func (s *PolicyService) CloneFromTemplate(ctx context.Context, templateID uint) (*model.Policy, error) {
	tmpl, err := s.repo.FindByIDWithNodes(ctx, templateID)
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			return nil, ErrTemplateNotFound
		}
		return nil, apperr.WrapDBError(err)
	}
	if !tmpl.IsTemplate {
		return nil, ErrNotTemplate
	}

	var newPolicy model.Policy
	err = s.repo.Transaction(ctx, func(txRepo repository.PolicyRepository) error {
		// The template observed before the transaction may have been undone.
		// Re-read it after the repository's target ownership lock.
		fresh, err := txRepo.FindByIDWithNodes(ctx, templateID)
		if err != nil {
			if errors.Is(err, apperr.ErrNotFound) {
				return ErrTemplateNotFound
			}
			return apperr.WrapDBError(err)
		}
		if !fresh.IsTemplate {
			return ErrNotTemplate
		}
		tmpl = fresh
		if locker, ok := txRepo.(interface {
			LockPolicyCloneReferences(context.Context, []model.Node, *uint) error
		}); ok {
			if err := locker.LockPolicyCloneReferences(ctx, tmpl.Nodes, tmpl.DrillTargetNodeID); err != nil {
				return err
			}
		}
		newPolicy = model.Policy{
			Name:                tmpl.Name + " (副本)",
			Description:         tmpl.Description,
			SourcePath:          tmpl.SourcePath,
			BackupScope:         tmpl.BackupScope,
			TargetPath:          config.BackupRoot,
			CronSpec:            tmpl.CronSpec,
			ExcludeRules:        tmpl.ExcludeRules,
			BwLimit:             tmpl.BwLimit,
			BandwidthSchedule:   tmpl.BandwidthSchedule,
			RetentionDays:       tmpl.RetentionDays,
			RPOMinutes:          tmpl.RPOMinutes,
			RTOMinutes:          tmpl.RTOMinutes,
			RetentionMode:       tmpl.RetentionMode,
			KeepDaily:           tmpl.KeepDaily,
			KeepWeekly:          tmpl.KeepWeekly,
			KeepMonthly:         tmpl.KeepMonthly,
			KeepYearly:          tmpl.KeepYearly,
			MaxConcurrent:       tmpl.MaxConcurrent,
			SkipNext:            tmpl.SkipNext,
			Enabled:             false,
			VerifyEnabled:       tmpl.VerifyEnabled,
			VerifySampleRate:    tmpl.VerifySampleRate,
			IsTemplate:          false,
			PreHook:             tmpl.PreHook,
			PostHook:            tmpl.PostHook,
			HookTimeoutSeconds:  tmpl.HookTimeoutSeconds,
			AppProfile:          tmpl.AppProfile,
			AppCredentialID:     tmpl.AppCredentialID,
			MaxExecutionSeconds: tmpl.MaxExecutionSeconds,
			MaxRetries:          tmpl.MaxRetries,
			RetryBaseSeconds:    tmpl.RetryBaseSeconds,
			EscalationPolicyID:  tmpl.EscalationPolicyID,
			DrillEnabled:        false,
			DrillCron:           tmpl.DrillCron,
			DrillTargetNodeID:   tmpl.DrillTargetNodeID,
			DrillRestorePath:    tmpl.DrillRestorePath,
			DrillPreVerify:      tmpl.DrillPreVerify,
			DrillVerify:         tmpl.DrillVerify,
			DrillPostVerify:     tmpl.DrillPostVerify,
			DrillAutoCleanup:    tmpl.DrillAutoCleanup,
		}
		if err := txRepo.CreateWithExplicitValues(ctx, &newPolicy, model.PolicyCreateExplicitColumns()...); err != nil {
			return apperr.WrapDBError(err)
		}
		for _, n := range tmpl.Nodes {
			pn := model.PolicyNode{PolicyID: newPolicy.ID, NodeID: n.ID}
			if err := txRepo.CreatePolicyNode(ctx, &pn); err != nil {
				return apperr.WrapDBError(err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Reload with node associations.
	result, err := s.repo.FindByIDWithNodes(ctx, newPolicy.ID)
	if err != nil {
		return nil, apperr.WrapDBError(err)
	}
	return result, nil
}

// ValidateHookCommand validates a hook command for shell injection risks.
// It rejects shell metacharacters and known dangerous programs.
func ValidateHookCommand(cmd string) error {
	if len(cmd) > 2048 {
		return fmt.Errorf("hook 命令长度不能超过 2048 个字符")
	}
	for _, ch := range []string{";", "|", "&", "`", "$", "(", ")", "{", "}", "<", ">", "!", "\\", "\n", "\r"} {
		if strings.Contains(cmd, ch) {
			return fmt.Errorf("hook 命令包含不允许的字符: %s", ch)
		}
	}
	blocked := map[string]bool{
		"curl": true, "wget": true, "nc": true, "ncat": true,
		"python": true, "python3": true, "perl": true, "ruby": true,
		"bash": true, "sh": true, "zsh": true, "php": true, "node": true,
		"ssh": true, "scp": true, "telnet": true, "base64": true,
	}
	for _, part := range strings.Fields(strings.ToLower(cmd)) {
		base := part
		if idx := strings.LastIndex(part, "/"); idx >= 0 {
			base = part[idx+1:]
		}
		if blocked[base] {
			return fmt.Errorf("hook 命令包含不允许的程序: %s", base)
		}
	}
	return nil
}

// ValidateDrillRestorePath validates a drill restore path for safety.
// It requires an absolute path, rejects ".." and shell metacharacters,
// and blocks system-critical directories.
func ValidateDrillRestorePath(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil
	}
	if !strings.HasPrefix(trimmed, "/") {
		return fmt.Errorf("drill_restore_path 必须是绝对路径")
	}
	if strings.Contains(trimmed, "..") {
		return fmt.Errorf("drill_restore_path 不能包含 \"..\"")
	}
	if strings.ContainsAny(trimmed, ";|&$`\\\"'(){}[]<>!#~*?\n\r") {
		return fmt.Errorf("drill_restore_path 包含非法字符")
	}
	cleanPath := pathpkg.Clean(trimmed)
	forbidden := []string{"/", "/etc", "/usr", "/bin", "/sbin", "/boot", "/dev", "/proc", "/sys", "/run", "/var/run"}
	for _, p := range forbidden {
		if cleanPath == p || strings.HasPrefix(cleanPath, p+"/") {
			return fmt.Errorf("drill_restore_path 禁止恢复到系统目录: %s", p)
		}
	}
	return nil
}
