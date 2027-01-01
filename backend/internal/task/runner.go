package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"xirang/backend/internal/anomaly"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/config"
	"xirang/backend/internal/credentialaudit"
	"xirang/backend/internal/cronutil"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/verifier"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// defaultGlobalTaskTimeout 是任务执行超时的兜底值（24h），仅在 Policy.MaxExecutionSeconds=0
// 且环境变量 TASK_MAX_EXECUTION_SECONDS 未设置时生效。可通过 globalTaskTimeoutOverride
// 在测试中覆盖。
const defaultGlobalTaskTimeout = 24 * time.Hour

var globalTaskTimeoutOverride time.Duration // 仅供测试，0 = 不覆盖

// stopTaskExecutionBeforeExecutor distinguishes an exhausted execution budget
// from cancellation while retaining the no-write boundary of preparation.
func (m *Manager) stopTaskExecutionBeforeExecutor(ctx context.Context, runID, taskID, nodeID uint, previous *model.Task, message string) error {
	if value, ok := m.pendingRuns.Load(taskID); ok {
		if ownership, ok := value.(*pendingRunOwnership); ok && ownership.cancellationKind() == pendingRunCancellationUser {
			// A user cancellation already owns the terminal decision, even if
			// this context first stopped because its deadline expired.
			return m.cancelTaskExecutionBeforeExecutor(runID, taskID, nodeID, previous, message)
		}
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return m.cancelTaskExecutionBeforeExecutor(runID, taskID, nodeID, previous, message)
	}
	message = "任务执行超时，尚未启动 executor: " + message
	finishedAt := time.Now().UTC()
	return m.failTaskExecutionBeforeExecutor(context.Background(), taskID, runID,
		map[string]interface{}{"next_run_at": cronutil.Next(previous.CronSpec), "last_error": message},
		map[string]interface{}{"finished_at": &finishedAt, "last_error": message})
}

// computeExecTimeout 计算单次任务执行的最大允许时长：
//   - 优先使用 Policy.MaxExecutionSeconds（>0 时）
//   - 否则读环境变量 TASK_MAX_EXECUTION_SECONDS（秒）
//   - 否则使用全局兜底 defaultGlobalTaskTimeout (24h)
//
// 返回值至少为 1 秒，避免 0 触发立即超时。
func computeExecTimeout(taskEntity model.Task) time.Duration {
	if taskEntity.Policy != nil && taskEntity.Policy.MaxExecutionSeconds > 0 {
		return time.Duration(taskEntity.Policy.MaxExecutionSeconds) * time.Second
	}
	if globalTaskTimeoutOverride > 0 {
		return globalTaskTimeoutOverride
	}
	if env := strings.TrimSpace(os.Getenv("TASK_MAX_EXECUTION_SECONDS")); env != "" {
		if v, err := strconv.Atoi(env); err == nil && v > 0 {
			return time.Duration(v) * time.Second
		}
	}
	return defaultGlobalTaskTimeout
}

var (
	tasksActive = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "xirang_tasks_active",
		Help: "Number of currently running tasks",
	})
)

func batchCommandOutcomeForFailedRun(
	taskEntity model.Task,
	exitCode int,
	err error,
	execCtx context.Context,
	runCtx context.Context,
) *batchCommandRunOutcome {
	fingerprint := model.BatchCommandTaskFingerprint(taskEntity)
	if strings.TrimSpace(fingerprint) == "" || err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		(execCtx != nil && (errors.Is(execCtx.Err(), context.Canceled) ||
			errors.Is(execCtx.Err(), context.DeadlineExceeded))) ||
		(runCtx != nil && (errors.Is(runCtx.Err(), context.Canceled) ||
			errors.Is(runCtx.Err(), context.DeadlineExceeded))) {
		return nil
	}
	var exitErr *executor.CommandExitError
	if errors.As(err, &exitErr) {
		if exitErr == nil || exitErr.ExitCode <= 0 || exitCode != exitErr.ExitCode {
			return nil
		}
		code := exitErr.ExitCode
		return &batchCommandRunOutcome{
			Fingerprint: fingerprint,
			Outcome:     "exit_failure",
			ExitCode:    &code,
		}
	}
	var noStartErr *executor.NoProcessStartError
	if errors.As(err, &noStartErr) && noStartErr != nil && exitCode == -1 {
		return &batchCommandRunOutcome{
			Fingerprint: fingerprint,
			Outcome:     "not_started",
		}
	}
	return nil
}

func (m *Manager) triggerCore(taskID uint, reason string, chainRunID string, upstreamRunID *uint, scheduledAt *time.Time) (uint, error) {
	return m.triggerCoreWithExpectedCronSpec(taskID, reason, chainRunID, upstreamRunID, scheduledAt, "")
}

func (m *Manager) triggerCoreWithExpectedCronSpec(
	taskID uint,
	reason string,
	chainRunID string,
	upstreamRunID *uint,
	scheduledAt *time.Time,
	expectedCronSpec string,
) (uint, error) {
	return m.triggerCoreWithAdmission(context.Background(), taskID, reason, chainRunID, upstreamRunID, scheduledAt, expectedCronSpec, nil)
}

func (m *Manager) triggerCoreWithAdmission(requestCtx context.Context, taskID uint, reason, chainRunID string, upstreamRunID *uint, scheduledAt *time.Time, expectedCronSpec string, admission *manualBackupAdmission) (uint, error) {
	linked := admission != nil && admission.expectedLinkedRevision != ""
	var cronScheduledAt *time.Time
	var cronOccurrenceID uint
	cronOccurrenceClaimed := false
	if reason == "cron" {
		cronScheduledAt = normalizeCronOccurrence(scheduledAt)
		if cronScheduledAt == nil {
			return 0, fmt.Errorf("cron occurrence timestamp required")
		}
		occurrence, err := m.ensureCronOccurrenceWithExpectedSpec(
			context.Background(), taskID, *cronScheduledAt, expectedCronSpec,
		)
		if err != nil {
			// A callback from a replaced schedule must not manufacture an
			// occurrence under the new schedule. The durable Task row is the
			// generation authority.
			if errors.Is(err, errCronScheduleChanged) {
				return 0, nil
			}
			// A removed task cannot have a durable occurrence because the
			// occurrence FK is authoritative. Scheduler callbacks for it are
			// therefore harmless no-ops.
			if strings.Contains(err.Error(), "任务不存在") {
				return 0, nil
			}
			return 0, err
		}
		if occurrence.State != model.TaskCronOccurrenceStateQueued || occurrence.TaskRunID != nil {
			return 0, nil
		}
		if err := m.advanceCronScheduleCursor(
			context.Background(), taskID, *cronScheduledAt, expectedCronSpec,
		); err != nil {
			return 0, err
		}
		cronOccurrenceID = occurrence.ID
	}

	// Intent is durable before this shutdown gate. A shutdown leaves a queued
	// occurrence for the next manager rather than dropping the scheduler tick.
	if m.shuttingDown.Load() {
		if reason == "chain" {
			return 0, errTaskChainBusy
		}
		if reason == "retry" || reason == "cron" {
			return 0, nil
		}
		return 0, fmt.Errorf("系统维护中，请稍候再试")
	}

	launchCtx, ownership, claimed := m.claimPendingRunOwnership(taskID)
	if !claimed {
		if linked {
			return 0, ErrManualBackupLinkedConflict
		}
		if reason == "cron" {
			// Another local runner owns the pending slot. It did not claim the
			// durable occurrence, so never clear that runner's lease.
			return 0, nil
		}
		if reason == "chain" {
			return 0, errTaskChainBusy
		}
		if reason == "retry" {
			return 0, nil
		}
		return 0, fmt.Errorf("该任务正在执行中，请勿重复触发")
	}
	scheduled := false
	registeredCancel := ownership.cancel
	defer m.releasePendingRunAdmission(ownership)
	defer func() {
		if !scheduled {
			if registeredCancel != nil {
				registeredCancel()
				if m.chainRunner != nil {
					m.chainRunner.Delete(taskID)
				}
			}
			m.pendingRuns.CompareAndDelete(taskID, ownership)
			if reason == "cron" && cronOccurrenceClaimed {
				// The occurrence is retried after quota, node, resource, or
				// local-busy refusal. Explicit disabled/skip paths settle it
				// before this defer runs, making this update a no-op.
				_ = m.releaseCronOccurrence(context.Background(), cronOccurrenceID)
			}
		}
	}()
	if reason == "cron" {
		claimed, err := m.claimCronOccurrence(context.Background(), cronOccurrenceID)
		cronOccurrenceClaimed = claimed
		if err != nil {
			return 0, err
		}
		if !claimed {
			return 0, nil
		}
	}

	var taskEntity model.Task
	result := m.db.Preload("Policy").Where("id = ?", taskID).Limit(1).Find(&taskEntity)
	if result.Error != nil {
		return 0, result.Error
	}
	if result.RowsAffected == 0 {
		if reason == "chain" {
			return 0, fmt.Errorf("链式任务不存在")
		}
		if reason == "retry" || reason == "cron" {
			return 0, nil
		}
		return 0, fmt.Errorf("任务不存在")
	}

	if reason == "retry" {
		current := ParseStatus(taskEntity.Status)
		if current != StatusRetrying {
			return 0, fmt.Errorf("当前任务状态不支持重试，请稍候再试")
		}
	}

	// Paused and archived tasks never enter an executor. Cron intent is made
	// explicitly auditable instead of being silently discarded.
	if taskEntity.ArchivedAt != nil || !taskEntity.Enabled ||
		(taskEntity.Policy != nil && !taskEntity.Policy.Enabled) {
		if admission != nil && admission.expectedRevision != "" && taskEntity.Policy != nil && !taskEntity.Policy.Enabled {
			return 0, ErrTaskRevisionConflict
		}
		if linked {
			return 0, ErrManualBackupLinkedConflict
		}
		if reason == "cron" {
			reasonText := "任务已暂停，定时执行已取消"
			if taskEntity.ArchivedAt != nil {
				reasonText = "任务已归档，定时执行已取消"
			} else if taskEntity.Policy != nil && !taskEntity.Policy.Enabled {
				reasonText = "策略已禁用，定时执行已取消"
			}
			_ = m.settleCronOccurrence(context.Background(), cronOccurrenceID,
				model.TaskCronOccurrenceStateCanceled, reasonText)
			return 0, nil
		}
		if reason == "chain" {
			skipReason := "任务已暂停，链式执行跳过"
			if taskEntity.ArchivedAt != nil {
				skipReason = "任务已归档，链式执行跳过"
			}
			if err := m.skipTask(taskEntity, chainRunID, upstreamRunID, skipReason); err != nil {
				return 0, err
			}
			return 0, nil
		}
		if taskEntity.ArchivedAt != nil {
			return 0, fmt.Errorf("任务已归档，请先恢复后再触发")
		}
		return 0, fmt.Errorf("任务已暂停，请先恢复后再触发")
	}

	if ParseStatus(taskEntity.Status) == StatusRunning {
		if linked {
			return 0, ErrManualBackupLinkedConflict
		}
		if reason == "cron" {
			return 0, nil
		}
		if reason == "chain" {
			return 0, errTaskChainBusy
		}
		return 0, fmt.Errorf("该任务正在执行中，请勿重复触发")
	}
	if reason == "cron" && ParseStatus(taskEntity.Status) == StatusRetrying {
		// Durable retry delivery owns next_run_at. A cron tick must not
		// create a competing attempt while that reservation is pending.
		return 0, nil
	}
	// 手动触发时，阻止有前置依赖的任务被直接执行，需从头节点触发
	if reason == "manual" && taskEntity.DependsOnTaskID != nil && *taskEntity.DependsOnTaskID > 0 {
		if linked {
			return 0, ErrManualBackupLinkedConflict
		}
		return 0, fmt.Errorf("该任务有前置依赖（任务 ID: %d），请从链头节点触发", *taskEntity.DependsOnTaskID)
	}
	if m.beforeTaskRunReservation != nil {
		m.beforeTaskRunReservation()
	}
	// Cancellation ownership precedes durable reservation. A concurrent Cancel
	// can therefore abort the caller-owned reservation transaction instead of
	// leaving a pending TaskRun whose goroutine has not registered yet.
	runCtx, runCancel := m.newRunContext(launchCtx, computeExecTimeout(taskEntity))
	ownership.addCancel(runCancel)
	stopRequestCancellation := context.AfterFunc(requestCtx, runCancel)
	defer stopRequestCancellation()
	if err := launchCtx.Err(); err != nil {
		return 0, err
	}
	if err := runCtx.Err(); err != nil {
		return 0, err
	}

	// Keep the process-local restore marker check atomic with the durable
	// admission plus TaskRun reservation. Cross-process exclusion is provided
	// by the coordinator's shared node-row boundary inside reserveTaskRun.
	nLock, err := m.lockTaskNodes(runCtx, taskEntity)
	if err != nil {
		return 0, err
	}
	conflicted, err := m.hasRunningConflict(taskEntity)
	if err != nil {
		nLock.Unlock()
		return 0, err
	}
	if conflicted {
		nLock.Unlock()
		if linked {
			return 0, ErrManualBackupLinkedConflict
		}
		if reason == "cron" {
			return 0, nil
		}
		return 0, fmt.Errorf("同节点有任务正在运行，请稍候再试")
	}
	// 检查同节点是否有恢复任务正在运行（恢复是破坏性操作，需要节点级互斥）
	if nLock.restoring {
		nLock.Unlock()
		if linked {
			return 0, ErrManualBackupLinkedConflict
		}
		if reason == "cron" {
			return 0, nil
		}
		return 0, fmt.Errorf("同节点有恢复任务正在运行，请稍候再试")
	}

	requestedRun := model.TaskRun{
		TaskID:               taskID,
		TriggerType:          reason,
		Status:               model.TaskRunStatusPending,
		ChainRunID:           chainRunID,
		UpstreamTaskRunID:    upstreamRunID,
		CronScheduledAt:      cronScheduledAt,
		CronOccurrenceID:     cronOccurrenceID,
		ExecutorTypeSnapshot: strings.ToLower(strings.TrimSpace(taskEntity.ExecutorType)),
	}
	var admissions []manualBackupAdmission
	if admission != nil {
		admissions = append(admissions, *admission)
	}
	run, err := m.reserveTaskRun(runCtx, taskEntity.NodeID, requestedRun, admissions...)
	stopRequestCancellation()
	nLock.Unlock()
	if errors.Is(err, errTaskChainRunHandled) {
		if run.ID != 0 {
			return run.ID, nil
		}
		return 0, fmt.Errorf("链式执行已有子任务但缺少执行记录")
	}
	if errors.Is(err, errCronOccurrenceHandled) || errors.Is(err, errCronOccurrenceClaimed) {
		return 0, nil
	}
	if err == nil && run.Status == model.TaskRunStatusSkipped {
		return run.ID, nil
	}
	if err != nil {
		if reason == "cron" {
			// The occurrence remains queued; the defer releases this core's
			// lease so another core can retry immediately.
			return 0, nil
		}
		if errors.Is(err, ErrNodeWriteConflict) {
			if linked {
				return 0, ErrManualBackupLinkedConflict
			}
			return 0, fmt.Errorf("同节点有恢复任务正在运行，请稍候再试: %w", err)
		}
		if errors.Is(err, ErrNodeWriteUnavailable) {
			return 0, fmt.Errorf("节点写入协调暂不可用，请稍候再试: %w", err)
		}
		return 0, fmt.Errorf("创建执行记录失败: %w", err)
	}
	if !m.handoffPendingRunAdmission(ownership) {
		if run.ID != 0 {
			if cancelErr := m.cancelTaskRunBeforeExecutorWithOwnership(taskID, run.ID, "任务已取消", ownership); cancelErr != nil &&
				!errors.Is(cancelErr, errTaskRunCASLost) && !errors.Is(cancelErr, gorm.ErrRecordNotFound) {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", run.ID).
					Err(cancelErr).Msg("关闭期间放弃任务执行记录失败")
			}
		}
		if reason == "chain" {
			return 0, errTaskChainBusy
		}
		if reason == "retry" || reason == "cron" {
			return 0, nil
		}
		return 0, fmt.Errorf("系统维护中，请稍候再试")
	}
	scheduled = true
	go func() {
		defer m.taskWG.Done()
		m.runTaskWithContext(taskID, run.ID, reason, chainRunID, runCtx, ownership, ownership.cancel)
	}()
	return run.ID, nil
}

