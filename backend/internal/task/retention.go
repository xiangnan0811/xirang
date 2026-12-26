package task

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task/executor"
)

// ManagedRecoveryPointRetentionRequest is the private, exact handoff from the
// Task compatibility loop to the managed RecoveryPoint lifecycle owner. It
// deliberately excludes paths, locators, credentials, and executor policy.
type ManagedRecoveryPointRetentionRequest struct {
	TaskID           uint
	PolicyID         uint
	RepositoryID     string
	RecoveryPointIDs []string
}

// ManagedRecoveryPointRetention owns retention after the lineage guard proves
// that a Task has managed immutable RecoveryPoints.
type ManagedRecoveryPointRetention interface {
	EnforceManagedRetention(context.Context, ManagedRecoveryPointRetentionRequest) error
}

func (m *Manager) enforceRetention() {
	log := logger.Module("task")

	var policies []model.Policy
	// GFS 模式策略也纳入保留清理（即使 retention_days=0），排除模板策略
	if err := m.db.Where("(retention_days > 0 OR retention_mode = 'gfs') AND enabled = ? AND is_template = ?", true, false).Preload("Nodes").Find(&policies).Error; err != nil {
		log.Error().Err(err).Msg("查询保留策略失败")
		return
	}

	for _, policy := range policies {
		m.enforceRetentionForPolicy(policy)
	}
}

func (m *Manager) enforceRetentionForPolicy(policy model.Policy) {
	log := logger.Module("task")

	var tasks []model.Task
	if err := m.db.Where("policy_id = ? AND source = ? AND archived_at IS NULL", policy.ID, "policy").
		Preload("Node").Preload("Node.SSHKey").Find(&tasks).Error; err != nil {
		log.Warn().Uint("policy_id", policy.ID).Err(err).Msg("查询策略关联任务失败")
		return
	}

	for _, task := range tasks {
		switch strings.ToLower(task.ExecutorType) {
		case "rsync":
			m.enforceRsyncRetention(policy, task)
		case "restic":
			m.enforceResticRetention(policy, task)
		case "rclone":
			m.enforceRcloneRetention(policy, task)
		}
	}
}

func (m *Manager) enforceRsyncRetention(policy model.Policy, task model.Task) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	session, legacy := m.beginRetentionAuthority(ctx, policy, task)
	if !legacy {
		return
	}
	if session != nil {
		defer func() { _ = session.Close() }()
	}
	m.rejectLegacyMutableRetention(ctx, task)
}

func (m *Manager) enforceResticRetention(policy model.Policy, task model.Task) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	session, legacy := m.beginRetentionAuthority(ctx, policy, task)
	if !legacy {
		return
	}
	if session != nil {
		defer func() { _ = session.Close() }()
	}

	// The compatibility admission proves only that managed history is absent;
	// untagged forget still cannot prove ownership of every repository snapshot.
	m.pauseLegacyRetention(ctx, task)
}

func (m *Manager) enforceRcloneRetention(policy model.Policy, task model.Task) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	session, legacy := m.beginRetentionAuthority(ctx, policy, task)
	if !legacy {
		return
	}
	if session != nil {
		defer func() { _ = session.Close() }()
	}
	m.rejectLegacyMutableRetention(ctx, task)
}

func (m *Manager) beginRetentionAuthority(ctx context.Context, policy model.Policy, task model.Task) (publication.LineageSession, bool) {
	if m.lineageGuard == nil {
		return nil, true
	}
	session, err := m.lineageGuard.Begin(ctx, task.ID, publication.OperationLegacyRetention)
	if err != nil || session == nil {
		if session != nil {
			_ = session.Close()
		}
		m.pauseLegacyRetention(ctx, task)
		return nil, false
	}
	switch session.Mode() {
	case publication.LineageCompatibility:
		return session, true
	case publication.LineageExact:
		defer func() { _ = session.Close() }()
		if err := m.delegateManagedRetention(ctx, policy, task, session); err != nil {
			m.pauseLegacyRetention(ctx, task)
		} else if m.alertDispatcher != nil && len(session.CommittedPoints()) > 0 {
			if err := m.alertDispatcher.ResolveAlertsByErrorCode(alerting.LegacyRetentionPausedCode(task.ID), "保留清理的精确归属与策略已确认"); err != nil {
				logger.Module("task").Warn().Uint("task_id", task.ID).Err(err).Msg("无法恢复保留清理告警")
			}
		}
		return nil, false
	default:
		_ = session.Close()
		m.pauseLegacyRetention(ctx, task)
		return nil, false
	}
}

func (m *Manager) delegateManagedRetention(ctx context.Context, policy model.Policy, task model.Task, session publication.LineageSession) error {
	if m.managedRetention == nil || task.ID == 0 || policy.ID == 0 || session == nil {
		return fmt.Errorf("managed RecoveryPoint retention authority is unavailable")
	}
	repositoryID := session.RepositoryID()
	if backupasset.ValidateOpaqueID(repositoryID) != nil {
		return fmt.Errorf("managed RecoveryPoint retention authority is unavailable")
	}
	points := session.CommittedPoints()
	pointIDs := make([]string, 0, len(points))
	for _, point := range points {
		if backupasset.ValidateOpaqueID(point.RecoveryPointID) != nil {
			return fmt.Errorf("managed RecoveryPoint retention identity is invalid")
		}
		pointIDs = append(pointIDs, point.RecoveryPointID)
	}
	sort.Strings(pointIDs)
	for index := 1; index < len(pointIDs); index++ {
		if pointIDs[index] == pointIDs[index-1] {
			return fmt.Errorf("managed RecoveryPoint retention identity is duplicated")
		}
	}
	if len(pointIDs) == 0 {
		return nil
	}
	return m.managedRetention.EnforceManagedRetention(ctx, ManagedRecoveryPointRetentionRequest{
		TaskID:           task.ID,
		PolicyID:         policy.ID,
		RepositoryID:     repositoryID,
		RecoveryPointIDs: pointIDs,
	})
}

func (m *Manager) blockLegacyRetention(ctx context.Context, taskID uint) {
	m.recordLegacyResticBlock(ctx, taskID, nil, publication.OperationLegacyRetention)
	logger.Module("task").Warn().Uint("task_id", taskID).Msg("保留清理已被安全边界阻止")
}

func (m *Manager) pauseLegacyRetention(ctx context.Context, task model.Task) {
	m.blockLegacyRetention(ctx, task.ID)
	if m.alertDispatcher != nil {
		if err := m.alertDispatcher.RaiseLegacyRetentionPaused(task); err != nil {
			logger.Module("task").Warn().Uint("task_id", task.ID).Err(err).Msg("无法记录保留清理暂停告警")
		}
	}
}

func (m *Manager) rejectLegacyMutableRetention(ctx context.Context, task model.Task) {
	const reason = "旧版可变备份树没有版本年龄证据，已拒绝破坏性保留清理"
	m.pauseLegacyRetention(ctx, task)
	if m.logDispatcher != nil {
		m.logDispatcher.Dispatch(task.ID, nil, "warn", reason, task.Status)
	}
	logger.Module("task").Warn().Uint("task_id", task.ID).Msg(reason)
}

// shellEscape delegates to executor.ShellEscape for consistency.
func shellEscape(s string) string {
	return executor.ShellEscape(s)
}
