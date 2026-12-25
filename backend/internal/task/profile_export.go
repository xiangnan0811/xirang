package task

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/profile"
	"xirang/backend/internal/task/executor"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Classify hooks against the credential version that owns them. Rotation locks
// the credential first and clears matching generated hooks in the same commit.
// A stale hook must never become a custom command by comparison with a new key.
func (m *Manager) prepareProfileExport(ctx context.Context, task *model.Task) (*executor.RsyncExport, error) {
	p := task.Policy
	emptySource := strings.TrimSpace(task.RsyncSource) == ""
	if p == nil || strings.TrimSpace(p.AppProfile) == "" {
		if p != nil && p.BackupScope != "" {
			return nil, errors.New("数据库备份范围缺少内置数据库模板")
		}
		if task.ExecutorType == "rsync" && emptySource {
			return nil, errors.New("空备份源仅适用于策略内置数据库导出")
		}
		return nil, nil
	}
	databaseOnly := p.BackupScope == "database_only"
	if (p.BackupScope != "" && !databaseOnly && p.BackupScope != "database_and_files") ||
		(databaseOnly && (!emptySource || strings.TrimSpace(p.SourcePath) != "")) ||
		(!databaseOnly && task.ExecutorType == "rsync" && emptySource) ||
		(p.BackupScope == "database_and_files" && strings.TrimSpace(p.SourcePath) == "") {
		return nil, errors.New("数据库备份范围与备份源不匹配")
	}
	if p.AppCredentialID == nil || *p.AppCredentialID == 0 {
		return nil, errors.New("应用感知备份缺少凭据")
	}
	var credential model.AppCredential
	err := m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&credential, *p.AppCredentialID).Error; err != nil {
			return errors.New("无法读取应用凭据")
		}
		var current model.Policy
		if err := tx.First(&current, p.ID).Error; err != nil || current.AppProfile != p.AppProfile || current.BackupScope != p.BackupScope || current.SourcePath != p.SourcePath || current.AppCredentialID == nil ||
			*current.AppCredentialID != credential.ID || current.PreHook != p.PreHook || current.PostHook != p.PostHook {
			return errors.New("应用策略或凭据已变化，无法确认本次导出配置")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	access, err := profile.ResolveAppProfileAccessFromRaw(credential.Config)
	if err != nil {
		return nil, err
	}
	config := access.Config()
	pre, post, err := profile.RenderHooks(p.AppProfile, config)
	if err != nil {
		return nil, err
	}
	if p.PostHook == post {
		p.PostHook = ""
	}
	if strings.TrimSpace(p.PreHook) != "" && p.PreHook != pre {
		if p.BackupScope != "" {
			return nil, errors.New("数据库备份范围不能使用自定义前置钩子")
		}
		return nil, nil
	}
	p.PreHook = ""
	if credential.Type != p.AppProfile {
		return nil, errors.New("内置数据库模板与凭据类型不匹配")
	}
	if task.ExecutorType != "rsync" || strings.TrimSpace(task.Node.Host) == "" || strings.TrimSpace(task.RsyncTarget) == "" {
		return nil, errors.New("内置数据库导出需要 SSH 节点和 Rsync 备份目标")
	}
	if databaseOnly && !isLegacyMutableRsyncTask(*task) {
		return nil, errors.New("仅数据库备份不支持版本化仓库")
	}
	if _, err := ParseRsyncPublicationConfigV1(task.ExecutorConfig); err != nil {
		return nil, err
	}
	if !isLegacyMutableRsyncTask(*task) && m.publicationCoordinator == nil {
		return nil, errors.New("数据库备份缺少版本化发布服务")
	}
	// A retained task can outlive its policy assignment. A manually linked
	// task alone cannot grant use of the policy's database on another node.
	var binding model.PolicyNode
	if task.Source != "policy" || task.PolicyID == nil || *task.PolicyID != p.ID || task.Node.ID != task.NodeID ||
		m.db.WithContext(ctx).Where("policy_id = ? AND node_id = ?", p.ID, task.NodeID).First(&binding).Error != nil {
		return nil, errors.New("未能确认内置数据库导出的策略任务与节点授权")
	}
	script, name, err := profile.ExportScript(p.AppProfile, config)
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(p.HookTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	bound := *task
	return &executor.RsyncExport{Filename: name, DatabaseOnly: databaseOnly, Write: func(ctx context.Context, dst io.Writer) error {
		hookCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if err := executor.StreamProfileExport(hookCtx, bound, script, dst); err != nil {
			return fmt.Errorf("%s 数据库导出失败: %w", p.AppProfile, err)
		}
		return nil
	}}, nil
}