func (m *Manager) populateRsyncBinary(task *model.Task) {
	if m == nil || task == nil || !strings.EqualFold(strings.TrimSpace(task.ExecutorType), "rsync") ||
		m.executorFactory == nil {
		return
	}
	resolved := m.executorFactory.Resolve(task.ExecutorType)
	provider, ok := resolved.(executor.RsyncBinaryProvider)
	if !ok {
		return
	}
	task.RsyncBinary = provider.RsyncBinary()
}

// armLegacyMutableGeneration persists the pre-provider write hold only after
// revalidating the immutable TaskRun binding. Rclone's keyed hold is fenced by
// the database partial unique index; historical unkeyed rows are serialized by
// the authoritative node row and rechecked under that same transaction.
func (m *Manager) armLegacyMutableGeneration(
	ctx context.Context,
	taskEntity *model.Task,
	taskID, runID uint,
	generationState string,
) error {
	if m == nil || m.db == nil || taskEntity == nil || taskID == 0 || runID == 0 {
		return fmt.Errorf("mutable writer generation arm persistence unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var refreshed model.Task
	preserveTaskBinding := false
	err := m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var run model.TaskRun
		runResult := tx.Select(
			"task_id", "status", "node_id_snapshot", "backup_config_fingerprint",
			"resource_key", "executor_type_snapshot",
		).Where("id = ? AND task_id = ? AND status = ?", runID, taskID, model.TaskRunStatusRunning).
			Limit(1).Find(&run)
		if runResult.Error != nil {
			return runResult.Error
		}
		if runResult.RowsAffected != 1 {
			return ErrNodeWriteStartLost
		}
		if !model.IsTaskRunNodeSnapshotAuthoritative(run.NodeIDSnapshot) ||
			run.NodeIDSnapshot != taskEntity.NodeID {
			return ErrNodeWriteStartLost
		}
		preserveTaskBinding = strings.TrimSpace(run.BackupConfigFingerprint) == ""

		taskResult := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Preload("Node").Preload("Node.SSHKey").Preload("Policy").
			Where("id = ?", taskID).Limit(1).Find(&refreshed)
		if taskResult.Error != nil {
			return taskResult.Error
		}
		if taskResult.RowsAffected != 1 || refreshed.NodeID != run.NodeIDSnapshot {
			return ErrNodeWriteStartLost
		}
		if run.BackupConfigFingerprint != "" &&
			run.BackupConfigFingerprint != model.TaskRunBackupConfigFingerprint(refreshed) {
			return errTaskRunBackupBindingMismatch
		}

		if strings.TrimSpace(run.ExecutorTypeSnapshot) != "" &&
			!strings.EqualFold(strings.TrimSpace(run.ExecutorTypeSnapshot), strings.TrimSpace(refreshed.ExecutorType)) {
			return errTaskRunBackupBindingMismatch
		}
		if isLegacyMutableRcloneTask(refreshed) {
			// Every legacy Rclone arm participates in the node-row boundary:
			// keyed-keyed races are fenced by the unique resource index, while
			// keyed-vs-historical rows share this lock and recheck.
			nodeLock := tx.Model(&model.Node{}).
				Where("id = ?", refreshed.NodeID).
				UpdateColumn("name", gorm.Expr("name"))
			if nodeLock.Error != nil {
				return nodeLock.Error
			}
			if nodeLock.RowsAffected != 1 {
				return ErrNodeWriteStartLost
			}
			identity, keyed := model.TaskRunResourceIdentityForTask(refreshed)
			if strings.TrimSpace(run.ResourceKey) != "" &&
				(!keyed || run.ResourceKey != identity.Key) {
				return errTaskRunBackupBindingMismatch
			}
			if strings.TrimSpace(run.ResourceKey) == "" {
				if err := rejectUnresolvedMutableGenerationTx(tx, &refreshed); err != nil {
					return err
				}
				if err := rejectSameNodeMutableGenerationTx(tx, &refreshed, runID); err != nil {
					return err
				}
			} else if err := rejectHistoricalUnresolvedMutableGenerationTx(tx, &refreshed); err != nil {
				return err
			}
		}

		armResult := tx.Model(&model.TaskRun{}).
			Where("id = ? AND task_id = ? AND status = ? AND backup_generation_state IN ?",
				runID, taskID, model.TaskRunStatusRunning,
				[]string{"", model.TaskRunGenerationStateDirty, model.TaskRunGenerationStateWriting}).
			Update("backup_generation_state", generationState)
		if armResult.Error != nil {
			if isActiveMutableResourceConflict(armResult.Error) {
				return fmt.Errorf("%w: shared mutable resource is already being written", ErrMutableGenerationUnresolved)
			}
			return armResult.Error
		}
		if armResult.RowsAffected != 1 {
			return ErrNodeWriteStartLost
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !preserveTaskBinding {
		rsyncBinary := taskEntity.RsyncBinary
		*taskEntity = refreshed
		taskEntity.RsyncBinary = rsyncBinary
	}
	return nil
}

func (m *Manager) clearLegacyMutableGenerationAfterNoStart(taskID, runID uint, markNoStart bool) error {
	noStartState := ""
	generationStates := []string{
		"",
		model.TaskRunGenerationStateDirty,
		model.TaskRunGenerationStateWriting,
		model.TaskRunGenerationStateUnknown,
	}
	if markNoStart {
		noStartState = model.TaskRunGenerationStateNoStart
		generationStates = append(generationStates, model.TaskRunGenerationStateNoStart)
	}
	result := m.db.Model(&model.TaskRun{}).
		Where("id = ? AND task_id = ? AND status = ? AND backup_generation_state IN ?",
			runID, taskID, model.TaskRunStatusRunning, generationStates).
		Update("backup_generation_state", noStartState)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("mutable writer no-start generation state could not be cleared")
	}
	return nil
}

func (m *Manager) runTask(taskID uint, runID uint, reason string, chainRunID string) {
	runCtx, runCancel := context.WithCancel(context.Background())
	m.chainRunner.Store(taskID, runCancel)
	m.runTaskWithContext(taskID, runID, reason, chainRunID, runCtx, nil, runCancel)
}

func (m *Manager) runTaskWithContext(
	taskID uint,
	runID uint,
	reason string,
	chainRunID string,
	runCtx context.Context,
	ownership *pendingRunOwnership,
	runCancel context.CancelFunc,
) {
	if ownership != nil {
		defer m.pendingRuns.CompareAndDelete(taskID, ownership)
	}
	defer m.locks.Delete(taskID) // 清理任务锁，防止 sync.Map 无限增长
	defer m.chainRunner.Delete(taskID)
	defer runCancel()

	ownerClaimed, ownerErr := m.claimTaskRunOwner(context.Background(), taskID, runID)
	if ownerErr != nil {
		logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(ownerErr).Msg("claim task run execution lease")
		return
	}
	if !ownerClaimed {
		// A malformed/foreign direct-run invocation may not satisfy the
		// task_id predicate used by the owner claim. Close only the durable
		// row if it is still unowned or its lease has expired; a live owner
		// remains fenced and will recover or finish it itself.
		if err := m.failTaskRunBeforeExecutor(context.Background(), runID, "执行记录与任务不匹配"); err != nil && !errors.Is(err, errTaskRunNotOwner) {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("reject unowned TaskRun before executor")
		}
		logger.Module("task").Info().Uint("task_id", taskID).Uint("task_run_id", runID).Msg("task run execution lease owned by another process")
		return
	}
	heartbeatCancel := m.startTaskRunHeartbeat(runCtx, runID, runCancel)
	defer heartbeatCancel()

	runCompleted := false
	defer func() {
		if ownerClaimed && !runCompleted {
			if err := m.recoverTaskRunOnReturn(runCtx, taskID, runID, "任务启动前异常退出"); err != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("标记启动前异常 TaskRun 失败")
			}
		}
	}()

	select {
	case m.semaphore <- struct{}{}:
	case <-runCtx.Done():
		if err := m.cancelTaskRunBeforeExecutorWithOwnership(taskID, runID, "任务已取消", ownership); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("取消排队 TaskRun 失败")
		} else {
			runCompleted = true
		}
		return
	}
	defer func() { <-m.semaphore }()

	lock := m.taskLock(taskID)
	if !acquireLockWithContext(runCtx, lock) {
		if err := m.cancelTaskRunBeforeExecutorWithOwnership(taskID, runID, "任务已取消", ownership); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("取消等待任务锁的 TaskRun 失败")
		} else {
			runCompleted = true
		}
		return
	}
	defer lock.Unlock()

	runIDPtr := &runID

	var taskEntity model.Task
	if err := m.db.Preload("Node").Preload("Node.SSHKey").Preload("Policy").First(&taskEntity, taskID).Error; err != nil {
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", "加载任务失败", "")
		return
	}

	var currentRun struct {
		TaskID         uint
		Status         string
		NodeIDSnapshot uint
	}
	if err := m.db.Model(&model.TaskRun{}).Select("task_id", "status", "node_id_snapshot").Where("id = ?", runID).Take(&currentRun).Error; err != nil {
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", "加载执行记录失败", taskEntity.Status)
		return
	}
	if currentRun.TaskID != taskID || !model.IsTaskRunNodeSnapshotAuthoritative(currentRun.NodeIDSnapshot) || currentRun.NodeIDSnapshot != taskEntity.NodeID {
		message := "执行记录节点快照不具备执行权限"
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", message+"，跳过执行", taskEntity.Status)
		if err := m.failTaskRunBeforeExecutor(context.Background(), runID, message, true); err != nil {
			logger.Module("task").Warn().Uint("task_run_id", runID).Err(err).Msg("reject malformed TaskRun before executor")
		} else {
			runCompleted = true
		}
		return
	}
	if currentRun.Status == model.TaskRunStatusCanceled || runCtx.Err() != nil {
		if err := m.cancelTaskRunBeforeExecutorWithOwnership(taskID, runID, "任务已取消", ownership); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("保留启动前取消状态失败")
		} else {
			runCompleted = true
		}
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "任务已在启动前取消，跳过执行", taskEntity.Status)
		return
	}

	// 检查关联节点是否存在（Preload 时 Node 可能为 nil，如节点已被删除）
	if taskEntity.Node.ID == 0 {
		message := "关联节点不存在"
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", message+"，跳过执行", taskEntity.Status)
		finishedAt := time.Now().UTC()
		if err := m.terminalizeTaskRun(runCtx, taskID, runID, []string{model.TaskRunStatusPending}, nil, nil,
			StatusFailed, map[string]interface{}{"finished_at": &finishedAt, "last_error": message}); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("关联节点不存在终态保存失败")
			return
		}
		runCompleted = true
		return
	}
	// 检查节点是否已归档
	if taskEntity.Node.Archived {
		message := "节点已归档"
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", message+"，跳过执行", taskEntity.Status)
		finishedAt := time.Now().UTC()
		if err := m.terminalizeTaskRun(runCtx, taskID, runID, []string{model.TaskRunStatusPending}, nil, nil,
			StatusCanceled, map[string]interface{}{"finished_at": &finishedAt, "last_error": message}); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("节点归档终态保存失败")
			return
		}
		runCompleted = true
		return
	}

	// 检查节点是否处于维护窗口
	checkTime := time.Now()
	if taskEntity.Node.MaintenanceStart != nil && taskEntity.Node.MaintenanceEnd != nil &&
		checkTime.After(*taskEntity.Node.MaintenanceStart) && checkTime.Before(*taskEntity.Node.MaintenanceEnd) {
		message := "节点处于维护窗口"
		finishedAt := time.Now().UTC()
		if err := m.terminalizeTaskRun(runCtx, taskID, runID, []string{model.TaskRunStatusPending}, nil, nil,
			StatusCanceled, map[string]interface{}{"finished_at": &finishedAt, "last_error": message}); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("节点维护窗口终态保存失败")
			return
		}
		runCompleted = true
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", message+"，跳过执行", "")
		return
	}

	currentStatus := ParseStatus(taskEntity.Status)
	if currentStatus == StatusRunning {
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "任务已在运行，忽略重复触发", taskEntity.Status)
		return
	}

	strategyLock := m.strategyLock(taskEntity.NodeID, taskEntity.PolicyID)
	if !acquireLockWithContext(runCtx, strategyLock) {
		if err := m.cancelTaskRunBeforeExecutorWithOwnership(taskID, runID, "任务已取消", ownership); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("取消等待策略锁的 TaskRun 失败")
		} else {
			runCompleted = true
		}
		return
	}
	defer strategyLock.Unlock()

	// 使用 nodeLock 保证 isNodeRestoring 检查与 updateStatus(running) 的原子性，
	// 与 TriggerRestore() 中的 hasNodeConflictForRestore+restoreNodes.Store 互斥。
	nLock, lockErr := m.lockTaskNodes(runCtx, taskEntity)
	if lockErr != nil {
		if runCtx.Err() == nil {
			m.logDispatcher.Dispatch(taskID, runIDPtr, "error", "无法确认任务来源节点", taskEntity.Status)
			return
		}
		if err := m.cancelTaskRunBeforeExecutorWithOwnership(taskID, runID, "任务已取消", ownership); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("取消等待节点锁的 TaskRun 失败")
		} else {
			runCompleted = true
		}
		return
	}

	conflicted, err := m.hasRunningConflict(taskEntity)
	if err != nil {
		nLock.Unlock()
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", "校验互斥冲突失败", taskEntity.Status)
		return
	}
	if conflicted {
		nLock.Unlock()
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "同节点有任务正在运行，忽略重复执行", taskEntity.Status)
		return
	}
	if nLock.restoring {
		nLock.Unlock()
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "同节点有恢复任务正在运行，忽略执行", taskEntity.Status)
		return
	}

	now := time.Now().UTC()
	m.sampleWriter.ResetThrottle(taskID)
	execTimeout := computeExecTimeout(taskEntity)
	execCtx, timeoutCancel := context.WithTimeout(runCtx, execTimeout)
	defer timeoutCancel()
	previousTaskOutcome := taskEntity
	if ownership != nil {
		ownership.setPreviousTaskOutcome(previousTaskOutcome)
	}
	execCtx = m.withTaskCredentialAuditContext(execCtx, taskEntity, runID, reason, map[string]any{
		"operation":            "task_run",
		"chain_run_id_present": strings.TrimSpace(chainRunID) != "",
	})
	if err := m.enterTaskExecutionForReason(execCtx, runID, taskEntity.NodeID, now, &taskEntity, reason); err != nil {
		nLock.Unlock()
		if errors.Is(err, errCronTaskBlocked) {
			runCompleted = true
			m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "定时任务在执行入口被暂停或跳过", taskEntity.Status)
			return
		}
		if errors.Is(err, errTaskPaused) {
			runCompleted = true
			m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "任务已暂停，排队执行已取消", taskEntity.Status)
			return
		}
		if errors.Is(err, ErrPolicyConcurrencyLimit) {
			if cancelErr := m.cancelTaskRunBeforeExecutorWithOwnership(taskID, runID, "策略并发上限，拒绝本次执行", ownership); cancelErr != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(cancelErr).Msg("保存策略并发拒绝状态失败")
			} else {
				runCompleted = true
				m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "策略并发上限，跳过本次执行", taskEntity.Status)
			}
			return
		}
		if execCtx.Err() != nil || errors.Is(err, context.Canceled) {
			if cancelErr := m.cancelTaskRunBeforeExecutorWithOwnership(taskID, runID, "任务已取消", ownership); cancelErr != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(cancelErr).Msg("保留执行入口取消状态失败")
			} else {
				runCompleted = true
			}
			return
		}
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", "TaskRun 执行入口拒绝", taskEntity.Status)
		if rejectErr := m.failTaskRunBeforeExecutor(context.Background(), runID, "任务执行入口拒绝", errors.Is(err, errTaskRunBackupBindingMismatch)); rejectErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(rejectErr).Msg("保存执行入口拒绝终态失败")
		} else {
			runCompleted = true
		}
		return
	}
	if execCtx.Err() != nil || runCtx.Err() != nil {
		if err := m.cancelTaskExecutionBeforeExecutor(
			runID,
			taskID,
			taskEntity.NodeID,
			&previousTaskOutcome,
			"任务已取消",
		); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("补偿未进入 executor 的 Task 执行失败")
		} else {
			runCompleted = true
		}
		nLock.Unlock()
		return
	}
	nLock.Unlock()
	noWrite := false
	diagnostic := model.TaskRunDiagnostic{Stage: "preparation", WriteStarted: &noWrite}
	if taskEntity.Policy != nil {
		diagnostic.BackupScope = taskEntity.Policy.BackupScope
		diagnostic.AppProfile = taskEntity.Policy.AppProfile
	}
	if taskEntity.ExecutorType == "rsync" {
		diagnostic.TargetType = "local"
		if strings.TrimSpace(taskEntity.Node.Host) != "" {
			diagnostic.SourceType = "ssh"
		} else {
			diagnostic.SourceType = "local"
		}
	} else {
		diagnostic.TargetType = strings.ToLower(strings.TrimSpace(taskEntity.ExecutorType))
	}
	persistDiagnostic := func(stage, reason string) {
		diagnostic.Stage, diagnostic.Reason = stage, reason
		if err := m.db.WithContext(context.WithoutCancel(runCtx)).Model(&model.TaskRun{}).
			Where("id = ? AND task_id = ? AND status = ?", runID, taskID, model.TaskRunStatusRunning).
			Update("diagnostic_json", model.EncodeTaskRunDiagnostic(diagnostic)).Error; err != nil {
			logger.Module("task").Warn().Uint("task_run_id", runID).Err(err).Msg("保存任务诊断失败")
		}
	}
	persistDiagnostic("preparation", "")
	tasksActive.Inc()
	defer tasksActive.Dec()

	m.logDispatcher.Dispatch(taskID, runIDPtr, "info", fmt.Sprintf("任务开始执行，触发来源: %s", reason), taskEntity.Status)

	if taskEntity.Policy != nil {
		if preHook, err := secure.DecryptIfNeeded(taskEntity.Policy.PreHook); err == nil {
			taskEntity.Policy.PreHook = preHook
		}
		if postHook, err := secure.DecryptIfNeeded(taskEntity.Policy.PostHook); err == nil {
			taskEntity.Policy.PostHook = postHook
		}
	}

	export, err := m.prepareProfileExport(execCtx, &taskEntity)
	if err != nil {
		persistDiagnostic("preparation", "preparation_failed")
		errorMsg := sanitizeTaskLastError(fmt.Sprintf("准备应用感知备份失败: %v", err))
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", errorMsg, taskEntity.Status)
		failedAt := time.Now().UTC()
		if terminalErr := m.failTaskExecutionBeforeExecutor(runCtx, taskID, runID,
			map[string]interface{}{"next_run_at": cronutil.Next(taskEntity.CronSpec), "last_error": errorMsg, "verify_status": "none"},
			map[string]interface{}{"finished_at": &failedAt, "last_error": errorMsg, "diagnostic_json": model.EncodeTaskRunDiagnostic(diagnostic)}); terminalErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("app-profile hook render terminal persistence failed")
			return
		}
		taskEntity.Status = string(StatusFailed)
		taskEntity.LastError = errorMsg
		runCompleted = true
		return
	}

	// Generation admission reloads the persisted policy. Never resurrect an
	// obsolete generated cleanup command after classifying this run's hooks.
	postHook := ""
	if taskEntity.Policy != nil {
		postHook = taskEntity.Policy.PostHook
		if export != nil {
			m.logDispatcher.dispatchExportEvent(taskID, runIDPtr, "本次备份将纳入并核验数据库导出物 "+export.Filename, taskEntity.Status)
		} else if taskEntity.Policy.AppProfile != "" {
			m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "自定义前置钩子覆盖内置导出，文件备份成功不证明数据库已入备", taskEntity.Status)
		}
	}

	// Pre-hook 执行
	if taskEntity.Policy != nil && taskEntity.Policy.PreHook != "" {
		if execCtx.Err() != nil || runCtx.Err() != nil {
			if err := m.cancelTaskExecutionBeforeExecutor(
				runID,
				taskID,
				taskEntity.NodeID,
				&previousTaskOutcome,
				"任务已取消",
			); err != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("补偿 pre-hook 前取消失败")
			} else {
				runCompleted = true
			}
			return
		}
		hookTimeout := time.Duration(taskEntity.Policy.HookTimeoutSeconds) * time.Second
		if hookTimeout <= 0 {
			hookTimeout = 5 * time.Minute
		}
		hookCtx, hookCancel := context.WithTimeout(execCtx, hookTimeout)
		m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "执行 pre-hook", taskEntity.Status)
		hookErr := m.hookRunFunc(hookCtx, taskEntity, taskEntity.Policy.PreHook)
		hookCancel()
		if hookErr != nil {
			persistDiagnostic("preparation", "preparation_failed")
			errorMsg := sanitizeTaskLastError(fmt.Sprintf("pre-hook 执行失败: %v", hookErr))
			m.logDispatcher.Dispatch(taskID, runIDPtr, "error", errorMsg, taskEntity.Status)
			failedAt := time.Now().UTC()
			if terminalErr := m.failTaskExecutionBeforeExecutor(runCtx, taskID, runID,
				map[string]interface{}{"next_run_at": cronutil.Next(taskEntity.CronSpec), "last_error": errorMsg, "verify_status": "none"},
				map[string]interface{}{"finished_at": &failedAt, "last_error": errorMsg}); terminalErr != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("pre-hook terminal persistence failed")
				return
			}
			taskEntity.Status = string(StatusFailed)
			taskEntity.LastError = errorMsg
			runCompleted = true
			return
		}
		m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "pre-hook 执行成功", taskEntity.Status)
	}

	if execCtx.Err() != nil || runCtx.Err() != nil {
		if err := m.cancelTaskExecutionBeforeExecutor(
			runID,
			taskID,
			taskEntity.NodeID,
			&previousTaskOutcome,
			"任务已取消",
		); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("补偿 executor 前取消失败")
		} else {
			runCompleted = true
		}
		return
	}
	if err := m.validateReservedRuntimeTaskPaths(execCtx, taskEntity); err != nil {
		persistDiagnostic("preparation", "preparation_failed")
		message := err.Error()
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", message, taskEntity.Status)
		failedAt := time.Now().UTC()
		if terminalErr := m.failTaskExecutionBeforeExecutor(runCtx, taskID, runID,
			map[string]interface{}{"next_run_at": cronutil.Next(taskEntity.CronSpec), "last_error": message, "verify_status": "none"},
			map[string]interface{}{"finished_at": &failedAt, "last_error": message}); terminalErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("reserved runtime path rejection persistence failed")
			return
		}
		runCompleted = true
		return
	}
	runStartedAt := now
	m.sampleWriter.BeginRun(taskID, runStartedAt)
	defer m.sampleWriter.RetireRun(taskID, runStartedAt)
	reportProgress := func(sample executor.ProgressSample) {
		m.sampleWriter.Write(taskID, taskEntity.NodeID, runStartedAt, sample)
		if sample.Percent > 0 {
			m.sampleWriter.WriteProgress(execCtx, taskID, runID, sample.Percent)
		}
	}
	var captureManifest string
	var backupCapture *executor.RsyncBackupCapture
	var captureLayout string
	var captureRoot string
	m.populateRsyncBinary(&taskEntity)
	mutableWriterAttempted := isLegacyMutableTask(taskEntity)
	captureAttempted := isLegacyMutableRsyncTask(taskEntity)
	captureError := ""
	if captureAttempted {
		persistDiagnostic("capture", "")
		m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "开始生成 Rsync 备份捕获副本", taskEntity.Status)
		backupCapture, err = executor.PrepareRsyncBackupCaptureWithExport(execCtx, taskEntity, func(level, message string) {
			m.logDispatcher.Dispatch(taskID, runIDPtr, level, message, taskEntity.Status)
		}, reportProgress, export)
		if backupCapture != nil {
			defer func() {
				if cleanupErr := backupCapture.Close(); cleanupErr != nil {
					m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", sanitizeTaskLastError("Rsync 捕获副本清理失败: "+cleanupErr.Error()), taskEntity.Status)
				}
			}()
			captureManifest = backupCapture.Manifest()
		}
		if err != nil {
			captureError = sanitizeTaskLastError("Rsync 捕获证据生成失败: " + err.Error())
			captureManifest = ""
		} else {
			captureEvidence, decodeErr := model.DecodeRsyncCaptureManifest(captureManifest)
			if decodeErr != nil {
				captureError = "Rsync 捕获证据无效"
				captureManifest = ""
			} else {
				captureLayout = captureEvidence.Layout
				captureRoot, decodeErr = model.EncodeRsyncCaptureRootSidecar(captureEvidence.Root)
				if decodeErr != nil {
					captureError = "Rsync 捕获根证据无效"
					captureManifest = ""
				}
			}
		}
		if execCtx.Err() != nil || runCtx.Err() != nil {
			interruptReason := "canceled"
			if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
				interruptReason = "timeout"
			}
			persistDiagnostic("capture", interruptReason)
			captureContextErr := execCtx.Err()
			if captureContextErr == nil {
				captureContextErr = runCtx.Err()
			}
			message := "Rsync 捕获证据期间任务中止: " + captureContextErr.Error()
			if captureError != "" {
				message += "; " + captureError
			}
			message = sanitizeTaskLastError(message)
			// Explicit user cancellation may already own the terminal row. Keep
			// the capture diagnostic in the run log even in that case.
			m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", message, "")
			if cancelErr := m.stopTaskExecutionBeforeExecutor(execCtx,
				runID,
				taskID,
				taskEntity.NodeID,
				&previousTaskOutcome,
				message,
			); cancelErr != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(cancelErr).Msg("捕获证据后取消失败")
			} else {
				runCompleted = true
			}
			return
		}
	}
	if export != nil && captureAttempted && captureError != "" {
		persistDiagnostic("capture", "capture_failed")
		message := "数据库导出物未能纳入备份，已停止传输。" + captureError
		// These are allowlisted user messages. Never expose SSH diagnostics,
		// server replies or capture paths alongside them.
		for _, diagnostic := range []error{executor.ErrRedisDenied, executor.ErrRedisSaveFailed, executor.ErrRedisExport} {
			if errors.Is(err, diagnostic) {
				message = diagnostic.Error()
				break
			}
		}
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", message, taskEntity.Status)
		failedAt := time.Now().UTC()
		if terminalErr := m.failTaskExecutionBeforeExecutor(runCtx, taskID, runID,
			map[string]interface{}{"next_run_at": cronutil.Next(taskEntity.CronSpec), "last_error": message, "verify_status": "none"},
			map[string]interface{}{"finished_at": &failedAt, "last_error": message, "diagnostic_json": model.EncodeTaskRunDiagnostic(diagnostic)}); terminalErr != nil {
			logger.Module("task").Warn().Uint("task_run_id", runID).Err(terminalErr).Msg("profile capture failure persistence failed")
			return
		}
		runCompleted = true
		return
	}
	if mutableWriterAttempted && !captureAttempted && (execCtx.Err() != nil || runCtx.Err() != nil) {
		if cancelErr := m.cancelTaskExecutionBeforeExecutor(
			runID,
			taskID,
			taskEntity.NodeID,
			&previousTaskOutcome,
			"任务已取消",
		); cancelErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(cancelErr).Msg("Rclone 写入前取消失败")
		} else {
			runCompleted = true
		}
		return
	}
	armMutableGeneration := func() error {
		if err := execCtx.Err(); err != nil {
			return &executor.NoProcessStartError{Err: err}
		}
		if !mutableWriterAttempted {
			persistDiagnostic("transfer", "")
			return nil
		}
		generationState := model.TaskRunGenerationStateDirty
		if isLegacyMutableRcloneTask(taskEntity) {
			// Rclone has no source-side capture. "writing" is the durable
			// pre-provider hold: a crash or unknown remote outcome must keep
			// subsequent cron/manual writes out until an operator reconciles
			// the mutable remote.
			generationState = model.TaskRunGenerationStateWriting
		}
		if err := m.armLegacyMutableGeneration(execCtx, &taskEntity, taskID, runID, generationState); err != nil {
			return err
		}
		if m.afterLegacyRsyncGenerationArm != nil {
			m.afterLegacyRsyncGenerationArm()
		}
		persistDiagnostic("transfer", "")
		return nil
	}
	if ownership != nil && !ownership.beginProvider() {
		if err := m.cancelTaskExecutionBeforeExecutor(
			runID,
			taskID,
			taskEntity.NodeID,
			&previousTaskOutcome,
			"任务已取消",
		); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("取消 provider 入口失败")
			return
		}
		runCompleted = true
		return
	}
	if captureAttempted && captureError != "" && backupCapture == nil && execCtx.Err() == nil && runCtx.Err() == nil {
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "备份捕获证据不可用，将重新读取源进行普通传输: "+captureError, taskEntity.Status)
	}
	diagnostic.WriteStarted = nil // A crash or uncertain provider result cannot prove whether a write began.
	persistDiagnostic("admission", "")
	// Only a verified capture for this invocation can authorize creating a
	// directory. The configured source string cannot distinguish a file.
	taskEntity.RsyncCaptureLayout = ""
	if backupCapture != nil && captureManifest != "" && captureError == "" {
		taskEntity.RsyncCaptureLayout = captureLayout
	}
	providerResult := m.executeProviderWithCapture(execCtx, taskEntity, runID, reason, chainRunID, armMutableGeneration, func(level, message string) {
		m.logDispatcher.Dispatch(taskID, runIDPtr, level, message, string(StatusRunning))
	}, reportProgress, backupCapture, export)
	exitCode, err := providerResult.ExitCode, providerResult.Err
	suppressRetry := providerResult.SuppressRetry
	missingIsolatedGrant := errors.Is(err, backupasset.ErrIsolatedRsyncGrantMissing)
	if missingIsolatedGrant {
		suppressRetry = true
	}
	if providerResult.ExecutorNotInvoked || isNoProcessStartGenerationError(err) {
		diagnostic.WriteStarted = &noWrite
	}
	var legacyBlocked *backupasset.LegacyFallbackBlockedError
	if errors.As(err, &legacyBlocked) {
		diagnostic.ProtectionReason = legacyBlocked.Reason
		persistDiagnostic("admission", "legacy_fallback_blocked")
	} else if err != nil || exitCode != 0 {
		stage, why := "transfer", "transfer_failed"
		if providerResult.PreparationFailed {
			stage, why = "preparation", "preparation_failed"
		} else if providerResult.ExecutorNotInvoked {
			stage, why = "admission", "admission_failed"
		} else if providerResult.Managed && providerResult.SuppressRetry && providerResult.WarningCode != "" {
			why = "publication_unconfirmed"
			if exitCode == 0 {
				stage = "verification"
			}
		}
		persistDiagnostic(stage, why)
	} else {
		persistDiagnostic("verification", "")
	}
	// A database export is mandatory even with sampling disabled. Verify it
	// before post-hooks, catalog notifications or a verified generation.
	if export != nil && err == nil && exitCode == 0 {
		if providerResult.WarningCode != "" || providerResult.Managed == captureAttempted {
			err = errors.New("未能确认数据库导出物已发布")
			suppressRetry = true
			persistDiagnostic("verification", "publication_unconfirmed")
		} else if captureAttempted {
			if verifyErr := executor.VerifyRsyncCaptureManifestTarget(execCtx, taskEntity, captureManifest); verifyErr != nil {
				err = fmt.Errorf("数据库备份目标校验失败: %w", verifyErr)
				persistDiagnostic("verification", "verification_failed")
			}
		}
	}
	if export != nil && err == nil && exitCode == 0 {
		verified := true
		diagnostic.Verified = &verified
		persistDiagnostic("verification", "")
		m.logDispatcher.dispatchExportEvent(taskID, runIDPtr, "已核验本次数据库导出物入备："+export.Filename, taskEntity.Status)
	}
	var remoteUnknownErr *executor.RemoteExecutionUnknownError
	remoteExecutionUnknown := errors.As(err, &remoteUnknownErr)
	if export != nil && remoteExecutionUnknown {
		suppressRetry = true
	}
	// ExecutorNotInvoked and NoProcessStartError are explicit pre-start
	// evidence. They are the only outcomes allowed to clear the pre-provider
	// generation hold, even when another result flag suppresses retries.
	noProcessStart := providerResult.ExecutorNotInvoked || isNoProcessStartGenerationError(err)

	if mutableWriterAttempted && noProcessStart {
		if clearErr := m.clearLegacyMutableGenerationAfterNoStart(taskID, runID, isLegacyMutableRcloneTask(taskEntity)); clearErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(clearErr).Msg("mutable writer no-start generation latch clear failed")
		}
	}
	// An unconfirmed composed capture may still have been interrupted by the
	// task's own cancellation or deadline. Keep that terminal status while
	// suppressing retries for the uncertain remote cleanup.
	composedUnknown := taskEntity.ExecutorType == "composed" && remoteExecutionUnknown
	interruptionAllowed := !suppressRetry || missingIsolatedGrant || ((composedUnknown || export != nil) &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || context.Cause(execCtx) != nil))
	wasTimeout := interruptionAllowed && (errors.Is(err, context.DeadlineExceeded) || errors.Is(execCtx.Err(), context.DeadlineExceeded))
	if wasTimeout {
		if diagnostic.Reason != "publication_unconfirmed" {
			persistDiagnostic(diagnostic.Stage, "timeout")
		}
		errorMsg := fmt.Sprintf("任务执行超时（>%s），已强制中止", execTimeout)
		if composedUnknown {
			errorMsg = composedCleanupMessage(fmt.Sprintf("任务执行超时（>%s）", execTimeout), err)
		}
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", errorMsg, taskEntity.Status)
		failedAt := time.Now().UTC()
		failedStatus := StatusFailed
		if terminalErr := m.terminalizeTaskRun(runCtx, taskID, runID, []string{model.TaskRunStatusRunning}, &failedStatus,
			map[string]interface{}{"next_run_at": cronutil.Next(taskEntity.CronSpec), "last_error": errorMsg, "verify_status": "none"},
			StatusFailed, map[string]interface{}{"finished_at": &failedAt, "last_error": errorMsg, "diagnostic_json": model.EncodeTaskRunDiagnostic(diagnostic)}); terminalErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("timeout terminal persistence failed")
			return
		}
		taskEntity.Status = string(StatusFailed)
		taskEntity.LastError = errorMsg
		runCompleted = true
		return
	}

	wasCanceled := interruptionAllowed && (errors.Is(err, context.Canceled) || errors.Is(execCtx.Err(), context.Canceled) || m.isCanceled(taskID))
	if wasCanceled {
		if diagnostic.Reason != "publication_unconfirmed" {
			persistDiagnostic(diagnostic.Stage, "canceled")
		}
		message := "任务已取消"
		logMessage := "任务执行已取消，进程已中断"
		if composedUnknown {
			message = composedCleanupMessage(message, err)
			logMessage = message
		}
		canceledStatus := StatusCanceled
		finishedAt := time.Now().UTC()
		if terminalErr := m.terminalizeTaskRun(runCtx, taskID, runID, []string{model.TaskRunStatusRunning}, &canceledStatus,
			map[string]interface{}{"next_run_at": cronutil.Next(taskEntity.CronSpec), "last_error": message},
			StatusCanceled, map[string]interface{}{"finished_at": &finishedAt, "last_error": message, "diagnostic_json": model.EncodeTaskRunDiagnostic(diagnostic)}); terminalErr != nil {
			m.logDispatcher.Dispatch(taskID, runIDPtr, "error", "保存取消状态失败", taskEntity.Status)
			return
		}
		taskEntity.Status = string(StatusCanceled)
		taskEntity.LastError = message
		runCompleted = true
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", logMessage, taskEntity.Status)
		return
	}
	if err == nil && exitCode == 0 {
		// Post-hook 执行
		if taskEntity.Policy != nil && postHook != "" {
			hookTimeout := time.Duration(taskEntity.Policy.HookTimeoutSeconds) * time.Second
			if hookTimeout <= 0 {
				hookTimeout = 5 * time.Minute
			}
			hookCtx, hookCancel := context.WithTimeout(execCtx, hookTimeout)
			m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "执行 post-hook", taskEntity.Status)
			hookErr := m.hookRunFunc(hookCtx, taskEntity, postHook)
			hookCancel()
			if hookErr != nil {
				m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", sanitizeTaskLastError("post-hook 失败（不影响备份结果）: "+hookErr.Error()), taskEntity.Status)
			} else {
				m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "post-hook 执行成功", taskEntity.Status)
			}
		}
		if !providerResult.Managed && taskEntity.ExecutorType == "rsync" && m.backupSourceCompletionObserver != nil {
			if observeErr := m.backupSourceCompletionObserver.ObserveBackupSourceCompletion(execCtx, taskID); observeErr != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(observeErr).Msg("观察 Rsync 备份源完成状态失败")
			}
		}
		if execCtx.Err() != nil || runCtx.Err() != nil {
			status := StatusSuccess
			if _, terminalErr := m.terminalizeSuccessfulTaskRun(execCtx, ownership, taskEntity, taskID, runID, &status, nil, StatusSuccess, nil); terminalErr != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("source completion cancellation terminal persistence failed")
				return
			}
			runCompleted = true
			return
		}

		if captureAttempted && captureError != "" {
			persistDiagnostic("capture", "warning")
			warningStatus := StatusWarning
			finishedAt := time.Now().UTC()
			duration := finishedAt.Sub(now).Milliseconds()
			terminalCtx := terminalContextAfterWork(execCtx, runCtx)
			avgThroughput := m.computeRunAverageThroughput(runCtx, taskID, runStartedAt, finishedAt)
			settled, terminalErr := m.terminalizeSuccessfulTaskRun(terminalCtx, ownership, taskEntity, taskID, runID, &warningStatus,
				map[string]interface{}{
					"retry_count": 0, "next_run_at": cronutil.Next(taskEntity.CronSpec),
					"last_error": captureError, "verify_status": "warning",
				},
				StatusWarning, map[string]interface{}{
					"finished_at": &finishedAt, "duration_ms": duration,
					"verify_status": "warning", "throughput_mbps": avgThroughput,
					"last_error": captureError, "progress": 100,
				})
			if terminalErr != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("Rsync capture warning persistence failed")
				return
			}
			if !settled {
				runCompleted = true
				return
			}
			taskEntity.Status = string(StatusWarning)
			taskEntity.LastError = captureError
			runCompleted = true
			m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "备份捕获证据不可用，结果标记为 warning: "+captureError, taskEntity.Status)
			return
		}

		verifyStatus := "none"
		if export != nil {
			verifyStatus = "passed"
		} else if captureManifest != "" {
			if verifyErr := executor.VerifyRsyncCaptureManifestTarget(execCtx, taskEntity, captureManifest); verifyErr != nil {
				persistDiagnostic("verification", "verification_failed")
				verifyMessage := sanitizeTaskLastError("Rsync 捕获目标校验失败: " + verifyErr.Error())
				warningStatus := StatusWarning
				finishedAt := time.Now().UTC()
				duration := finishedAt.Sub(now).Milliseconds()
				terminalCtx := terminalContextAfterWork(execCtx, runCtx)
				avgThroughput := m.computeRunAverageThroughput(runCtx, taskID, runStartedAt, finishedAt)
				settled, terminalErr := m.terminalizeSuccessfulTaskRun(terminalCtx, ownership, taskEntity, taskID, runID, &warningStatus,
					map[string]interface{}{
						"retry_count": 0, "next_run_at": cronutil.Next(taskEntity.CronSpec),
						"last_error": verifyMessage, "verify_status": "warning",
					},
					StatusWarning, map[string]interface{}{
						"finished_at": &finishedAt, "duration_ms": duration,
						"verify_status": "warning", "throughput_mbps": avgThroughput,
						"last_error": verifyMessage, "progress": 100,
					})
				if terminalErr != nil {
					logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("Rsync capture target verification persistence failed")
					return
				}
				if !settled {
					runCompleted = true
					return
				}
				taskEntity.Status = string(StatusWarning)
				taskEntity.LastError = verifyMessage
				runCompleted = true
				m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "备份捕获证据校验未通过: "+verifyMessage, taskEntity.Status)
				return
			}
			verifyStatus = "passed"
		} else if shouldRunLegacyVerification(providerResult, taskEntity.Policy) {
			m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "开始备份完整性校验", taskEntity.Status)
			result := verifier.VerifyWithLineageGuard(execCtx, taskEntity, taskEntity.Policy.VerifySampleRate, m.db, func(level, msg string) {
				m.logDispatcher.Dispatch(taskID, runIDPtr, level, msg, string(StatusRunning))
			}, false, m.lineageGuard)
			if result.LegacyBlocked {
				m.recordLegacyResticBlock(execCtx, taskID, runIDPtr, publication.OperationLegacyIntegrity)
			}

			// 校验期间可能被取消
			if execCtx.Err() != nil {
				status := StatusSuccess
				if _, terminalErr := m.terminalizeSuccessfulTaskRun(execCtx, ownership, taskEntity, taskID, runID, &status, nil, StatusSuccess, nil); terminalErr != nil {
					logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("verify cancellation terminal persistence failed")
					return
				}
				runCompleted = true
				return
			}

			verifyStatus = result.Status

			if result.Status == "warning" || result.Status == "failed" {
				persistDiagnostic("verification", "warning")
				verifyMessage := sanitizeTaskLastError(result.Message)
				warningStatus := StatusWarning
				finishedAt := time.Now().UTC()
				duration := finishedAt.Sub(now).Milliseconds()
				terminalCtx := terminalContextAfterWork(execCtx, runCtx)
				avgThroughput := m.computeRunAverageThroughput(runCtx, taskID, runStartedAt, finishedAt)
				warningRunUpdates := map[string]interface{}{
					"finished_at": &finishedAt, "duration_ms": duration,
					"verify_status": result.Status, "throughput_mbps": avgThroughput,
					"last_error": verifyMessage, "progress": 100,
				}
				if isLegacyMutableRcloneTask(taskEntity) {
					// The remote command completed, but verification did not:
					// preserve a known-dirty hold rather than claiming success.
					warningRunUpdates["backup_generation_state"] = model.TaskRunGenerationStateDirty
				}
				settled, terminalErr := m.terminalizeSuccessfulTaskRun(terminalCtx, ownership, taskEntity, taskID, runID, &warningStatus,
					map[string]interface{}{
						"retry_count": 0, "next_run_at": cronutil.Next(taskEntity.CronSpec),
						"last_error": verifyMessage, "verify_status": result.Status,
					},
					StatusWarning, warningRunUpdates)
				if terminalErr != nil {
					logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("verify warning terminal persistence failed")
					return
				}
				if !settled {
					runCompleted = true
					return
				}
				taskEntity.Status = string(StatusWarning)
				taskEntity.LastError = verifyMessage
				runCompleted = true
				m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "备份校验未通过: "+verifyMessage, taskEntity.Status)
				return
			}
		}

		// 计算本次执行的平均吞吐量 before the short terminal transaction.
		finishedAt := time.Now().UTC()
		duration := finishedAt.Sub(now).Milliseconds()
		terminalCtx := terminalContextAfterWork(execCtx, runCtx)
		avgThroughput := m.computeRunAverageThroughput(runCtx, taskID, runStartedAt, finishedAt)

		diagnostic.Stage, diagnostic.Reason = "completed", "success"
		if captureAttempted && backupCapture != nil && verifyStatus == "passed" {
			started := true
			diagnostic.WriteStarted = &started
		}
		if verifyStatus == "passed" {
			verified := true
			diagnostic.Verified = &verified
		}
		successStatus := StatusSuccess
		successRunUpdates := map[string]interface{}{
			"diagnostic_json": model.EncodeTaskRunDiagnostic(diagnostic),
			"finished_at":     &finishedAt, "duration_ms": duration,
			"verify_status": verifyStatus, "throughput_mbps": avgThroughput,
			"last_error": "", "progress": 100,
		}
		if captureManifest != "" {
			successRunUpdates["backup_capture_layout"] = captureLayout
			successRunUpdates["backup_capture_root"] = captureRoot
			successRunUpdates["backup_capture_manifest"] = captureManifest
			successRunUpdates["backup_generation_state"] = model.TaskRunGenerationStateVerified
		}
		if mutableWriterAttempted && !captureAttempted {
			successRunUpdates["backup_generation_state"] = model.TaskRunGenerationStateVerified
		}
		settled, terminalErr := m.terminalizeSuccessfulTaskRun(terminalCtx, ownership, taskEntity, taskID, runID, &successStatus,
			map[string]interface{}{
				"retry_count": 0, "next_run_at": cronutil.Next(taskEntity.CronSpec),
				"last_error": "", "verify_status": verifyStatus,
			},
			StatusSuccess, successRunUpdates, taskRunTerminalOptions{RecordLegacyFact: !providerResult.Managed})
		if terminalErr != nil {
			m.logDispatcher.Dispatch(taskID, runIDPtr, "error", "保存成功状态失败", taskEntity.Status)
			return
		}
		if !settled {
			runCompleted = true
			return
		}
		taskEntity.Status = string(StatusSuccess)
		taskEntity.LastError = ""
		runCompleted = true
		m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "任务执行成功", taskEntity.Status)

		// 快照差异异常检测（异步，best-effort）
		if !providerResult.Managed && m.anomalySink != nil && taskEntity.ExecutorType == "restic" && taskEntity.PolicyID != nil {
			sink := m.anomalySink
			taskCopy := taskEntity
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				findings, err := anomaly.AnalyzeSnapshotDiff(ctx, m.db, taskCopy, runID)
				if err != nil {
					logger.Module("task").Warn().
						Err(err).
						Uint("task_id", taskID).
						Msg("快照差异异常检测失败")
					return
				}
				for _, f := range findings {
					if raiseErr := sink.Raise(ctx, f); raiseErr != nil {
						logger.Module("task").Warn().
							Err(raiseErr).
							Str("detector", f.Detector).
							Str("metric", f.Metric).
							Uint("task_id", taskID).
							Msg("提升异常告警失败")
					}
				}
			}()
		}
		return
	}

	var errorMsg string
	if composedUnknown && errors.Is(err, executor.ErrWriterRestorationUnknown) {
		errorMsg = composedCleanupMessage("任务执行失败", err)
	} else if err != nil {
		errorMsg = sanitizeTaskLastError(err.Error())
	} else {
		errorMsg = fmt.Sprintf("任务执行失败，退出码=%d", exitCode)
	}

	var nextStatus TaskStatus
	var retryCount int
	var nextRun time.Time
	var shouldRetry bool

	if suppressRetry {
		// No retry will be dispatched for this failure. Preserve the budget
		// for the next eligible run instead of consuming a phantom attempt.
		retryCount = taskEntity.RetryCount
	} else if taskEntity.Policy != nil && taskEntity.Policy.MaxRetries >= 0 {
		nextStatus, retryCount, nextRun, shouldRetry = m.stateMachine.NextAfterFailureConfigurable(
			StatusRunning, taskEntity.RetryCount, time.Now(),
			taskEntity.Policy.MaxRetries, taskEntity.Policy.RetryBaseSeconds,
		)
	} else {
		nextStatus, retryCount, nextRun, shouldRetry = m.stateMachine.NextAfterFailure(StatusRunning, taskEntity.RetryCount, time.Now())
	}

	// 当前 TaskRun 始终标记为 failed（即使 Task 进入 retrying）。 The
	// aggregate and run are committed together so a persistence fault cannot
	// expose a half-updated terminal pair.
	failedAt := time.Now().UTC()
	failDuration := failedAt.Sub(now).Milliseconds()
	finalStatus := nextStatus
	if !shouldRetry {
		finalStatus = StatusFailed
	}
	runUpdates := map[string]interface{}{
		"finished_at": &failedAt, "duration_ms": failDuration, "last_error": errorMsg,
		"diagnostic_json": model.EncodeTaskRunDiagnostic(diagnostic),
	}
	if isLegacyMutableRcloneTask(taskEntity) && !noProcessStart {
		if remoteExecutionUnknown {
			runUpdates["backup_generation_state"] = model.TaskRunGenerationStateUnknown
		} else {
			// A known terminal failure proves only that this attempt failed;
			// it does not prove the previous verified remote generation.
			runUpdates["backup_generation_state"] = model.TaskRunGenerationStateDirty
		}
	}
	batchOutcome := batchCommandOutcomeForFailedRun(taskEntity, exitCode, err, execCtx, runCtx)
	if terminalErr := m.terminalizeTaskRun(runCtx, taskID, runID, []string{model.TaskRunStatusRunning}, &finalStatus,
		map[string]interface{}{
			"retry_count": retryCount,
			"next_run_at": func() *time.Time {
				if shouldRetry {
					return &nextRun
				}
				return cronutil.Next(taskEntity.CronSpec)
			}(),
			"last_error":    errorMsg,
			"verify_status": "none",
		},
		StatusFailed, runUpdates, taskRunTerminalOptions{CommandOutcome: batchOutcome}); terminalErr != nil {
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", "保存任务失败终态失败", taskEntity.Status)
		return
	}
	taskEntity.Status = string(finalStatus)
	taskEntity.RetryCount = retryCount
	taskEntity.LastError = errorMsg
	runCompleted = true

	if shouldRetry {
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", fmt.Sprintf("任务失败，计划重试 #%d，计划时间: %s", retryCount, nextRun.Local().Format(config.DisplayTimeFormatTZ)), taskEntity.Status)
		return
	}

	m.logDispatcher.Dispatch(taskID, runIDPtr, "error", fmt.Sprintf("任务最终失败: %s", errorMsg), taskEntity.Status)
}

// terminalContextAfterWork keeps execution failures observed at the final
// provider or verification boundary, while allowing metrics and persistence
// to finish after the execution deadline. Ownership arbitrates cancellation.
func terminalContextAfterWork(execCtx, parent context.Context) context.Context {
	if execCtx.Err() != nil {
		return execCtx
	}
	return context.WithoutCancel(parent)
}

// terminalizeSuccessfulTaskRun arbitrates cancellation before publishing any
// success/warning effects. A terminal claim rejects a later user cancellation.
func (m *Manager) terminalizeSuccessfulTaskRun(
	ctx context.Context, ownership *pendingRunOwnership, taskEntity model.Task,
	taskID, runID uint, status *TaskStatus, taskUpdates map[string]interface{},
	runStatus TaskStatus, runUpdates map[string]interface{}, options ...taskRunTerminalOptions,
) (bool, error) {
	claimed := false
	if ownership != nil {
		ownership.mu.Lock()
		if !ownership.canceled && ownership.cancellation == pendingRunCancellationNone && ctx.Err() == nil {
			ownership.terminalClaimed = true
			claimed = true
		}
		ownership.mu.Unlock()
	} else {
		claimed = ctx.Err() == nil
	}
	if claimed {
		err := m.terminalizeTaskRun(context.WithoutCancel(ctx), taskID, runID, []string{model.TaskRunStatusRunning}, status, taskUpdates, runStatus, runUpdates, options...)
		if err == nil {
			if runStatus == StatusSuccess && m.settingsSvc != nil {
				m.settingsSvc.NotifyBackupAssetChange()
			}
			return true, nil
		}
		if ownership != nil {
			ownership.mu.Lock()
			ownership.terminalClaimed = false
			ownership.mu.Unlock()
		}
		if ctx.Err() == nil {
			return false, err
		}
	}
	statusAfterCancel := StatusCanceled
	message := "任务已取消"
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && (ownership == nil || ownership.cancellationKind() != pendingRunCancellationUser) {
		statusAfterCancel = StatusFailed
		message = "任务执行超时"
	}
	finishedAt := time.Now().UTC()
	taskUpdates = map[string]interface{}{"next_run_at": cronutil.Next(taskEntity.CronSpec), "last_error": message}
	if statusAfterCancel == StatusFailed {
		taskUpdates["verify_status"] = "none"
	}
	err := m.terminalizeTaskRun(context.Background(), taskID, runID, []string{model.TaskRunStatusRunning}, &statusAfterCancel,
		taskUpdates, statusAfterCancel, map[string]interface{}{"finished_at": &finishedAt, "last_error": message})
	return false, err
}

// terminalizeSuccessfulRestoreTaskRun preserves the restore's run-only write
// while serializing terminal publication with an accepted user cancellation.
func (m *Manager) terminalizeSuccessfulRestoreTaskRun(ctx context.Context, ownership *pendingRunOwnership, taskID, runID uint, status TaskStatus, updates map[string]interface{}) (bool, error) {
	claimed := false
	if ownership != nil {
		ownership.mu.Lock()
		if !ownership.canceled && ownership.cancellation == pendingRunCancellationNone && ctx.Err() == nil {
			ownership.terminalClaimed = true
			claimed = true
		}
		ownership.mu.Unlock()
	} else {
		claimed = ctx.Err() == nil
	}
	if claimed {
		err := m.terminalizeTaskRun(context.WithoutCancel(ctx), taskID, runID, []string{model.TaskRunStatusRunning}, nil, nil, status, updates)
		if err == nil {
			return true, nil
		}
		if ownership != nil {
			ownership.mu.Lock()
			ownership.terminalClaimed = false
			ownership.mu.Unlock()
		}
		return false, err
	}
	finishedAt := time.Now().UTC()
	err := m.terminalizeRestoreTaskRun(context.Background(), taskID, runID, []string{model.TaskRunStatusRunning}, StatusCanceled,
		map[string]interface{}{"finished_at": &finishedAt, "last_error": "恢复任务已取消"})
	return false, err
}

func (m *Manager) computeRunAverageThroughput(ctx context.Context, taskID uint, runStartedAt, finishedAt time.Time) float64 {
	if m == nil || m.db == nil {
		return 0
	}
	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	metricCtx, cancel := context.WithTimeout(context.WithoutCancel(baseCtx), 5*time.Second)
	defer cancel()
	if m.sampleWriter != nil {
		if err := m.sampleWriter.FlushRun(metricCtx, taskID, runStartedAt); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Err(err).Msg("刷新任务吞吐采样队列失败")
			return 0
		}
	}
	var avgThroughput float64
	if err := m.db.WithContext(metricCtx).Model(&model.TaskTrafficSample{}).
		Where("task_id = ? AND sampled_at BETWEEN ? AND ?", taskID, runStartedAt, finishedAt).
		Select("COALESCE(AVG(throughput_mbps), 0)").Scan(&avgThroughput).Error; err != nil {
		logger.Module("task").Warn().Uint("task_id", taskID).Err(err).Msg("查询任务平均吞吐失败")
		return 0
	}
	return avgThroughput
}

// runRestoreTask 执行恢复任务。与 runTask 不同，恢复不影响原始 Task 的状态，
// 仅更新 TaskRun 记录。使用内存中交换了 source/target 的任务副本。
func (m *Manager) runRestoreTask(taskID uint, runID uint, restoreTask model.Task) {
	execCtx, cancel := context.WithTimeout(context.Background(), computeExecTimeout(restoreTask))
	execCtx = m.withTaskCredentialAuditContext(execCtx, restoreTask, runID, "restore", map[string]any{
		"operation": "restore_task",
	})
	m.chainRunner.Store(taskID, cancel)
	m.runRestoreTaskWithContext(taskID, runID, restoreTask, execCtx, nil, cancel)
}

func (m *Manager) runRestoreTaskWithContext(
	taskID uint,
	runID uint,
	restoreTask model.Task,
	execCtx context.Context,
	ownership *pendingRunOwnership,
	cancel context.CancelFunc,
) {
	if ownership != nil {
		defer m.pendingRuns.CompareAndDelete(taskID, ownership)
	}
	defer m.locks.Delete(taskID) // 清理任务锁，防止 sync.Map 无限增长
	defer m.restoreNodes.Delete(restoreTask.NodeID)
	ownerClaimed, ownerErr := m.claimTaskRunOwner(context.Background(), taskID, runID)
	if ownerErr != nil {
		logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(ownerErr).Msg("claim restore task run execution lease")
		return
	}
	if !ownerClaimed {
		if execCtx.Err() != nil {
			if ownership != nil {
				ownership.waitCancellationPersistence()
			}
			if err := m.cancelRestoreTaskRunBeforeExecutor(context.Background(), taskID, runID, "恢复任务已取消"); err != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("保留恢复启动前取消状态失败")
			}
		}
		logger.Module("task").Info().Uint("task_id", taskID).Uint("task_run_id", runID).Msg("restore task run execution lease owned by another process")
		return
	}
	heartbeatCancel := m.startTaskRunHeartbeat(execCtx, runID, cancel)
	defer heartbeatCancel()

	if isLegacyGuardedProvider(restoreTask.ExecutorType) && m.lineageGuard != nil {
		session, err := m.lineageGuard.Begin(execCtx, taskID, publication.OperationLegacyRestoreLatest)
		if err != nil || session == nil || session.Mode() != publication.LineageCompatibility {
			if session != nil {
				defer func() { _ = session.Close() }()
			}
			m.recordLegacyResticBlock(execCtx, taskID, &runID, publication.OperationLegacyRestoreLatest)
			m.failLegacyRestore(taskID, runID)
			return
		}
		defer func() { _ = session.Close() }()
	}

	if execCtx.Err() != nil {
		if ownership != nil {
			ownership.waitCancellationPersistence()
		}
		if err := m.cancelRestoreTaskRunBeforeExecutor(context.Background(), taskID, runID, "恢复任务已取消"); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("保留恢复启动前取消状态失败")
		}
		return
	}
	m.sampleWriter.ResetThrottle(taskID)

	runCompleted := false
	defer func() {
		if ownerClaimed && !runCompleted {
			if err := m.recoverRestoreTaskRunOnReturn(context.Background(), taskID, runID, "恢复任务启动前异常退出"); err != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("标记恢复启动前异常 TaskRun 失败")
			}
		}
	}()

	// context-aware semaphore：取消时立即返回
	select {
	case m.semaphore <- struct{}{}:
	case <-execCtx.Done():
		if ownership != nil {
			ownership.waitCancellationPersistence()
		}
		if err := m.cancelRestoreTaskRunBeforeExecutor(context.Background(), taskID, runID, "恢复任务已取消"); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("取消排队恢复 TaskRun 失败")
			return
		}
		runCompleted = true
		return
	}
	defer func() { <-m.semaphore }()

	lock := m.taskLock(taskID)
	if !acquireLockWithContext(execCtx, lock) {
		if ownership != nil {
			ownership.waitCancellationPersistence()
		}
		if err := m.cancelRestoreTaskRunBeforeExecutor(context.Background(), taskID, runID, "恢复任务已取消"); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("取消等待恢复任务锁失败")
			return
		}
		runCompleted = true
		return
	}
	defer lock.Unlock()

	strategyLock := m.strategyLock(restoreTask.NodeID, restoreTask.PolicyID)
	if !acquireLockWithContext(execCtx, strategyLock) {
		if ownership != nil {
			ownership.waitCancellationPersistence()
		}
		if err := m.cancelRestoreTaskRunBeforeExecutor(context.Background(), taskID, runID, "恢复任务已取消"); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("取消等待恢复策略锁失败")
			return
		}
		runCompleted = true
		return
	}
	defer strategyLock.Unlock()

	runIDPtr := &runID

	now := time.Now().UTC()
	if err := m.enterTaskExecution(execCtx, runID, restoreTask.NodeID, now, nil); err != nil {
		if errors.Is(err, errCronTaskBlocked) {
			runCompleted = true
			return
		}
		if execCtx.Err() != nil || errors.Is(err, context.Canceled) {
			if cancelErr := m.terminalizeRestoreTaskRun(context.Background(), taskID, runID, model.TaskRunActiveStatuses(), StatusCanceled,
				map[string]interface{}{"started_at": nil, "duration_ms": int64(0), "last_error": "恢复任务已取消"}); cancelErr != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(cancelErr).Msg("保留恢复执行入口取消状态失败")
				return
			}
			runCompleted = true
			return
		}
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", "恢复 TaskRun 执行入口拒绝", "")
		if rejectErr := m.failTaskRunBeforeExecutor(context.Background(), runID, "恢复任务执行入口拒绝"); rejectErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(rejectErr).Msg("保存恢复执行入口拒绝终态失败")
		} else {
			runCompleted = true
		}
		return
	}
	if execCtx.Err() != nil {
		if err := m.terminalizeRestoreTaskRun(context.Background(), taskID, runID, []string{model.TaskRunStatusRunning}, StatusCanceled,
			map[string]interface{}{"started_at": nil, "duration_ms": int64(0), "last_error": "恢复任务已取消"}); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("补偿恢复预检前取消失败")
			return
		}
		runCompleted = true
		return
	}
	// Cancellation and the first side-effectful readiness/restore operation
	// share this ownership boundary. Once crossed, only this runner settles it.
	if ownership != nil && !ownership.beginProvider() {
		ownership.waitCancellationPersistence()
		if err := m.terminalizeRestoreTaskRun(context.Background(), taskID, runID, []string{model.TaskRunStatusRunning}, StatusCanceled,
			map[string]interface{}{"started_at": nil, "duration_ms": int64(0), "last_error": "恢复任务已取消"}); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("取消恢复 provider 入口失败")
			return
		}
		runCompleted = true
		return
	}

	if execCtx.Err() != nil {
		if err := m.terminalizeRestoreTaskRun(context.Background(), taskID, runID, []string{model.TaskRunStatusRunning}, StatusCanceled,
			map[string]interface{}{"started_at": nil, "duration_ms": int64(0), "last_error": "恢复任务已取消"}); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("取消恢复预检前入口失败")
			return
		}
		runCompleted = true
		return
	}
	m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "开始恢复任务", "")

	m.populateRsyncBinary(&restoreTask)
	// Legacy Rsync performs source staging and its remote target readiness
	// check inside RunRestore. Running the readiness check here would mutate a
	// node before the captured Core source has been verified.
	if !isLegacyMutableTask(restoreTask) {
		precheckTarget := restoreTask.RsyncTarget

		// 恢复前检查：在远程节点上检查源路径（备份）和目标路径
		m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "执行恢复前检查（目标路径、磁盘空间）", "")
		if err := m.ensureRemoteTargetReadyFunc(execCtx, restoreTask.Node, precheckTarget); err != nil {
			// 区分取消与真实失败
			if execCtx.Err() != nil {
				finishedAt := time.Now().UTC()
				if terminalErr := m.terminalizeRestoreTaskRun(context.Background(), taskID, runID, []string{model.TaskRunStatusRunning}, StatusCanceled,
					map[string]interface{}{"finished_at": &finishedAt, "last_error": "恢复任务已取消"}); terminalErr != nil {
					logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("恢复前检查取消终态保存失败")
					return
				}
				runCompleted = true
				m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "恢复前检查期间任务已取消", "canceled")
				return
			}
			errorMsg := sanitizeTaskLastError(fmt.Sprintf("恢复前检查失败（目标路径）: %s", err.Error()))
			finishedAt := time.Now().UTC()
			duration := finishedAt.Sub(now).Milliseconds()
			if terminalErr := m.terminalizeRestoreTaskRun(execCtx, taskID, runID, []string{model.TaskRunStatusRunning}, StatusFailed,
				map[string]interface{}{"finished_at": &finishedAt, "duration_ms": duration, "last_error": errorMsg}); terminalErr != nil {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("恢复前检查失败终态保存失败")
				return
			}
			runCompleted = true
			m.logDispatcher.Dispatch(taskID, runIDPtr, "error", errorMsg, "failed")
			m.alertDispatcher.RaiseTaskFailureForRestoreRun(restoreTask, runID, errorMsg) //nolint:errcheck // best-effort alert during restore failure
			return
		}
	}
	exec := m.executorFactory.Resolve(restoreTask.ExecutorType)
	restoreExec, ok := exec.(executor.RestoreExecutor)
	if !ok {
		errorMsg := "该执行器类型不支持恢复操作"
		finishedAt := time.Now().UTC()
		duration := finishedAt.Sub(now).Milliseconds()
		if terminalErr := m.terminalizeRestoreTaskRun(execCtx, taskID, runID, []string{model.TaskRunStatusRunning}, StatusFailed,
			map[string]interface{}{"finished_at": &finishedAt, "duration_ms": duration, "last_error": errorMsg}); terminalErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("恢复执行器不支持终态保存失败")
			return
		}
		runCompleted = true
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", errorMsg, "failed")
		return
	}

	if execCtx.Err() != nil {
		if err := m.terminalizeRestoreTaskRun(context.Background(), taskID, runID, []string{model.TaskRunStatusRunning}, StatusCanceled,
			map[string]interface{}{"last_error": "恢复任务已取消"}); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("补偿恢复 executor 前取消失败")
			return
		}
		runCompleted = true
		return
	}
	m.sampleWriter.BeginRun(taskID, now)
	defer m.sampleWriter.RetireRun(taskID, now)
	_, err := restoreExec.RunRestore(execCtx, restoreTask, func(level, message string) {
		m.logDispatcher.Dispatch(taskID, runIDPtr, level, message, "running")
	}, func(sample executor.ProgressSample) {
		m.sampleWriter.Write(taskID, restoreTask.NodeID, now, sample)
		if sample.Percent > 0 {
			m.sampleWriter.WriteProgress(execCtx, taskID, runID, sample.Percent)
		}
	})

	// 检查是否被取消
	wasCanceled := errors.Is(err, context.Canceled) || errors.Is(execCtx.Err(), context.Canceled)
	if wasCanceled {
		finishedAt := time.Now().UTC()
		if terminalErr := m.terminalizeRestoreTaskRun(context.Background(), taskID, runID, []string{model.TaskRunStatusRunning}, StatusCanceled,
			map[string]interface{}{"finished_at": &finishedAt, "last_error": "恢复任务已取消"}); terminalErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("恢复任务取消终态保存失败")
			return
		}
		runCompleted = true
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "恢复任务已取消", "canceled")
		return
	}

	if err != nil {
		errorMsg := sanitizeTaskLastError(err.Error())
		finishedAt := time.Now().UTC()
		duration := finishedAt.Sub(now).Milliseconds()
		if terminalErr := m.terminalizeRestoreTaskRun(execCtx, taskID, runID, []string{model.TaskRunStatusRunning}, StatusFailed,
			map[string]interface{}{"finished_at": &finishedAt, "duration_ms": duration, "last_error": errorMsg}); terminalErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("恢复任务失败终态保存失败")
			return
		}
		runCompleted = true
		m.logDispatcher.Dispatch(taskID, runIDPtr, "error", fmt.Sprintf("恢复任务失败: %s", errorMsg), "failed")
		m.alertDispatcher.RaiseTaskFailureForRestoreRun(restoreTask, runID, errorMsg) //nolint:errcheck // best-effort alert during restore failure
		return
	}

	// 恢复成功后强制执行完整性校验（不再依赖 Policy.VerifyEnabled）
	verifyStatus := "none" //nolint:ineffassign
	sampleRate := 100      // 默认全量校验
	if restoreTask.Policy != nil && restoreTask.Policy.VerifySampleRate > 0 {
		sampleRate = restoreTask.Policy.VerifySampleRate
	}

	m.logDispatcher.Dispatch(taskID, runIDPtr, "info", fmt.Sprintf("开始恢复后完整性校验（采样率 %d%%）", sampleRate), "")
	result := verifier.Verify(execCtx, restoreTask, sampleRate, m.db, func(level, msg string) {
		m.logDispatcher.Dispatch(taskID, runIDPtr, level, msg, "")
	}, true)

	// 校验期间可能被取消
	if execCtx.Err() != nil {
		finishedAt := time.Now().UTC()
		if terminalErr := m.terminalizeRestoreTaskRun(context.Background(), taskID, runID, []string{model.TaskRunStatusRunning}, StatusCanceled,
			map[string]interface{}{"finished_at": &finishedAt, "last_error": "恢复任务已取消"}); terminalErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("恢复校验取消终态保存失败")
			return
		}
		runCompleted = true
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "恢复校验期间任务已取消", "canceled")
		return
	}

	verifyStatus = result.Status

	if result.Status == "warning" || result.Status == "failed" {
		verifyMessage := sanitizeTaskLastError(result.Message)
		finishedAt := time.Now().UTC()
		duration := finishedAt.Sub(now).Milliseconds()
		settled, terminalErr := m.terminalizeSuccessfulRestoreTaskRun(context.WithoutCancel(execCtx), ownership, taskID, runID, StatusWarning,
			map[string]interface{}{
				"finished_at": &finishedAt, "duration_ms": duration,
				"verify_status": verifyStatus, "last_error": verifyMessage, "progress": 100,
			})
		if terminalErr != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("恢复校验 warning 终态保存失败")
			return
		}
		if !settled {
			runCompleted = true
			return
		}
		runCompleted = true
		m.logDispatcher.Dispatch(taskID, runIDPtr, "warn", "恢复后校验未通过: "+verifyMessage, "warning")
		m.alertDispatcher.RaiseVerificationFailureForRestoreRun(restoreTask, runID, verifyMessage) //nolint:errcheck // best-effort alert during verification failure
		return
	}
	m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "恢复后完整性校验通过", "")

	finishedAt := time.Now().UTC()
	duration := finishedAt.Sub(now).Milliseconds()
	settled, terminalErr := m.terminalizeSuccessfulRestoreTaskRun(context.WithoutCancel(execCtx), ownership, taskID, runID, StatusSuccess,
		map[string]interface{}{
			"finished_at": &finishedAt, "duration_ms": duration,
			"verify_status": verifyStatus, "last_error": "", "progress": 100,
		})
	if terminalErr != nil {
		logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(terminalErr).Msg("恢复成功终态保存失败")
		return
	}
	if !settled {
		runCompleted = true
		return
	}
	runCompleted = true
	m.logDispatcher.Dispatch(taskID, runIDPtr, "info", "恢复任务执行成功", "success")
	if resolveErr := m.alertDispatcher.ResolveTaskAlertsForRestoreRun(taskID, runID, "恢复任务成功"); resolveErr != nil {
		logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(resolveErr).Msg("ResolveTaskAlertsForRun 失败")
	}
}

func (m *Manager) failLegacyRestore(taskID uint, runID uint) {
	finishedAt := time.Now().UTC()
	if err := m.terminalizeRestoreTaskRun(context.Background(), taskID, runID, []string{model.TaskRunStatusPending, model.TaskRunStatusRunning}, StatusFailed,
		map[string]interface{}{"finished_at": &finishedAt, "last_error": string(backupasset.FailureLegacyOperationBlocked)}); err != nil {
		logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", runID).Err(err).Msg("保存旧路径阻止恢复终态失败")
		return
	}
	m.logDispatcher.Dispatch(taskID, &runID, "warn", "受管备份恢复操作已被安全边界阻止", "failed")
}

func isLegacyGuardedProvider(executorType string) bool {
	switch strings.ToLower(strings.TrimSpace(executorType)) {
	case "restic", "rsync", "rclone":
		return true
	default:
		return false
	}
}

func (m *Manager) recordLegacyResticBlock(ctx context.Context, taskID uint, taskRunID *uint, operation publication.ResticOperation) {
	if m == nil || m.legacyBlockRecorder == nil {
		return
	}
	audit, err := publication.NewSystemLegacyBlockAuditContext(taskID, taskRunID, operation)
	if err != nil {
		logger.Module("task").Warn().Uint("task_id", taskID).Str("operation", string(operation)).Msg("无法构造 Restic 旧路径阻止审计上下文")
		return
	}
	if err := m.legacyBlockRecorder.RecordLegacyBlock(ctx, publication.LegacyBlock{
		TaskID: taskID, TaskRunID: taskRunID, Operation: operation, Audit: audit,
	}); err != nil {
		logger.Module("task").Warn().Uint("task_id", taskID).Str("operation", string(operation)).Msg("Restic 旧路径阻止审计未写入")
	}
}

func (m *Manager) withTaskCredentialAuditContext(ctx context.Context, taskEntity model.Task, runID uint, triggerType string, metadata map[string]any) context.Context {
	baseMetadata := map[string]any{
		"trigger_type":  triggerType,
		"executor_type": strings.ToLower(strings.TrimSpace(taskEntity.ExecutorType)),
		"source":        strings.TrimSpace(taskEntity.Source),
	}
	for key, value := range metadata {
		baseMetadata[key] = value
	}
	return credentialaudit.WithRuntimeContext(ctx, m.db, credentialaudit.Event{
		Username:  "system",
		Role:      "system",
		Action:    "task.credential.use",
		NodeID:    credentialaudit.PtrUint(taskEntity.NodeID),
		TaskID:    credentialaudit.PtrUint(taskEntity.ID),
		TaskRunID: credentialaudit.PtrUint(runID),
		PolicyID:  taskEntity.PolicyID,
		Metadata:  baseMetadata,
	})
}

func (m *Manager) updateStatus(taskEntity *model.Task, to TaskStatus, updates map[string]interface{}) error {
	from := ParseStatus(taskEntity.Status)
	if err := m.stateMachine.ValidateTransition(from, to); err != nil {
		return err
	}

	payload := map[string]interface{}{}
	for key, value := range updates {
		payload[key] = value
	}
	payload["status"] = string(to)

	if err := m.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(taskEntity).Updates(payload).Error; err != nil {
			return err
		}
		return updateCacheWriter(tx, *taskEntity, 0, payload)
	}); err != nil {
		return err
	}
	taskEntity.Status = string(to)
	if value, ok := payload["retry_count"]; ok {
		if retryValue, castOK := value.(int); castOK {
			taskEntity.RetryCount = retryValue
		}
	}
	return nil
}

// skipTask atomically creates a skipped TaskRun and updates the aggregate Task.
// Child skips are themselves durable effects, so a crash after this commit can
// be recovered without recursively losing the dependency boundary.
func (m *Manager) skipTask(taskEntity model.Task, chainRunID string, upstreamRunID *uint, skipReason string) error {
	now := time.Now().UTC()
	var run model.TaskRun
	var created bool
	err := m.db.Transaction(func(tx *gorm.DB) error {
		var locked model.Task
		result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", taskEntity.ID).Limit(1).Find(&locked)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if upstreamRunID != nil {
			existingResult := tx.Where("task_id = ? AND upstream_task_run_id = ?", locked.ID, *upstreamRunID).
				Order("id ASC").Limit(1).Find(&run)
			if existingResult.Error != nil {
				return existingResult.Error
			}
			if existingResult.RowsAffected == 1 {
				return nil
			}
		}
		run = model.TaskRun{
			TaskID: locked.ID, TriggerType: "chain", Status: model.TaskRunStatusPending,
			ChainRunID: chainRunID, UpstreamTaskRunID: upstreamRunID, SkipReason: skipReason,
			StartedAt: &now,
		}
		if err := freezeChildSources(tx, locked, &run); err != nil {
			return err
		}
		created = true
		if ParseStatus(locked.Status) != StatusSkipped {
			if err := m.stateMachine.ValidateTransition(ParseStatus(locked.Status), StatusSkipped); err == nil {
				updates := map[string]interface{}{"status": string(StatusSkipped), "last_error": skipReason}
				taskResult := tx.Model(&model.Task{}).Where("id = ? AND status = ?", locked.ID, locked.Status).Updates(updates)
				if taskResult.Error != nil {
					return taskResult.Error
				}
				if taskResult.RowsAffected != 1 {
					return errTaskRunCASLost
				}
				if err := updateCacheWriter(tx, locked, run.ID, updates); err != nil {
					return err
				}
			}
			// A task can already have a terminal outcome (or an active
			// ordinary run) when a disabled/archive chain effect is consumed.
			// Preserve that aggregate state; the child TaskRun is the durable
			// skip fact and must not be rolled back merely because the
			// aggregate cannot transition to skipped.
		}
		runResult := tx.Model(&model.TaskRun{}).
			Where("id = ? AND task_id = ? AND status = ? AND finished_at IS NULL",
				run.ID, locked.ID, model.TaskRunStatusPending).
			Updates(map[string]interface{}{
				"status":      model.TaskRunStatusSkipped,
				"finished_at": &now,
			})
		if runResult.Error != nil {
			return runResult.Error
		}
		if runResult.RowsAffected != 1 {
			return errTaskRunCASLost
		}
		run.Status = model.TaskRunStatusSkipped
		run.FinishedAt = &now
		if err := completeBatchCommandEvidenceTx(tx, run, StatusSkipped, taskRunTerminalOptions{}, now); err != nil {
			return err
		}

		var downstreams []model.Task
		if err := tx.Where("depends_on_task_id = ?", locked.ID).Order("id ASC").Find(&downstreams).Error; err != nil {
			return err
		}
		effects := make([]taskRunTerminalEffect, 0, len(downstreams))
		for _, downstream := range downstreams {
			payload, _ := json.Marshal(downstreamTaskRunEffect{
				TaskID: downstream.ID, UpstreamRunID: run.ID, ChainRunID: chainRunID,
			})
			effects = append(effects, taskRunTerminalEffect{
				Key:  fmt.Sprintf("downstream:%d", downstream.ID),
				Type: model.TaskRunEffectTypeDownstreamSkip, Payload: string(payload),
			})
		}
		return persistTaskRunEffectsTx(tx, run.ID, effects)
	})
	if err != nil {
		return err
	}
	if !created {
		if run.ID != 0 {
			return m.drainTaskRunEffects(context.Background(), run.ID)
		}
		return nil
	}
	runID := run.ID
	m.logDispatcher.Dispatch(taskEntity.ID, &runID, "warn", skipReason, string(StatusSkipped))
	return m.drainTaskRunEffects(context.Background(), run.ID)
}

// isNodeRestoring 检查指定节点是否有恢复任务正在运行（内存级持续互斥）。
func (m *Manager) isNodeRestoring(nodeID uint) bool {
	_, ok := m.restoreNodes.Load(nodeID)
	return ok
}

// hasNodeConflictForRestore 检查同节点上是否有任何运行中的任务。
func (m *Manager) hasNodeConflictForRestore(taskEntity model.Task) (bool, error) {
	var conflictCount int64
	if err := m.db.Model(&model.Task{}).
		Where("id <> ? AND node_id = ? AND status = ?", taskEntity.ID, taskEntity.NodeID, string(StatusRunning)).
		Count(&conflictCount).Error; err != nil {
		return false, err
	}
	return conflictCount > 0, nil
}

func (m *Manager) hasRunningConflict(taskEntity model.Task) (bool, error) {
	query := m.db.Model(&model.Task{}).
		Where("id <> ? AND node_id = ? AND status = ?", taskEntity.ID, taskEntity.NodeID, string(StatusRunning))

	if taskEntity.ExecutorType == "command" {
		// command 任务仅与 rsync 任务互斥（不阻塞其他 command 任务并行执行）
		query = query.Where("executor_type <> ?", "command")
	} else if taskEntity.PolicyID == nil {
		query = query.Where("policy_id IS NULL")
	} else {
		query = query.Where("policy_id = ?", *taskEntity.PolicyID)
	}

	var conflictCount int64
	if err := query.Count(&conflictCount).Error; err != nil {
		return false, err
	}
	return conflictCount > 0, nil
}

// acquireLockWithContext 在获取 Mutex 锁时响应 context 取消。
// 返回 true 表示成功获取锁，false 表示 context 已取消。
func acquireLockWithContext(ctx context.Context, mu *sync.Mutex) bool {
	for {
		if mu.TryLock() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (m *Manager) cancelTaskRunBeforeExecutorWithOwnership(
	taskID, runID uint,
	message string,
	ownership *pendingRunOwnership,
) error {
	if ownership != nil {
		switch ownership.cancellationKind() {
		case pendingRunCancellationShutdown:
			return m.releaseTaskRunBeforeExecutor(taskID, runID)
		case pendingRunCancellationUser:
			// Cancel owns the durable terminal boundary. The runner must not
			// race its compensation transaction against that user decision.
			ownership.waitCancellationPersistence()
		}
	}
	return m.cancelTaskRunBeforeExecutor(taskID, runID, message)
}

// releaseTaskRunBeforeExecutor gives a shutdown-canceled pending run back to
// durable recovery. It deliberately does not write a terminal status, no-start
// evidence, or Task state: the next manager must be able to claim this intent.
func (m *Manager) releaseTaskRunBeforeExecutor(taskID, runID uint) error {
	if m == nil || m.db == nil || taskID == 0 || runID == 0 {
		return errors.New("task run release persistence unavailable")
	}
	return m.db.Transaction(func(tx *gorm.DB) error {
		var run model.TaskRun
		loaded := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND task_id = ?", runID, taskID).Limit(1).Find(&run)
		if loaded.Error != nil {
			return loaded.Error
		}
		if loaded.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if model.IsTerminalTaskRunStatus(run.Status) {
			return nil
		}
		if run.Status != model.TaskRunStatusPending {
			return errTaskRunCASLost
		}
		if strings.TrimSpace(run.ExecutionOwnerID) != "" &&
			run.ExecutionOwnerID != m.executionOwnerID &&
			(run.ExecutionLeaseUntil == nil || run.ExecutionLeaseUntil.After(time.Now().UTC())) {
			return errTaskRunNotOwner
		}
		result := tx.Model(&model.TaskRun{}).
			Where(`id = ? AND task_id = ? AND status = ? AND
				(execution_owner_id = '' OR execution_owner_id = ? OR
					execution_lease_until IS NULL OR execution_lease_until <= ?)`,
				runID, taskID, model.TaskRunStatusPending, m.executionOwnerID, time.Now().UTC()).
			Updates(map[string]interface{}{
				"execution_owner_id":    "",
				"execution_lease_until": nil,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errTaskRunCASLost
		}
		return nil
	})
}

func (m *Manager) cancelTaskRunBeforeExecutor(taskID, runID uint, message string) error {
	if m == nil || m.db == nil || taskID == 0 || runID == 0 {
		return errors.New("task run cancellation persistence unavailable")
	}
	finishedAt := time.Now().UTC()
	return m.db.Transaction(func(tx *gorm.DB) error {
		var taskEntity model.Task
		taskResult := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", taskID).Limit(1).Find(&taskEntity)
		if taskResult.Error != nil {
			return taskResult.Error
		}
		if taskResult.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		var run model.TaskRun
		loaded := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND task_id = ?", runID, taskID).Limit(1).Find(&run)
		if loaded.Error != nil {
			return loaded.Error
		}
		if loaded.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if run.Status == model.TaskRunStatusCanceled {
			return nil
		}
		if run.Status != model.TaskRunStatusPending {
			return errTaskRunCASLost
		}
		if strings.TrimSpace(run.ExecutionOwnerID) != "" &&
			run.ExecutionOwnerID != m.executionOwnerID {
			return errTaskRunNotOwner
		}
		markNoStart, err := rcloneNoStartStateForRunTx(tx, &run)
		if err != nil {
			return err
		}
		runUpdates := map[string]interface{}{
			"status":                model.TaskRunStatusCanceled,
			"started_at":            nil,
			"finished_at":           &finishedAt,
			"duration_ms":           int64(0),
			"last_error":            sanitizeTaskLastError(message),
			"execution_owner_id":    "",
			"execution_lease_until": nil,
		}
		if markNoStart && strings.TrimSpace(run.BackupGenerationState) == "" {
			runUpdates["backup_generation_state"] = model.TaskRunGenerationStateNoStart
		}
		result := tx.Model(&model.TaskRun{}).
			Where(`id = ? AND task_id = ? AND status = ? AND
				(execution_owner_id = '' OR execution_owner_id = ?)`,
				runID, taskID, model.TaskRunStatusPending, m.executionOwnerID).
			Updates(runUpdates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errTaskRunCASLost
		}
		if err := completeBatchCommandEvidenceTx(tx, run, StatusCanceled, taskRunTerminalOptions{}, finishedAt); err != nil {
			return err
		}
		return nil
	})
}

func (m *Manager) isCanceled(taskID uint) bool {
	var current struct {
		Status string
	}
	if err := m.db.Model(&model.Task{}).Select("status").Where("id = ?", taskID).Take(&current).Error; err != nil {
		return false
	}
	return ParseStatus(current.Status) == StatusCanceled
}
