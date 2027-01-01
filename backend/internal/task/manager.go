package task

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/anomaly"
	"xirang/backend/internal/automation"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/cronutil"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
	gormrepo "xirang/backend/internal/repository/gorm"
	"xirang/backend/internal/settings"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/scheduler"
	"xirang/backend/internal/ws"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mattn/go-sqlite3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func normalizeCronOccurrence(occurrence *time.Time) *time.Time {
	if occurrence == nil || occurrence.IsZero() {
		return nil
	}
	normalized := occurrence.UTC()
	return &normalized
}

const activeMutableResourceIndex = "idx_task_runs_resource_active_unique"

func isBackupTaskRunTrigger(triggerType string) bool {
	switch strings.ToLower(strings.TrimSpace(triggerType)) {
	case "restore", "drill":
		return false
	default:
		return true
	}
}

// isLegacyMutableTask identifies compatibility writers whose destination can
// be changed in place. This is deliberately broader than the Rsync manifest
// lane: legacy Rclone also writes a mutable remote, but has no source-side
// capture manifest.
func isLegacyMutableTask(task model.Task) bool {
	if strings.TrimSpace(task.RsyncTarget) == "" || (strings.TrimSpace(task.RsyncSource) == "" && !databaseOnlyWriter(task)) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(task.ExecutorType)) {
	case "rsync":
		config, err := ParseRsyncPublicationConfigV1(task.ExecutorConfig)
		return err == nil && config.PublicationMode == backupasset.PublicationLegacyMutable
	case "rclone":
		config, err := ParseRcloneTaskConfigV1(task.ExecutorConfig)
		return err == nil && config.PublicationMode == backupasset.PublicationLegacyMutable
	default:
		return false
	}
}

// isLegacyMutableRsyncTask identifies the only compatibility writer for which
// source-side manifest capture is available.
func isLegacyMutableRsyncTask(task model.Task) bool {
	return isLegacyMutableTask(task) &&
		strings.EqualFold(strings.TrimSpace(task.ExecutorType), "rsync")
}

func isLegacyMutableRcloneTask(task model.Task) bool {
	return isLegacyMutableTask(task) &&
		strings.EqualFold(strings.TrimSpace(task.ExecutorType), "rclone")
}

func loadTaskNodeForFingerprint(tx *gorm.DB, task *model.Task) error {
	if tx == nil || task == nil || task.NodeID == 0 {
		return nil
	}
	var node model.Node
	result := tx.Select("id", "name", "host", "port", "username", "auth_type", "ssh_key_id", "backup_dir", "use_sudo").
		Where("id = ?", task.NodeID).Limit(1).Find(&node)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 1 {
		task.Node = node
	} else {
		task.Node = model.Node{ID: task.NodeID}
	}
	return nil
}

// lockTaskPolicyForFingerprint acquires the policy row associated with a task
// before the caller locks that task. Policy control transactions use the same
// Policy -> Task ordering, so the lock acquisition order cannot deadlock with
// a concurrent policy update. A task without PolicyID deliberately returns a
// nil snapshot; a non-nil but missing policy is detected after the task row is
// locked and fails closed.
func lockTaskPolicyForFingerprint(tx *gorm.DB, taskID uint) (*model.Policy, error) {
	if tx == nil || taskID == 0 {
		return nil, fmt.Errorf("任务策略快照不可用")
	}
	var policyEntity model.Policy
	query := tx.Table("policies").
		Select("policies.*").
		Joins("JOIN tasks ON tasks.policy_id = policies.id").
		Where("tasks.id = ?", taskID).
		Limit(1)
	if tx.Name() == "postgres" {
		query = query.Clauses(clause.Locking{
			Strength: clause.LockingStrengthUpdate,
			Table:    clause.Table{Name: "policies"},
		})
	}
	result := query.Find(&policyEntity)
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected != 1 {
		return nil, nil
	}
	return &policyEntity, nil
}

// ErrPolicyConcurrencyLimit is returned when a policy has no execution slot
// available. Reservation callers use it as a busy refusal: no backup run is
// created, and an already-reserved run is canceled at the execution gate
// rather than recorded as a failed transfer.
var ErrPolicyConcurrencyLimit = errors.New("policy concurrency limit reached")

// ErrMutableGenerationUnresolved marks a legacy mutable target whose previous
// write did not reach an authoritative terminal outcome. Operators must
// reconcile the remote before another write is admitted; changing the Task
// configuration does not clear this durable hold.
var ErrMutableGenerationUnresolved = errors.New("mutable target generation unresolved")

func policyMaxConcurrent(policyEntity *model.Policy) int {
	if policyEntity == nil || policyEntity.MaxConcurrent <= 0 {
		return 1
	}
	return policyEntity.MaxConcurrent
}

func rejectHistoricalUnresolvedMutableGenerationTx(tx *gorm.DB, taskEntity *model.Task) error {
	if tx == nil || taskEntity == nil || taskEntity.NodeID == 0 {
		return nil
	}
	var unresolvedRun model.TaskRun
	result := tx.Model(&model.TaskRun{}).
		Where(`lower(COALESCE(trigger_type, '')) NOT IN ? AND
			TRIM(COALESCE(backup_generation_state, '')) IN ?`,
			[]string{"restore", "drill"},
			[]string{model.TaskRunGenerationStateWriting, model.TaskRunGenerationStateUnknown}).
		Where("node_id_snapshot = ?", taskEntity.NodeID).
		Where("TRIM(COALESCE(executor_type_snapshot, '')) = '' OR TRIM(COALESCE(resource_key, '')) = ''").
		Limit(1).
		Find(&unresolvedRun)
	if result.Error != nil {
		return fmt.Errorf("读取历史未决可变目标代际失败: %w", result.Error)
	}
	if result.RowsAffected > 0 {
		return fmt.Errorf("%w: 同节点存在未能确定远端的历史写入，需人工核验后才能继续", ErrMutableGenerationUnresolved)
	}
	return nil
}

// rejectSameNodeMutableGenerationTx is used when the candidate run has no
// immutable resource key. In that case a keyed Rclone writer on the same
// authoritative node is still a possible conflict; inspecting the editable
// Task target would be unsafe, so the node lock conservatively fences every
// same-node writing/unknown legacy row.
func rejectSameNodeMutableGenerationTx(tx *gorm.DB, taskEntity *model.Task, excludeRunID uint) error {
	if tx == nil || taskEntity == nil || taskEntity.NodeID == 0 {
		return nil
	}
	query := tx.Model(&model.TaskRun{}).
		Where(`lower(COALESCE(trigger_type, '')) NOT IN ? AND
			TRIM(COALESCE(backup_generation_state, '')) IN ?`,
			[]string{"restore", "drill"},
			[]string{model.TaskRunGenerationStateWriting, model.TaskRunGenerationStateUnknown}).
		Where("node_id_snapshot = ?", taskEntity.NodeID).
		Where(`lower(COALESCE(executor_type_snapshot, '')) = 'rclone' OR
			lower(COALESCE(resource_provider, '')) = 'rclone' OR
			(TRIM(COALESCE(executor_type_snapshot, '')) = '' AND
				TRIM(COALESCE(resource_key, '')) = '')`)
	if excludeRunID != 0 {
		query = query.Where("id <> ?", excludeRunID)
	}
	var unresolvedRun model.TaskRun
	result := query.Limit(1).Find(&unresolvedRun)
	if result.Error != nil {
		return fmt.Errorf("读取同节点未决可变目标代际失败: %w", result.Error)
	}
	if result.RowsAffected > 0 {
		return fmt.Errorf("%w: 同节点存在未能确定远端的写入，需人工核验后才能继续", ErrMutableGenerationUnresolved)
	}
	return nil
}

// rejectUnresolvedMutableGenerationTx blocks ordinary writes while a mutable
// generation is unresolved. New rows carry a stable immutable resource key, so
// the hold spans TaskIDs that point at the same Rclone remote. Pre-000086 rows
// have no reliable target identity; those rows fail closed only within their
// authoritative node snapshot and are never rebound through editable Task
// configuration.
func rejectUnresolvedMutableGenerationTx(tx *gorm.DB, taskEntity *model.Task) error {
	if tx == nil || taskEntity == nil || taskEntity.ID == 0 {
		return nil
	}
	unresolvedWhere := func(query *gorm.DB) *gorm.DB {
		return query.Where(`lower(COALESCE(trigger_type, '')) NOT IN ? AND
			TRIM(COALESCE(backup_generation_state, '')) IN ?`,
			[]string{"restore", "drill"},
			[]string{model.TaskRunGenerationStateWriting, model.TaskRunGenerationStateUnknown})
	}
	var unresolved int64
	result := unresolvedWhere(tx.Model(&model.TaskRun{}).Where("task_id = ?", taskEntity.ID)).
		Count(&unresolved)
	if result.Error != nil {
		return fmt.Errorf("读取未决可变目标代际失败: %w", result.Error)
	}
	if unresolved > 0 {
		return fmt.Errorf("%w: 远端目标仍需人工核验后才能继续写入", ErrMutableGenerationUnresolved)
	}

	identity, keyed := model.TaskRunResourceIdentityForTask(*taskEntity)
	if !keyed {
		return nil
	}
	// ResourceKey is immutable evidence captured at reservation time. Do not
	// compare current source/target strings with historical rows.
	result = unresolvedWhere(tx.Model(&model.TaskRun{}).Where("resource_key = ?", identity.Key)).
		Count(&unresolved)
	if result.Error != nil {
		return fmt.Errorf("读取共享可变目标代际失败: %w", result.Error)
	}
	if unresolved > 0 {
		return fmt.Errorf("%w: 共享远端目标仍需人工核验后才能继续写入", ErrMutableGenerationUnresolved)
	}

	// Rows predating immutable identity capture remain unknown. A node snapshot
	// is the only trustworthy scope, so conservatively hold all legacy Rclone
	// writers on that node rather than guessing a historical remote from Task.
	if err := rejectHistoricalUnresolvedMutableGenerationTx(tx, taskEntity); err != nil {
		return err
	}
	return nil
}

// countPolicyActiveRuns is evaluated only after the Policy row has been
// locked. Pending rows are durable reservations; running rows are admitted
// executors. Recovery and restore/drill rows are intentionally outside the
// ordinary policy quota.
func countPolicyActiveRuns(tx *gorm.DB, policyID, excludeRunID uint, statuses []string) (int64, error) {
	if tx == nil || policyID == 0 {
		return 0, nil
	}
	query := tx.Model(&model.TaskRun{}).
		Joins("JOIN tasks ON tasks.id = task_runs.task_id").
		Where("tasks.policy_id = ?", policyID).
		Where("lower(COALESCE(task_runs.trigger_type, '')) NOT IN ?", []string{"restore", "drill"}).
		Where("task_runs.status IN ?", statuses)
	if excludeRunID != 0 {
		query = query.Where("task_runs.id <> ?", excludeRunID)
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

func reservePolicySlot(tx *gorm.DB, policyEntity *model.Policy) error {
	if policyEntity == nil {
		return nil
	}
	count, err := countPolicyActiveRuns(tx, policyEntity.ID, 0,
		[]string{model.TaskRunStatusPending, model.TaskRunStatusRunning})
	if err != nil {
		return err
	}
	if count >= int64(policyMaxConcurrent(policyEntity)) {
		return ErrPolicyConcurrencyLimit
	}
	return nil
}

func admitPolicySlot(tx *gorm.DB, policyEntity *model.Policy, runID uint) error {
	if policyEntity == nil {
		return nil
	}
	count, err := countPolicyActiveRuns(tx, policyEntity.ID, runID,
		[]string{model.TaskRunStatusRunning})
	if err != nil {
		return err
	}
	if count >= int64(policyMaxConcurrent(policyEntity)) {
		return ErrPolicyConcurrencyLimit
	}
	return nil
}

func isNoProcessStartGenerationError(err error) bool {
	var noStartErr *executor.NoProcessStartError
	return errors.As(err, &noStartErr)
}

// rcloneNoStartStateForRunTx derives a no-start proof only from a currently
// persisted pending run and its Task. A pending row has not entered provider
// execution; terminal/retrying rows remain ambiguous.
func rcloneNoStartStateForRunTx(tx *gorm.DB, run *model.TaskRun) (bool, error) {
	if run == nil || run.Status != model.TaskRunStatusPending {
		return false, nil
	}
	return deriveRcloneNoStartStateForRunTx(tx, run)
}

// rcloneNoStartStateForPreProviderRunTx is a separate proof for the runner's
// same-owner cancellation boundary after durable execution admission but
// before any provider invocation. It must only be called by that boundary;
// terminal rows and armed/unknown generations are never backfilled.
func rcloneNoStartStateForPreProviderRunTx(tx *gorm.DB, run *model.TaskRun) (bool, error) {
	if run == nil || run.Status != model.TaskRunStatusRunning {
		return false, nil
	}
	return deriveRcloneNoStartStateForRunTx(tx, run)
}

func deriveRcloneNoStartStateForRunTx(tx *gorm.DB, run *model.TaskRun) (bool, error) {
	if tx == nil || run == nil || run.ID == 0 ||
		strings.TrimSpace(run.BackupGenerationState) != "" ||
		!isBackupTaskRunTrigger(run.TriggerType) {
		return false, nil
	}
	var taskEntity model.Task
	result := tx.Select("id, executor_type, executor_config, rsync_source, rsync_target").
		Where("id = ?", run.TaskID).Limit(1).Find(&taskEntity)
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected != 1 {
		return false, nil
	}
	return isLegacyMutableRcloneTask(taskEntity), nil
}

type mutableGenerationSelection struct {
	run        model.TaskRun
	allowEmpty bool
}

// latestRcloneMutableGeneration chooses the current Rclone mutable head. A
// no_start row is an explicit proof that no child process was launched, so it
// may be skipped. Empty historical rows without that durable proof remain the
// selected ambiguous head; status text and error wording are never evidence.
func latestRcloneMutableGeneration(tx *gorm.DB, taskID, nodeID uint) (mutableGenerationSelection, error) {
	base := tx.Where(`task_id = ? AND node_id_snapshot = ? AND
		lower(COALESCE(trigger_type, '')) NOT IN ?`,
		taskID, nodeID, []string{"restore", "drill"})
	var latest model.TaskRun
	result := base.Order("id DESC").Limit(1).Find(&latest)
	if result.Error != nil {
		return mutableGenerationSelection{}, result.Error
	}
	if result.RowsAffected != 1 {
		return mutableGenerationSelection{}, nil
	}
	candidate := latest
	if strings.TrimSpace(latest.BackupGenerationState) == model.TaskRunGenerationStateNoStart {
		// Skip every positively proven no-start row in one query. The newest
		// remaining row is either a usable non-empty generation or the first
		// ambiguous empty head; never scan past that empty row.
		var prior model.TaskRun
		priorResult := base.Where(
			"TRIM(COALESCE(backup_generation_state, '')) <> ?",
			model.TaskRunGenerationStateNoStart,
		).Order("id DESC").Limit(1).Find(&prior)
		if priorResult.Error != nil {
			return mutableGenerationSelection{}, priorResult.Error
		}
		if priorResult.RowsAffected != 1 {
			return mutableGenerationSelection{}, nil
		}
		candidate = prior
	}
	if strings.TrimSpace(candidate.BackupGenerationState) != "" {
		return mutableGenerationSelection{run: candidate}, nil
	}

	var prior model.TaskRun
	priorResult := base.Where(
		"id < ? AND TRIM(COALESCE(backup_generation_state, '')) <> '' AND TRIM(COALESCE(backup_generation_state, '')) <> ?",
		candidate.ID, model.TaskRunGenerationStateNoStart,
	).Order("id DESC").Limit(1).Find(&prior)
	hasPrior := priorResult.Error == nil && priorResult.RowsAffected == 1
	if priorResult.Error != nil {
		return mutableGenerationSelection{}, priorResult.Error
	}
	if candidate.Status == model.TaskRunStatusSuccess && !hasPrior {
		// This is an old, pre-generation-tracking successful Rclone run. It is
		// usable as a best-effort mutable head, but only when no newer
		// generation-tracked run exists.
		return mutableGenerationSelection{run: candidate, allowEmpty: true}, nil
	}
	return mutableGenerationSelection{run: candidate}, nil
}

func taskPolicySnapshotMatches(task model.Task, policyEntity *model.Policy) bool {
	if task.PolicyID == nil {
		return policyEntity == nil
	}
	return policyEntity != nil && policyEntity.ID == *task.PolicyID
}

// validateTaskTargetOwnershipTx is the final durable target gate. It runs
// before node-write admission and provider invocation, and deliberately reads
// every persisted local Rsync claim, including manual tasks without a Policy.
func validateTaskTargetOwnershipTx(tx *gorm.DB, taskEntity *model.Task, writingBackup bool) error {
	if tx == nil || taskEntity == nil ||
		!policy.IsCoreLocalTarget(taskEntity.ExecutorType, taskEntity.RsyncTarget) {
		return nil
	}
	var persisted []model.Task
	query := tx.Select("id, policy_id, node_id, executor_type, rsync_target").
		Where("id <> ?", taskEntity.ID)
	if err := query.Find(&persisted).Error; err != nil {
		return fmt.Errorf("读取任务目标占用声明失败: %w", err)
	}
	owner := policy.TargetOwner{
		NodeID: taskEntity.NodeID,
		TaskID: taskEntity.ID,
		Target: taskEntity.RsyncTarget,
	}
	if taskEntity.PolicyID != nil {
		owner.PolicyID = *taskEntity.PolicyID
	}
	existing := make([]policy.TargetOwner, 0, len(persisted))
	for _, persistedTask := range persisted {
		if !policy.IsCoreLocalTarget(persistedTask.ExecutorType, persistedTask.RsyncTarget) {
			continue
		}
		persistedOwner := policy.TargetOwner{
			NodeID: persistedTask.NodeID,
			TaskID: persistedTask.ID,
			Target: persistedTask.RsyncTarget,
		}
		if persistedTask.PolicyID != nil {
			persistedOwner.PolicyID = *persistedTask.PolicyID
		}
		existing = append(existing, persistedOwner)
	}
	if err := validateDatabaseWriter(tx, *taskEntity, owner, writingBackup); err != nil {
		return err
	}
	if _, err := policy.ValidateTargetOwnership(owner.Target, owner, existing); err != nil {
		return fmt.Errorf("任务目标路径冲突: %w", err)
	}
	return nil
}

const (
	defaultLogQueueCapacity       = 1024
	defaultLogBatchSize           = 50
	defaultLogFlushInterval       = 500 * time.Millisecond
	defaultSampleQueueCapacity    = 1024
	defaultSampleBatchSize        = 50
	defaultSampleFlushInterval    = 500 * time.Millisecond
	defaultSampleThrottleWindow   = 10 * time.Second
	defaultSampleCleanupInterval  = time.Hour
	defaultSampleCleanupBatchSize = 500
	nodeWriteReservationAttempts  = 8
	defaultCronOccurrenceLease    = 30 * time.Second
	defaultCronOccurrenceBatch    = 32
	defaultDrillRecoveryLease     = 30 * time.Second
	defaultDrillRecoveryInterval  = 5 * time.Second
)

var (
	ErrNodeWriteConflict            = errors.New("node write conflict")
	ErrNodeWriteUnavailable         = errors.New("node write admission unavailable")
	ErrNodeWriteStartLost           = errors.New("node write start compare-and-swap lost")
	ErrDrillUnavailable             = errors.New("恢复演练功能暂不可用")
	ErrDrillAlreadyActive           = errors.New("该任务正在执行中，请勿重复触发")
	ErrRestoreRequiresNewBackup     = errors.New("new-backup-required")
	errCronOccurrenceHandled        = errors.New("cron occurrence already handled")
	errCronOccurrenceClaimed        = errors.New("cron occurrence claimed by another core")
	errCronScheduleChanged          = errors.New("cron schedule changed before dispatch")
	errTaskChainRunHandled          = errors.New("chain child already handled")
	errTaskChainBusy                = errors.New("chain task is busy")
	errTaskPolicyChanged            = errors.New("task policy changed during reservation")
	errTaskRunBackupBindingMismatch = errors.New("task run backup binding mismatch")
	errTaskCancelInProgress         = errors.New("任务取消操作正在进行，请稍候再试")
	errTaskCancelConflict           = errors.New("任务状态已变化，请重试")
	errTaskCancelUnavailable        = errors.New("取消任务失败，请稍后重试")
	errTaskCancelUnsupported        = errors.New("仅支持取消待执行、重试中或运行中的任务")
	// These sentinels indicate that pause committed but cancellation did not.
	ErrPauseCancellationConflict    = errors.New("任务已暂停，但当前运行状态已变化，取消未完成")
	ErrPauseCancellationUnavailable = errors.New("任务已暂停，但取消当前运行暂不可用")
)

type pauseCancellationError struct {
	category error
	cause    error
}

func (err *pauseCancellationError) Error() string   { return err.category.Error() }
func (err *pauseCancellationError) Unwrap() []error { return []error{err.category, err.cause} }

// NodeWriteAdmission serializes ordinary and Drill TaskRun lifecycles with
// durable Recovery node leases. The caller owns the transaction, so reservation
// and execution admission commit or roll back with the corresponding run state.
type NodeWriteAdmission interface {
	AdmitTaskTx(context.Context, *gorm.DB, uint) error
	EnterTaskExecutionTx(context.Context, *gorm.DB, uint, uint, time.Time) error
	AdmitDrillTx(context.Context, *gorm.DB, uint, uint) error
	EnterDrillExecutionTx(context.Context, *gorm.DB, uint, uint, time.Time) error
}
type BackupSourceCompletionObserver interface {
	ObserveBackupSourceCompletion(context.Context, uint) error
}

// ManagerOption configures a Manager during construction.
type ManagerOption func(*Manager)

// WithRunContextFactory configures the context used by trigger-owned TaskRun
// lifecycles. Production uses context.WithTimeout; tests can inject a
// deterministic deadline context at construction time.
func WithRunContextFactory(factory func(context.Context, time.Duration) (context.Context, context.CancelFunc)) ManagerOption {
	return func(manager *Manager) {
		if factory != nil {
			manager.runContextFactory = factory
		}
	}
}

// WithDrillRestoreFunc configures the restore transport used by recovery
// drills. Production intentionally leaves this unset until a secure
// credential-agent/relay transport is available; tests and future internal
// callers can inject an explicit transport when exercising the workflow.
func WithDrillRestoreFunc(restore func(context.Context, model.Task, model.Node, string, func(string, string)) error) ManagerOption {
	return func(manager *Manager) {
		if restore != nil {
			manager.drillRestoreFunc = restore
		}
	}
}

type pendingRunCancellationKind uint8

const (
	pendingRunCancellationNone pendingRunCancellationKind = iota
	pendingRunCancellationUser
	pendingRunCancellationShutdown
)

type pendingRunOwnership struct {
	mu                           sync.Mutex
	canceled                     bool
	cancellation                 pendingRunCancellationKind
	cancels                      []context.CancelFunc
	cancelPersistenceStarted     chan struct{}
	cancelPersistenceStartedOnce sync.Once
	cancelSettled                chan struct{}
	cancelSettledOnce            sync.Once
	drillRecoveryRunID           atomic.Uint64
	drillRecoveryCleanupClaimed  atomic.Bool

	// previousTaskOutcome is captured by the unique runner before durable
	// execution entry. User cancellation may then close the running pair while
	// preserving the exact no-executor aggregate outcome.
	previousTaskOutcome *model.Task
	providerStarted     atomic.Bool
	// providerCancelClaimed is protected by mu. Once set, the runner must not
	// cross the provider boundary; this lets explicit cancellation own the
	// pre-provider Task/TaskRun transition without racing executor admission.
	providerCancelClaimed bool
	// terminalClaimed serializes an accepted user cancellation against a
	// successful terminal transaction without holding mu across database I/O.
	terminalClaimed bool

	// admissionActive is protected by Manager.admissionMu. It remains true
	// between local ownership registration and the taskWG handoff so Shutdown
	// can seal admission without racing a later WaitGroup.Add.
	admissionActive bool
}

// taskCancelTriggerBarrier occupies the same process-local ownership slot as a
// trigger while no-owner cancellation inspects and terminalizes durable state.
// Its distinct type prevents a concurrent Cancel from treating the barrier as a
// live runner.
type taskCancelTriggerBarrier struct{}

// addCancel attaches a cancellable child context to a trigger-owned run. A
// cancellation that won the ownership race is applied immediately to a child
// registered afterwards.
func (ownership *pendingRunOwnership) addCancel(cancel context.CancelFunc) {
	if ownership == nil || cancel == nil {
		return
	}
	ownership.mu.Lock()
	if !ownership.canceled {
		ownership.cancels = append(ownership.cancels, cancel)
		ownership.mu.Unlock()
		return
	}
	ownership.mu.Unlock()
	cancel()
}

func (ownership *pendingRunOwnership) setPreviousTaskOutcome(task model.Task) {
	if ownership == nil || task.ID == 0 {
		return
	}
	copy := task
	ownership.mu.Lock()
	ownership.previousTaskOutcome = &copy
	ownership.mu.Unlock()
}

func (ownership *pendingRunOwnership) previousTaskOutcomeSnapshot() (model.Task, bool) {
	if ownership == nil {
		return model.Task{}, false
	}
	ownership.mu.Lock()
	defer ownership.mu.Unlock()
	if ownership.previousTaskOutcome == nil {
		return model.Task{}, false
	}
	return *ownership.previousTaskOutcome, true
}

func (m *Manager) previousTaskOutcomeForTask(taskID uint) (model.Task, bool) {
	if m == nil || taskID == 0 {
		return model.Task{}, false
	}
	value, ok := m.pendingRuns.Load(taskID)
	if !ok {
		return model.Task{}, false
	}
	ownership, ok := value.(*pendingRunOwnership)
	if !ok {
		return model.Task{}, false
	}
	return ownership.previousTaskOutcomeSnapshot()
}

// beginProvider closes the process-local cancellation race at the executor
// boundary. A cancellation that claimed the pre-provider transition wins under
// the same ownership mutex, so the runner cannot invoke a provider afterward.
func (ownership *pendingRunOwnership) beginProvider() bool {
	if ownership == nil {
		return true
	}
	ownership.mu.Lock()
	defer ownership.mu.Unlock()
	if ownership.canceled || ownership.providerCancelClaimed {
		return false
	}
	ownership.providerStarted.Store(true)
	return true
}

func (ownership *pendingRunOwnership) claimProviderCancellation() bool {
	if ownership == nil {
		return false
	}
	ownership.mu.Lock()
	defer ownership.mu.Unlock()
	if ownership.providerStarted.Load() || ownership.providerCancelClaimed {
		return false
	}
	ownership.providerCancelClaimed = true
	return true
}

func (m *Manager) claimProviderCancellation(taskID uint) bool {
	if m == nil || taskID == 0 {
		return false
	}
	value, ok := m.pendingRuns.Load(taskID)
	if !ok {
		return false
	}
	ownership, ok := value.(*pendingRunOwnership)
	if !ok {
		return false
	}
	return ownership.claimProviderCancellation()
}

// providerStartedForTask is only a handoff check: when the runner already
// crossed the local provider boundary, explicit Cancel must leave terminal
// persistence to that runner. It is not evidence that any remote command
// stopped.
func (m *Manager) providerStartedForTask(taskID uint) bool {
	if m == nil || taskID == 0 {
		return false
	}
	value, ok := m.pendingRuns.Load(taskID)
	if !ok {
		return false
	}
	ownership, ok := value.(*pendingRunOwnership)
	return ok && ownership.providerStarted.Load()
}

// cancel is the generic first-writer cancellation used by ChainRunner and
// reservation cleanup. Explicit user cancellation uses requestUserCancel so
// it can win over a shutdown request that has already canceled the context.
func (ownership *pendingRunOwnership) cancel() {
	ownership.requestCancel(pendingRunCancellationNone)
}

func (ownership *pendingRunOwnership) cancelForShutdown() {
	ownership.requestCancel(pendingRunCancellationShutdown)
}

func (ownership *pendingRunOwnership) requestUserCancel() bool {
	ownership.mu.Lock()
	if ownership.terminalClaimed {
		ownership.mu.Unlock()
		return false
	}
	ownership.cancellation = pendingRunCancellationUser
	ownership.mu.Unlock()
	ownership.requestCancel(pendingRunCancellationNone)
	return true
}

func (ownership *pendingRunOwnership) requestCancel(kind pendingRunCancellationKind) {
	if ownership == nil {
		return
	}
	ownership.mu.Lock()
	if kind != pendingRunCancellationNone &&
		ownership.cancellation == pendingRunCancellationNone {
		ownership.cancellation = kind
	}
	if ownership.canceled {
		ownership.mu.Unlock()
		return
	}
	ownership.canceled = true
	cancels := append([]context.CancelFunc(nil), ownership.cancels...)
	ownership.cancels = nil
	ownership.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (ownership *pendingRunOwnership) cancellationKind() pendingRunCancellationKind {
	if ownership == nil {
		return pendingRunCancellationNone
	}
	ownership.mu.Lock()
	kind := ownership.cancellation
	ownership.mu.Unlock()
	return kind
}

func (ownership *pendingRunOwnership) beginCancellationPersistence() {
	if ownership == nil || ownership.cancelPersistenceStarted == nil {
		return
	}
	ownership.cancelPersistenceStartedOnce.Do(func() { close(ownership.cancelPersistenceStarted) })
}

func (ownership *pendingRunOwnership) markCancellationPersistenceSettled() {
	if ownership == nil || ownership.cancelSettled == nil {
		return
	}
	ownership.cancelSettledOnce.Do(func() { close(ownership.cancelSettled) })
}

func (ownership *pendingRunOwnership) waitCancellationPersistence() {
	if ownership == nil || ownership.cancelPersistenceStarted == nil || ownership.cancelSettled == nil {
		return
	}
	select {
	case <-ownership.cancelPersistenceStarted:
		<-ownership.cancelSettled
	default:
	}
}

func (ownership *pendingRunOwnership) handoffDrillRecovery(runID uint) {
	if ownership == nil || runID == 0 {
		return
	}
	ownership.drillRecoveryRunID.Store(uint64(runID))
}

func (ownership *pendingRunOwnership) handedOffDrillRunID() (uint, bool) {
	if ownership == nil {
		return 0, false
	}
	runID := ownership.drillRecoveryRunID.Load()
	return uint(runID), runID != 0
}

func (ownership *pendingRunOwnership) claimDrillRecoveryCleanup(runID uint) bool {
	if ownership == nil || runID == 0 || ownership.drillRecoveryRunID.Load() != uint64(runID) {
		return false
	}
	return ownership.drillRecoveryCleanupClaimed.CompareAndSwap(false, true)
}

func generateChainRunID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type queuedTaskLog struct {
	taskID    uint
	taskRunID *uint
	level     string
	message   string
	status    string
}

type queuedTaskSample struct {
	taskID         uint
	nodeID         uint
	runStartedAt   time.Time
	sampledAt      time.Time
	throughputMbps float64
}

type Manager struct {
	db                       *gorm.DB
	nodeWriteAdmission       NodeWriteAdmission
	nodeWriteRetryWait       func(context.Context, int) error
	runContextFactory        func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	stateMachine             *StateMachine
	executorFactory          executor.Factory
	hub                      *ws.Hub
	scheduler                *scheduler.CronScheduler
	locks                    sync.Map
	strategyLocks            sync.Map
	nodeLocks                sync.Map                                                         // nodeID → *sync.Mutex, 节点级互斥（restore 与普通任务共享）
	hookRunFunc              func(ctx context.Context, task model.Task, command string) error // 可测试注入
	pendingRuns              sync.Map
	beforeTaskRunReservation func() // 可测试注入：普通触发读取任务后、持久化预约前
	afterTriggerRestoreLoad  func() // 可测试注入：归档检查与 run 预约之间
	// admissionMu is the single local boundary for trigger/recovery admission.
	// It seals before Shutdown waits on taskWG, so no caller can Add after Wait
	// begins. admissionInFlight covers the gap between ownership registration
	// and worker handoff; Shutdown cancels those owners before waiting for them.
	admissionMu                   sync.Mutex
	admissionIdle                 chan struct{}
	admissionInFlight             int
	admissionClosed               bool
	pendingRecoveryMu             sync.Mutex
	afterLegacyRsyncGenerationArm func() // 可测试注入：Rsync 代际闩锁持久化后
	drillRestoreFunc              func(ctx context.Context, srcTask model.Task, sandboxNode model.Node, drillPath string, logf func(string, string)) error
	drillSSHScriptFunc            func(ctx context.Context, node model.Node, script string) error // 可测试注入
	ensureRemoteTargetReadyFunc   func(ctx context.Context, node model.Node, targetPath string) error
	pendingRecoveryCursor         uint
	cronDispatchMu                sync.Mutex
	cronOccurrenceCursor          uint
	cronOccurrenceOwnerID         string
	cronOccurrenceLeaseDuration   time.Duration
	restoreNodes                  sync.Map // nodeID → taskID, 持续跟踪有活跃恢复任务的节点
	semaphore                     chan struct{}
	taskWG                        sync.WaitGroup
	// Sub-components extracted from the Manager god object.
	logDispatcher *LogDispatcher
	sampleWriter  *SampleWriter
	chainRunner   *ChainRunner

	taskRunRetentionDays int
	lastTaskRunCleanupAt time.Time
	taskRunCleanupMu     sync.Mutex

	settingsSvc *settings.Service

	alertDispatcher *alerting.Dispatcher

	anomalySink          anomaly.AlertSink // optional; set via SetAnomalySink
	exactAnomalyAnalyzer ExactAnomalyFunc

	autoDispatcher *automation.Dispatcher // optional; set via SetAutomationDispatcher
	scheduleMu     sync.Mutex

	publicationCoordinator         publication.Coordinator
	lineageGuard                   publication.LineageGuard
	backupSourceCompletionObserver BackupSourceCompletionObserver
	reservedRuntimeSourceValidator func(context.Context, string) error
	legacyBlockRecorder            publication.LegacyBlockRecorder
	managedRetention               ManagedRecoveryPointRetention
	rootCtx                        context.Context    // worker goroutines 的父级 context
	rootCancel                     context.CancelFunc // 由 Shutdown 调用，通知所有 worker 退出

	drillLoopMu           sync.Mutex
	drillLoopCancel       context.CancelFunc
	drillLoopWG           sync.WaitGroup
	drillOwnerID          string
	drillRecoveryLease    time.Duration
	drillRecoveryInterval time.Duration
	drillRecoveryBlocked  atomic.Bool
	managerRunMu          sync.Mutex
	managerRunCancel      context.CancelFunc
	managerRunDone        chan struct{}

	// executionOwnerID fences ordinary TaskRun terminal writes and is renewed
	// while a runner is live. A restarted process may claim only an expired
	// lease, never a live run owned by another process.
	executionOwnerID       string
	executionLeaseDuration time.Duration

	shuttingDown atomic.Bool
}

// ExactAnomalyFunc is the managed publication callback. The identifiers are
// full native IDs held only in memory; implementations must revalidate them
// through the shared lineage guard before opening a Provider command.
type ExactAnomalyFunc func(context.Context, model.Task, uint, string, string) ([]anomaly.Finding, error)

func NewManager(db *gorm.DB, executorFactory executor.Factory, hub *ws.Hub, scheduler *scheduler.CronScheduler, settingsSvc *settings.Service, alertDispatcher *alerting.Dispatcher, sampleRetentionDays int, taskRunRetentionDays int, options ...ManagerOption) *Manager {
	if alertDispatcher == nil {
		alertDispatcher = alerting.NewDispatcher(db, nil, nil)
	}
	m := &Manager{
		db:                          db,
		nodeWriteRetryWait:          waitForNodeWriteReservationRetry,
		runContextFactory:           context.WithTimeout,
		stateMachine:                NewStateMachine(),
		executorFactory:             executorFactory,
		hub:                         hub,
		scheduler:                   scheduler,
		settingsSvc:                 settingsSvc,
		semaphore:                   make(chan struct{}, 8),
		hookRunFunc:                 nil, // 初始化后设置为默认 runSSHHook
		executionOwnerID:            generateChainRunID(),
		executionLeaseDuration:      defaultTaskRunLease,
		cronOccurrenceOwnerID:       generateChainRunID(),
		cronOccurrenceLeaseDuration: defaultCronOccurrenceLease,
		alertDispatcher:             alertDispatcher,
		drillOwnerID:                generateChainRunID(),
		drillRecoveryLease:          defaultDrillRecoveryLease,
		drillRecoveryInterval:       defaultDrillRecoveryInterval,
		taskRunRetentionDays:        taskRunRetentionDays,
	}
	m.admissionIdle = make(chan struct{})
	close(m.admissionIdle)
	m.drillRecoveryBlocked.Store(true)
	for _, option := range options {
		if option != nil {
			option(m)
		}
	}
	m.hookRunFunc = m.runSSHHook
	m.drillSSHScriptFunc = m.runDrillSSHScript
	// The production restore transport is intentionally unavailable until a
	// credential-agent/relay implementation can move data without spreading
	// source-node credentials. Tests and future internal callers may inject
	// drillRestoreFunc explicitly.
	m.ensureRemoteTargetReadyFunc = executor.EnsureRemoteTargetReady
	m.rootCtx, m.rootCancel = context.WithCancel(context.Background())

	// Create and start sub-components.
	m.logDispatcher = NewLogDispatcher(db, hub)
	m.sampleWriter = NewSampleWriter(db, sampleRetentionDays, settingsSvc)
	m.chainRunner = NewChainRunner()

	m.logDispatcher.Start(m.rootCtx, m.cleanupExpiredTaskRuns)
	m.sampleWriter.Start(m.rootCtx)

	return m
}

func (m *Manager) newRunContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	factory := m.runContextFactory
	if factory == nil {
		factory = context.WithTimeout
	}
	if parent == nil {
		parent = context.Background()
	}
	return factory(parent, timeout)
}

func (m *Manager) claimPendingRunOwnership(taskID uint) (context.Context, *pendingRunOwnership, bool) {
	parent := m.rootCtx
	if parent == nil {
		parent = context.Background()
	}
	launchCtx, launchCancel := context.WithCancel(parent)
	ownership := &pendingRunOwnership{
		cancelPersistenceStarted: make(chan struct{}),
		cancelSettled:            make(chan struct{}),
	}
	ownership.addCancel(launchCancel)

	// Registration and the shutdown seal share one mutex. A caller that
	// observed an open flag before entering this method cannot register after
	// Shutdown closes admission.
	m.admissionMu.Lock()
	if m.admissionClosed {
		m.admissionMu.Unlock()
		ownership.cancel()
		return nil, nil, false
	}
	if _, loaded := m.pendingRuns.LoadOrStore(taskID, ownership); loaded {
		m.admissionMu.Unlock()
		ownership.cancel()
		return nil, nil, false
	}
	if m.admissionInFlight == 0 {
		m.admissionIdle = make(chan struct{})
	}
	m.admissionInFlight++
	ownership.admissionActive = true
	if m.chainRunner != nil {
		m.chainRunner.Store(taskID, ownership.cancel)
	}
	m.admissionMu.Unlock()
	return launchCtx, ownership, true
}

// handoffPendingRunAdmission moves a claimed owner into taskWG. It is the only
// production taskWG.Add boundary for trigger-owned workers. Shutdown seals the
// same mutex first, so Wait can never race a later Add.
func (m *Manager) handoffPendingRunAdmission(ownership *pendingRunOwnership) bool {
	if m == nil || ownership == nil {
		return false
	}
	m.admissionMu.Lock()
	defer m.admissionMu.Unlock()
	if !ownership.admissionActive {
		return false
	}
	if m.admissionClosed {
		m.finishPendingRunAdmissionLocked(ownership)
		return false
	}
	m.taskWG.Add(1)
	m.finishPendingRunAdmissionLocked(ownership)
	return true
}

// releasePendingRunAdmission abandons a claim that never started a worker.
func (m *Manager) releasePendingRunAdmission(ownership *pendingRunOwnership) {
	if m == nil || ownership == nil {
		return
	}
	m.admissionMu.Lock()
	m.finishPendingRunAdmissionLocked(ownership)
	m.admissionMu.Unlock()
}

// addTaskWorker admits a child worker (for example a lease heartbeat) under
// the same close boundary. A child that starts after shutdown is sealed can
// simply skip itself; the parent worker is already being canceled.
func (m *Manager) addTaskWorker() bool {
	if m == nil {
		return false
	}
	m.admissionMu.Lock()
	defer m.admissionMu.Unlock()
	if m.admissionClosed {
		return false
	}
	m.taskWG.Add(1)
	return true
}

func (m *Manager) finishPendingRunAdmissionLocked(ownership *pendingRunOwnership) {
	if ownership == nil || !ownership.admissionActive {
		return
	}
	ownership.admissionActive = false
	if m.admissionInFlight > 0 {
		m.admissionInFlight--
	}
	if m.admissionInFlight == 0 {
		if m.admissionIdle == nil {
			m.admissionIdle = make(chan struct{})
		}
		select {
		case <-m.admissionIdle:
		default:
			close(m.admissionIdle)
		}
	}
}

func (m *Manager) sealTaskAdmission() {
	if m == nil {
		return
	}
	m.admissionMu.Lock()
	m.admissionClosed = true
	m.shuttingDown.Store(true)
	m.admissionMu.Unlock()
}

func (m *Manager) waitPendingRunAdmissions(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.admissionMu.Lock()
	idle := m.admissionIdle
	m.admissionMu.Unlock()
	if idle == nil {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SetAnomalySink 注入 anomaly.AlertSink，用于快照差异异常检测后的告警提升。
// 若未调用，runTask 中的快照差异检测将静默跳过。
func (m *Manager) SetAnomalySink(sink anomaly.AlertSink) {
	m.anomalySink = sink
}

// SetExactAnomalyAnalyzer installs the committed-point anomaly path. Legacy
// repository-wide anomaly detection remains available only to pristine runs.
func (m *Manager) SetExactAnomalyAnalyzer(analyzer ExactAnomalyFunc) {
	m.exactAnomalyAnalyzer = analyzer
}

// ObserveCommitted is invoked best-effort by the publication worker after a
// durable commit. It never mutates publication or TaskRun state and skips the
// first committed point because no same-Task predecessor exists.
func (m *Manager) ObserveCommitted(ctx context.Context, outcome publication.Outcome) {
	if m == nil || m.db == nil || m.exactAnomalyAnalyzer == nil || m.anomalySink == nil ||
		outcome.State != backupasset.RecoveryPointCommitted || outcome.TaskID == 0 || outcome.TaskRunID == 0 ||
		outcome.NativePointID == "" || outcome.PreviousNativePointID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	analyzeCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var taskEntity model.Task
	if err := m.db.WithContext(analyzeCtx).First(&taskEntity, outcome.TaskID).Error; err != nil {
		logger.Module("task").Warn().Uint("task_id", outcome.TaskID).Msg("加载已提交恢复点的任务失败")
		return
	}
	findings, err := m.exactAnomalyAnalyzer(analyzeCtx, taskEntity, outcome.TaskRunID, outcome.NativePointID, outcome.PreviousNativePointID)
	if err != nil {
		logger.Module("task").Warn().Uint("task_id", outcome.TaskID).Msg("精确快照异常检测失败")
		return
	}
	for _, finding := range findings {
		if err := m.anomalySink.Raise(analyzeCtx, finding); err != nil {
			logger.Module("task").Warn().Uint("task_id", outcome.TaskID).Str("detector", finding.Detector).Str("metric", finding.Metric).Msg("提升精确快照异常告警失败")
		}
	}
}

var _ publication.CommitObserver = (*Manager)(nil)

// SetAutomationDispatcher 注入 automation.Dispatcher，用于在任务完成/失败时
// 触发自动化规则。若未调用，事件将不被派发。
func (m *Manager) SetAutomationDispatcher(dispatcher *automation.Dispatcher) {
	m.autoDispatcher = dispatcher
}

// SetPublicationCoordinator enables the Restic evidence lane. It is optional
// so existing deployments retain the legacy executor path until the shared
// backup-asset runtime is wired at startup.
func (m *Manager) SetPublicationCoordinator(coordinator publication.Coordinator) {
	m.publicationCoordinator = coordinator
}

func (m *Manager) cronOccurrenceOwner() string {
	if m == nil {
		return ""
	}
	if owner := strings.TrimSpace(m.cronOccurrenceOwnerID); owner != "" {
		return owner
	}
	return strings.TrimSpace(m.executionOwnerID)
}

func (m *Manager) cronOccurrenceLease() time.Duration {
	if m == nil || m.cronOccurrenceLeaseDuration <= 0 {
		return defaultCronOccurrenceLease
	}
	return m.cronOccurrenceLeaseDuration
}

// ensureCronOccurrence persists scheduler intent before any process-local,
// quota, node, or executor admission gate. The unique task/scheduled key makes
// callbacks from two cores converge on one durable row.
func (m *Manager) ensureCronOccurrence(ctx context.Context, taskID uint, scheduledAt time.Time) (model.TaskCronOccurrence, error) {
	return m.ensureCronOccurrenceWithExpectedSpec(ctx, taskID, scheduledAt, "")
}

// ensureCronOccurrenceWithExpectedSpec is used by a registered scheduler
// callback. The callback captures the schedule generation (the cron spec) that
// produced its timestamp. Validate that generation while the task row is
// locked, before inserting durable intent, so a callback from a replaced
// schedule cannot create an occurrence for the new schedule.
func (m *Manager) ensureCronOccurrenceWithExpectedSpec(
	ctx context.Context,
	taskID uint,
	scheduledAt time.Time,
	expectedSpec string,
) (model.TaskCronOccurrence, error) {
	if m == nil || m.db == nil || taskID == 0 || scheduledAt.IsZero() {
		return model.TaskCronOccurrence{}, fmt.Errorf("cron occurrence authority unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	expectedSpec = strings.TrimSpace(expectedSpec)
	scheduledAt = scheduledAt.UTC()
	var occurrence model.TaskCronOccurrence
	err := m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var taskCheck struct {
			ID       uint   `gorm:"column:id"`
			CronSpec string `gorm:"column:cron_spec"`
		}
		taskQuery := tx.Model(&model.Task{}).Select("id")
		if expectedSpec != "" {
			taskQuery = taskQuery.Select("id, cron_spec").
				Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
		}
		taskResult := taskQuery.Where("id = ?", taskID).Limit(1).Find(&taskCheck)
		if taskResult.Error != nil {
			return taskResult.Error
		}
		if taskResult.RowsAffected != 1 {
			return fmt.Errorf("任务不存在")
		}
		if expectedSpec != "" && strings.TrimSpace(taskCheck.CronSpec) != expectedSpec {
			return errCronScheduleChanged
		}
		insert := model.TaskCronOccurrence{
			TaskID:      taskID,
			ScheduledAt: scheduledAt,
			State:       model.TaskCronOccurrenceStateQueued,
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "task_id"}, {Name: "scheduled_at"}},
			DoNothing: true,
		}).Create(&insert).Error; err != nil {
			return err
		}
		result := tx.Where("task_id = ? AND scheduled_at = ?", taskID, scheduledAt).
			Limit(1).Find(&occurrence)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("cron occurrence disappeared after persistence")
		}
		return nil
	})
	if err != nil {
		return model.TaskCronOccurrence{}, err
	}
	return occurrence, nil
}

func (m *Manager) claimCronOccurrence(ctx context.Context, occurrenceID uint) (bool, error) {
	if m == nil || m.db == nil || occurrenceID == 0 {
		return false, fmt.Errorf("cron occurrence claim unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	owner := m.cronOccurrenceOwner()
	if owner == "" {
		return false, fmt.Errorf("cron occurrence owner unavailable")
	}
	claimed := false
	err := m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var occurrence model.TaskCronOccurrence
		result := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Where("id = ?", occurrenceID).Limit(1).Find(&occurrence)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 || occurrence.State != model.TaskCronOccurrenceStateQueued ||
			occurrence.TaskRunID != nil {
			return nil
		}
		now := time.Now().UTC()
		currentOwner := strings.TrimSpace(occurrence.DispatchOwnerID)
		if currentOwner != "" && currentOwner != owner {
			if occurrence.DispatchLeaseUntil == nil || occurrence.DispatchLeaseUntil.After(now) {
				return nil
			}
		}
		leaseUntil := now.Add(m.cronOccurrenceLease())
		updates := tx.Model(&model.TaskCronOccurrence{}).
			Where("id = ? AND state = ? AND task_run_id IS NULL", occurrenceID, model.TaskCronOccurrenceStateQueued)
		if currentOwner != "" && currentOwner != owner {
			updates = updates.Where("dispatch_owner_id = ? AND dispatch_lease_until <= ?", currentOwner, now)
		}
		result = updates.Updates(map[string]interface{}{
			"dispatch_owner_id":    owner,
			"dispatch_lease_until": &leaseUntil,
			"updated_at":           now,
		})
		if result.Error != nil {
			return result.Error
		}
		claimed = result.RowsAffected == 1
		return nil
	})
	return claimed, err
}

func (m *Manager) releaseCronOccurrence(ctx context.Context, occurrenceID uint) error {
	if m == nil || m.db == nil || occurrenceID == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	owner := m.cronOccurrenceOwner()
	now := time.Now().UTC()
	result := m.db.WithContext(ctx).Model(&model.TaskCronOccurrence{}).
		Where("id = ? AND state = ? AND dispatch_owner_id = ?",
			occurrenceID, model.TaskCronOccurrenceStateQueued, owner).
		Updates(map[string]interface{}{"dispatch_owner_id": "", "dispatch_lease_until": nil, "updated_at": now})
	if result.Error != nil {
		return result.Error
	}
	return nil
}

func (m *Manager) settleCronOccurrence(ctx context.Context, occurrenceID uint, state, reason string) error {
	if m == nil || m.db == nil || occurrenceID == 0 {
		return nil
	}
	if state != model.TaskCronOccurrenceStateSkipped && state != model.TaskCronOccurrenceStateCanceled {
		return fmt.Errorf("invalid cron occurrence terminal state")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now().UTC()
	result := m.db.WithContext(ctx).Model(&model.TaskCronOccurrence{}).
		Where("id = ? AND state = ?", occurrenceID, model.TaskCronOccurrenceStateQueued).
		Updates(map[string]interface{}{
			"state":                state,
			"dispatch_owner_id":    "",
			"dispatch_lease_until": nil,
			"reason":               sanitizeTaskLastError(reason),
			"updated_at":           now,
		})
	if result.Error != nil {
		return result.Error
	}
	return nil
}

func cancelQueuedCronOccurrencesTx(tx *gorm.DB, taskID uint, reason string) error {
	_, err := cancelQueuedCronRowsTx(tx, taskID, reason)
	return err
}

func cancelQueuedCronRowsTx(tx *gorm.DB, taskID uint, reason string) (int64, error) {
	if tx == nil || taskID == 0 {
		return 0, nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = "任务已暂停，定时执行已取消"
	}
	now := time.Now().UTC()
	result := tx.Model(&model.TaskCronOccurrence{}).
		Where("task_id = ? AND state = ? AND task_run_id IS NULL", taskID, model.TaskCronOccurrenceStateQueued).
		Updates(map[string]interface{}{
			"state":                model.TaskCronOccurrenceStateCanceled,
			"dispatch_owner_id":    "",
			"dispatch_lease_until": nil,
			"reason":               sanitizeTaskLastError(reason),
			"updated_at":           now,
		})
	return result.RowsAffected, result.Error
}

func (m *Manager) cancelQueuedCronOccurrences(ctx context.Context, taskID, userID uint, reason string) error {
	if m == nil || m.db == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if userID != 0 {
			if err := lockCancellationOwner(tx, taskID, userID); err != nil {
				return err
			}
		}
		return cancelQueuedCronOccurrencesTx(tx, taskID, reason)
	})
}

// drainCronOccurrences advances one bounded durable-intent page. A blocked
// occurrence remains queued and is revisited on a later sweep; cursor order
// prevents one permanently blocked task from starving later tasks.
func (m *Manager) drainCronOccurrences(ctx context.Context) error {
	if m == nil || m.db == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.cronDispatchMu.Lock()
	defer m.cronDispatchMu.Unlock()
	start := m.cronOccurrenceCursor
	var occurrences []model.TaskCronOccurrence
	query := m.db.WithContext(ctx).
		Where("state = ? AND id > ?", model.TaskCronOccurrenceStateQueued, start).
		Order("id ASC").Limit(defaultCronOccurrenceBatch)
	if err := query.Find(&occurrences).Error; err != nil {
		return err
	}
	if len(occurrences) == 0 && start != 0 {
		m.cronOccurrenceCursor = 0
		return nil
	}
	for _, occurrence := range occurrences {
		m.cronOccurrenceCursor = occurrence.ID
		scheduledAt := occurrence.ScheduledAt.UTC()
		if _, err := m.triggerCore(occurrence.TaskID, "cron", generateChainRunID(), nil, &scheduledAt); err != nil {
			logger.Module("task").Warn().Uint("task_id", occurrence.TaskID).
				Uint("occurrence_id", occurrence.ID).Err(err).
				Msg("durable cron occurrence dispatch failed")
		}
	}
	return nil
}

// SetLineageGuard installs the shared Restic command-admission and lineage
// boundary. It is optional until the backup-asset runtime is composed, so
// installations without that runtime retain the existing compatibility path.
func (m *Manager) SetLineageGuard(guard publication.LineageGuard) {
	m.lineageGuard = guard
}

// SetBackupSourceCompletionObserver installs the legacy Rsync source completion
// observer. It is optional for compatibility with task managers without the
// backup-asset runtime.
func (m *Manager) SetBackupSourceCompletionObserver(observer BackupSourceCompletionObserver) {
	m.backupSourceCompletionObserver = observer
}

// SetLegacyBlockRecorder installs the typed audit/metric sink used after the
// lineage boundary blocks a legacy Restic operation.
func (m *Manager) SetLegacyBlockRecorder(recorder publication.LegacyBlockRecorder) {
	m.legacyBlockRecorder = recorder
}

// SetManagedRecoveryPointRetention installs the exact RecoveryPoint lifecycle
// authority used after the lineage guard proves a managed Task.
func (m *Manager) SetManagedRecoveryPointRetention(retention ManagedRecoveryPointRetention) {
	m.managedRetention = retention
}

// SetNodeWriteAdmission installs the durable Task/Recovery node boundary. It
// must be wired before schedules are loaded so every production trigger uses
// the same coordinator.
func (m *Manager) SetNodeWriteAdmission(admission NodeWriteAdmission) {
	m.nodeWriteAdmission = admission
}

func (m *Manager) reserveTaskRun(ctx context.Context, nodeID uint, requested model.TaskRun, admissions ...manualBackupAdmission) (model.TaskRun, error) {
	if !model.IsTaskRunNodeSnapshotAuthoritative(nodeID) {
		return model.TaskRun{}, ErrNodeWriteStartLost
	}
	if ctx == nil {
		ctx = context.Background()
	}
	wait := m.nodeWriteRetryWait
	if wait == nil {
		wait = waitForNodeWriteReservationRetry
	}
	isChain := strings.EqualFold(strings.TrimSpace(requested.TriggerType), "chain")
	isCron := strings.EqualFold(strings.TrimSpace(requested.TriggerType), "cron")
	for attempt := range nodeWriteReservationAttempts {
		if err := ctx.Err(); err != nil {
			return model.TaskRun{}, err
		}
		candidate := requested
		candidate.ID = 0
		candidate.NodeIDSnapshot = nodeID
		candidate.ExecutorTypeSnapshot = strings.ToLower(strings.TrimSpace(candidate.ExecutorTypeSnapshot))
		leaseUntil := time.Now().UTC().Add(m.taskRunLeaseDuration())
		candidate.ExecutionLeaseUntil = &leaseUntil
		candidate.CreatedAt = time.Time{}
		candidate.UpdatedAt = time.Time{}
		err := m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			policySnapshot, err := lockTaskPolicyForFingerprint(tx, requested.TaskID)
			if err != nil {
				return err
			}
			var locked model.Task
			lock := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
				Where("id = ?", requested.TaskID).Limit(1).Find(&locked)
			if lock.Error != nil {
				return lock.Error
			}
			if lock.RowsAffected == 0 {
				return fmt.Errorf("任务不存在")
			}
			if len(admissions) != 0 && admissions[0].expectedRevision != "" {
				admission := admissions[0]
				if TaskRevision(locked) != admission.expectedRevision ||
					(locked.PolicyID == nil && admission.expectedPolicyRevision != "") ||
					(locked.PolicyID != nil && (policySnapshot == nil || policySnapshot.ID != *locked.PolicyID ||
						!policySnapshot.Enabled || admission.expectedPolicyRevision == "" || PolicyRevision(*policySnapshot) != admission.expectedPolicyRevision)) {
					return ErrTaskRevisionConflict
				}
			}
			if !taskPolicySnapshotMatches(locked, policySnapshot) {
				if len(admissions) != 0 && admissions[0].expectedLinkedRevision != "" {
					return ErrManualBackupLinkedConflict
				}
				return errTaskPolicyChanged
			}
			locked.Policy = policySnapshot
			if locked.ArchivedAt != nil {
				if len(admissions) != 0 && admissions[0].expectedLinkedRevision != "" {
					return ErrManualBackupLinkedConflict
				}
				return ErrTaskArchived
			}
			if strings.EqualFold(strings.TrimSpace(requested.TriggerType), "restore") && locked.ExecutorType == backupsource.ExecutorType {
				return errComposedLegacyRestore
			}
			if policySnapshot != nil && !policySnapshot.Enabled &&
				(isCron || strings.EqualFold(strings.TrimSpace(requested.TriggerType), "auto")) {
				return fmt.Errorf("策略已禁用，请先启用后再触发")
			}
			if locked.NodeID != nodeID {
				if len(admissions) != 0 && admissions[0].expectedLinkedRevision != "" {
					return ErrManualBackupLinkedConflict
				}
				return ErrNodeWriteStartLost
			}
			if len(admissions) != 0 && (admissions[0].expectedRevision == "" || admissions[0].protected) {
				if err := authorizeManualBackupTx(tx, locked, admissions[0]); err != nil {
					return err
				}
				candidate.ManualBackupOnly = !admissions[0].protected
			}
			if isChain && requested.UpstreamTaskRunID != nil {
				var existing model.TaskRun
				result := tx.Where(
					"task_id = ? AND upstream_task_run_id = ?",
					requested.TaskID, *requested.UpstreamTaskRunID,
				).Order("id ASC").Limit(1).Find(&existing)
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected == 1 {
					candidate = existing
					return errTaskChainRunHandled
				}
			}
			if isCron && requested.CronScheduledAt != nil {
				var existing model.TaskRun
				result := tx.Where(
					"task_id = ? AND trigger_type = ? AND cron_scheduled_at = ?",
					requested.TaskID, "cron", requested.CronScheduledAt,
				).Order("id ASC").Limit(1).Find(&existing)
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected == 1 {
					candidate = existing
					return errCronOccurrenceHandled
				}
			}
			if isBackupTaskRunTrigger(requested.TriggerType) && !locked.Enabled {
				if len(admissions) != 0 && admissions[0].expectedLinkedRevision != "" {
					return ErrManualBackupLinkedConflict
				}
				return fmt.Errorf("任务已暂停，请先恢复后再触发")
			}
			var activeCount int64
			if err := tx.Model(&model.TaskRun{}).
				Where("task_id = ? AND status IN ?", requested.TaskID, model.TaskRunActiveStatuses()).
				Count(&activeCount).Error; err != nil {
				return err
			}
			if activeCount > 0 || ParseStatus(locked.Status) == StatusRunning {
				if len(admissions) != 0 && admissions[0].expectedLinkedRevision != "" {
					return ErrManualBackupLinkedConflict
				}
				if isChain {
					return errTaskChainBusy
				}
				return fmt.Errorf("该任务正在执行中，请勿重复触发")
			}
			if err := loadTaskNodeForFingerprint(tx, &locked); err != nil {
				return err
			}
			if err := validateTaskTargetOwnershipTx(tx, &locked, isBackupTaskRunTrigger(requested.TriggerType)); err != nil {
				return err
			}
			if isBackupTaskRunTrigger(requested.TriggerType) {
				if err := rejectUnresolvedMutableGenerationTx(tx, &locked); err != nil {
					return err
				}
				if err := reservePolicySlot(tx, policySnapshot); err != nil {
					return err
				}
			}
			if requested.BackupSourceRunID > 0 {
				if !isLegacyMutableTask(locked) {
					return ErrRestoreRequiresNewBackup
				}
				var latestOrdinary model.TaskRun
				allowEmptyRcloneGeneration := false
				if isLegacyMutableRcloneTask(locked) {
					selection, selectionErr := latestRcloneMutableGeneration(tx, requested.TaskID, locked.NodeID)
					if selectionErr != nil {
						return selectionErr
					}
					latestOrdinary = selection.run
					allowEmptyRcloneGeneration = selection.allowEmpty
				} else {
					latestResult := tx.Where(`task_id = ? AND node_id_snapshot = ? AND
						lower(COALESCE(trigger_type, '')) NOT IN ? AND
						COALESCE(backup_generation_state, '') <> ''`,
						requested.TaskID, locked.NodeID, []string{"restore", "drill"}).
						Order("id DESC").Limit(1).Find(&latestOrdinary)
					if latestResult.Error != nil {
						return latestResult.Error
					}
				}
				if latestOrdinary.ID == 0 || latestOrdinary.ID != requested.BackupSourceRunID {
					return ErrRestoreRequiresNewBackup
				}
				sourceRun := latestOrdinary
				if sourceRun.Status != model.TaskRunStatusSuccess ||
					strings.TrimSpace(sourceRun.BackupConfigFingerprint) == "" ||
					sourceRun.BackupConfigFingerprint != model.TaskRunBackupConfigFingerprint(locked) {
					return ErrRestoreRequiresNewBackup
				}
				if isLegacyMutableRcloneTask(locked) {
					state := strings.TrimSpace(sourceRun.BackupGenerationState)
					if (state != "" && state != model.TaskRunGenerationStateVerified) ||
						(state == "" && !allowEmptyRcloneGeneration) {
						return ErrRestoreRequiresNewBackup
					}
				} else {
					if sourceRun.BackupGenerationState != model.TaskRunGenerationStateVerified ||
						strings.TrimSpace(sourceRun.BackupCaptureLayout) == "" ||
						strings.TrimSpace(sourceRun.BackupCaptureManifest) == "" {
						return ErrRestoreRequiresNewBackup
					}
					capture, decodeErr := model.DecodeRsyncCaptureManifest(sourceRun.BackupCaptureManifest)
					captureRoot, rootDecodeErr := model.DecodeRsyncCaptureRootSidecar(sourceRun.BackupCaptureRoot, capture.Version)
					if decodeErr != nil ||
						rootDecodeErr != nil ||
						capture.Layout != sourceRun.BackupCaptureLayout ||
						capture.Root != captureRoot {
						return ErrRestoreRequiresNewBackup
					}
				}
			}
			sources, err := m.admitRunSources(ctx, tx, locked, requested.TriggerType == "restore")
			if err != nil {
				return err
			}
			if isBackupTaskRunTrigger(requested.TriggerType) {
				candidate.BackupConfigFingerprint = model.TaskRunBackupConfigFingerprint(locked)
				if candidate.BackupConfigFingerprint == "" {
					return fmt.Errorf("生成任务执行绑定失败")
				}
			}
			candidate.ExecutorTypeSnapshot = strings.ToLower(strings.TrimSpace(locked.ExecutorType))
			model.SetTaskRunResourceIdentity(&candidate, locked)
			if err := tx.Create(&candidate).Error; err != nil {
				return err
			}
			if err := saveRunSources(tx, candidate.ID, sources); err != nil {
				return err
			}
			if isCron && requested.CronOccurrenceID != 0 {
				owner := m.cronOccurrenceOwner()
				var occurrence model.TaskCronOccurrence
				result := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
					Where("id = ?", requested.CronOccurrenceID).Limit(1).Find(&occurrence)
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != 1 || occurrence.TaskID != requested.TaskID ||
					requested.CronScheduledAt == nil ||
					!occurrence.ScheduledAt.UTC().Equal(requested.CronScheduledAt.UTC()) ||
					occurrence.State != model.TaskCronOccurrenceStateQueued ||
					occurrence.TaskRunID != nil ||
					strings.TrimSpace(occurrence.DispatchOwnerID) != owner {
					return errCronOccurrenceClaimed
				}
				linked := tx.Model(&model.TaskCronOccurrence{}).
					Where("id = ? AND task_id = ? AND state = ? AND task_run_id IS NULL AND dispatch_owner_id = ?",
						occurrence.ID, requested.TaskID, model.TaskCronOccurrenceStateQueued, owner).
					Updates(map[string]interface{}{
						"state":                model.TaskCronOccurrenceStateDispatched,
						"task_run_id":          candidate.ID,
						"dispatch_owner_id":    "",
						"dispatch_lease_until": nil,
						"updated_at":           time.Now().UTC(),
					})
				if linked.Error != nil {
					return linked.Error
				}
				if linked.RowsAffected != 1 {
					return errCronOccurrenceClaimed
				}
			}
			return nil
		})
		if err == nil {
			return candidate, nil
		}
		if isCron && requested.CronScheduledAt != nil {
			var existing model.TaskRun
			result := m.db.WithContext(ctx).Where(
				"task_id = ? AND trigger_type = ? AND cron_scheduled_at = ?",
				requested.TaskID, "cron", requested.CronScheduledAt,
			).Order("id ASC").Limit(1).Find(&existing)
			if result.Error == nil && result.RowsAffected == 1 {
				candidate = existing
				return candidate, errCronOccurrenceHandled
			}
		}
		if errors.Is(err, errTaskChainRunHandled) {
			return candidate, err
		}
		if errors.Is(err, errCronOccurrenceHandled) || errors.Is(err, errCronOccurrenceClaimed) {
			return candidate, err
		}
		if errors.Is(err, ErrNodeWriteConflict) {
			return model.TaskRun{}, ErrNodeWriteConflict
		}
		if !retryableNodeWriteReservationError(err) {
			return model.TaskRun{}, err
		}
		if attempt+1 == nodeWriteReservationAttempts {
			break
		}
		if err := wait(ctx, attempt); err != nil {
			return model.TaskRun{}, err
		}
	}
	return model.TaskRun{}, ErrNodeWriteUnavailable
}

// ReserveAutomationRunTx creates an automation-owned pending TaskRun in the
// caller's transaction. The caller's TaskRunEffect row is the idempotency
// marker; effect keys are intentionally not copied into run lineage fields.
func (m *Manager) ReserveAutomationRunTx(
	ctx context.Context,
	tx *gorm.DB,
	taskID uint,
) (uint, error) {
	if m == nil || tx == nil || taskID == 0 {
		return 0, fmt.Errorf("automation task reservation unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	tx = tx.WithContext(ctx)
	policySnapshot, err := lockTaskPolicyForFingerprint(tx, taskID)
	if err != nil {
		return 0, err
	}
	var taskEntity model.Task
	result := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		Where("id = ?", taskID).Limit(1).Find(&taskEntity)
	if result.Error != nil {
		return 0, result.Error
	}
	if result.RowsAffected != 1 {
		return 0, fmt.Errorf("任务不存在")
	}
	if !taskPolicySnapshotMatches(taskEntity, policySnapshot) {
		return 0, errTaskPolicyChanged
	}
	taskEntity.Policy = policySnapshot
	if taskEntity.ArchivedAt != nil {
		return 0, ErrTaskArchived
	}
	if !taskEntity.Enabled {
		return 0, fmt.Errorf("任务已暂停，请先恢复后再触发")
	}
	if policySnapshot != nil && !policySnapshot.Enabled {
		return 0, fmt.Errorf("策略已禁用，请先启用后再触发")
	}
	var activeCount int64
	if err := tx.Model(&model.TaskRun{}).
		Where("task_id = ? AND status IN ?", taskID, model.TaskRunActiveStatuses()).
		Count(&activeCount).Error; err != nil {
		return 0, err
	}
	if err := loadTaskNodeForFingerprint(tx, &taskEntity); err != nil {
		return 0, err
	}
	if err := validateTaskTargetOwnershipTx(tx, &taskEntity, true); err != nil {
		return 0, err
	}
	if err := rejectUnresolvedMutableGenerationTx(tx, &taskEntity); err != nil {
		return 0, err
	}
	if err := reservePolicySlot(tx, policySnapshot); err != nil {
		return 0, err
	}
	sources, err := m.admitRunSources(ctx, tx, taskEntity, false)
	if err != nil {
		return 0, err
	}
	run := model.TaskRun{
		TaskID:                  taskID,
		NodeIDSnapshot:          taskEntity.NodeID,
		ExecutorTypeSnapshot:    strings.ToLower(strings.TrimSpace(taskEntity.ExecutorType)),
		BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(taskEntity),
		TriggerType:             "auto",
		Status:                  model.TaskRunStatusPending,
		ChainRunID:              generateChainRunID(),
		// Leave the execution owner empty. The post-commit launcher claims it;
		// a restarted manager can therefore recover a committed reservation
		// immediately instead of waiting for a crashed lease to expire.
		ExecutionOwnerID:    "",
		ExecutionLeaseUntil: nil,
	}
	if run.BackupConfigFingerprint == "" {
		return 0, fmt.Errorf("生成任务执行绑定失败")
	}
	model.SetTaskRunResourceIdentity(&run, taskEntity)
	if err := tx.Create(&run).Error; err != nil {
		return 0, err
	}
	if err := saveRunSources(tx, run.ID, sources); err != nil {
		return 0, err
	}
	return run.ID, nil
}

func (m *Manager) enterTaskExecution(
	ctx context.Context,
	runID uint,
	nodeID uint,
	startedAt time.Time,
	taskEntity *model.Task,
) error {
	return m.enterTaskExecutionForReason(ctx, runID, nodeID, startedAt, taskEntity, "")
}

// enterTaskExecutionForReason is the single durable gate between a queued
// TaskRun and an executor. Scheduler admission is rechecked while holding the
// Task row lock so disabling a task/policy cannot race a queued callback.
func (m *Manager) enterTaskExecutionForReason(
	ctx context.Context,
	runID uint,
	nodeID uint,
	startedAt time.Time,
	taskEntity *model.Task,
	reason string,
) error {
	if !model.IsTaskRunNodeSnapshotAuthoritative(nodeID) {
		return ErrNodeWriteStartLost
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	var taskPayload map[string]interface{}
	var committedNextRunAt *time.Time
	var expectedTaskStatus string
	if taskEntity != nil {
		expectedTaskStatus = taskEntity.Status
		from := ParseStatus(expectedTaskStatus)
		switch from {
		case StatusSuccess, StatusFailed, StatusCanceled, StatusWarning, StatusSkipped:
			if err := m.stateMachine.ValidateTransition(from, StatusPending); err != nil {
				return err
			}
			if err := m.stateMachine.ValidateTransition(StatusPending, StatusRunning); err != nil {
				return err
			}
		default:
			if err := m.stateMachine.ValidateTransition(from, StatusRunning); err != nil {
				return err
			}
		}
		taskPayload = map[string]interface{}{
			"status":      string(StatusRunning),
			"last_run_at": startedAt,
			"last_error":  "",
		}
		if strings.TrimSpace(taskEntity.CronSpec) == "" {
			taskPayload["next_run_at"] = nil
		}
	}
	var cronBlocked bool
	var taskBlocked bool
	var cronScheduledAt *time.Time
	var cronRetryCursorMode model.TaskRunCronCursorMode
	err := m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var policySnapshot *model.Policy
		var err error
		if taskEntity != nil {
			policySnapshot, err = lockTaskPolicyForFingerprint(tx, taskEntity.ID)
			if err != nil {
				return err
			}
		}
		var lockedTask model.Task
		if taskEntity != nil {
			result := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
				Preload("Node").
				Preload("Node.SSHKey").
				Where("id = ?", taskEntity.ID).
				Limit(1).
				Find(&lockedTask)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return ErrNodeWriteStartLost
			}
			lockedTask.Policy = policySnapshot
			committedNextRunAt = normalizeCronOccurrence(lockedTask.NextRunAt)
			if lockedTask.Node.ID == 0 {
				if err := loadTaskNodeForFingerprint(tx, &lockedTask); err != nil {
					return err
				}
			}
			if reason == "retry" && strings.TrimSpace(lockedTask.CronSpec) != "" {
				var retryRun model.TaskRun
				runResult := tx.Select("id", "task_id", "trigger_type").
					Where("id = ? AND task_id = ?", runID, lockedTask.ID).
					Limit(1).Find(&retryRun)
				if runResult.Error != nil {
					return runResult.Error
				}
				if runResult.RowsAffected != 1 {
					return ErrNodeWriteStartLost
				}
				var modeErr error
				cronRetryCursorMode, modeErr = retryCursorModeForTerminalRunTx(tx, lockedTask, retryRun)
				if modeErr != nil {
					return modeErr
				}
			}
			if isBackupTaskRunTrigger(reason) && reason != "cron" && !lockedTask.Enabled {
				if err := m.cancelQueuedCronRunTx(tx, runID, nodeID, "任务已暂停，排队执行已取消"); err != nil {
					return err
				}
				taskBlocked = true
			}
			if reason == "cron" {
				var queuedRun model.TaskRun
				runResult := tx.Select("cron_scheduled_at").
					Where("id = ? AND node_id_snapshot = ? AND status = ?", runID, nodeID, model.TaskRunStatusPending).
					Limit(1).
					Find(&queuedRun)
				if runResult.Error != nil {
					return runResult.Error
				}
				if runResult.RowsAffected != 1 {
					return ErrNodeWriteStartLost
				}
				cronScheduledAt = queuedRun.CronScheduledAt

				policyEnabled := policySnapshot == nil || policySnapshot.Enabled
				if !lockedTask.Enabled || strings.TrimSpace(lockedTask.CronSpec) == "" || !policyEnabled {
					if err := m.cancelQueuedCronRunTx(tx, runID, nodeID, "任务已暂停，定时执行已取消"); err != nil {
						return err
					}
					cronBlocked = true
				} else if lockedTask.SkipNext {
					nextRun := cronutil.Next(lockedTask.CronSpec)
					skipUpdates := map[string]interface{}{"skip_next": false}
					if cronScheduledAt != nil {
						nextRun = cronutil.NextAfter(lockedTask.CronSpec, *cronScheduledAt)
						if lockedTask.NextRunAt == nil ||
							!lockedTask.NextRunAt.After(cronScheduledAt.UTC()) {
							skipUpdates["next_run_at"] = nextRun
							committedNextRunAt = nextRun
						}
					} else {
						skipUpdates["next_run_at"] = nextRun
						committedNextRunAt = nextRun
					}
					taskResult := tx.Model(&model.Task{}).
						Where("id = ? AND skip_next = ?", lockedTask.ID, true).
						Updates(skipUpdates)
					if taskResult.Error != nil {
						return taskResult.Error
					}
					if taskResult.RowsAffected != 1 {
						return ErrNodeWriteStartLost
					}
					if err := m.cancelQueuedCronRunTx(tx, runID, nodeID, "本次定时执行已跳过（用户设置跳过下次）"); err != nil {
						return err
					}
					cronBlocked = true
				}
			}
			if cronBlocked || taskBlocked {
				return nil
			}
			if isBackupTaskRunTrigger(reason) {
				var queuedRun model.TaskRun
				runResult := tx.Select("backup_config_fingerprint", "manual_backup_only", "executor_type_snapshot").
					Where("id = ? AND node_id_snapshot = ? AND status = ?", runID, nodeID, model.TaskRunStatusPending).
					Limit(1).
					Find(&queuedRun)
				if runResult.Error != nil {
					return runResult.Error
				}
				if runResult.RowsAffected != 1 {
					return ErrNodeWriteStartLost
				}
				fingerprint := model.TaskRunBackupConfigFingerprint(lockedTask)
				if fingerprint == "" {
					return errTaskRunBackupBindingMismatch
				}
				if queuedRun.ManualBackupOnly && ((lockedTask.DependsOnTaskID != nil && *lockedTask.DependsOnTaskID != 0) ||
					strings.TrimSpace(queuedRun.BackupConfigFingerprint) == "" ||
					queuedRun.ExecutorTypeSnapshot != strings.ToLower(strings.TrimSpace(lockedTask.ExecutorType))) {
					return errTaskRunBackupBindingMismatch
				}
				if strings.TrimSpace(queuedRun.BackupConfigFingerprint) == "" {
					updateResult := tx.Model(&model.TaskRun{}).
						Where("id = ? AND node_id_snapshot = ? AND status = ? AND backup_config_fingerprint = ''",
							runID, nodeID, model.TaskRunStatusPending).
						Update("backup_config_fingerprint", fingerprint)
					if updateResult.Error != nil {
						return updateResult.Error
					}
					if updateResult.RowsAffected != 1 {
						return ErrNodeWriteStartLost
					}
				} else if queuedRun.BackupConfigFingerprint != fingerprint {
					return errTaskRunBackupBindingMismatch
				}
			}
			// Use the row protected by the Task lock for the executor snapshot.
			// This prevents a concurrent config update from pairing old values
			// with a newly captured provenance fingerprint.
			*taskEntity = lockedTask
			if err := validateBatchCommandExecutionBindingTx(tx, &lockedTask, runID); err != nil {
				return err
			}
			if reason == "retry" {
				if strings.TrimSpace(lockedTask.CronSpec) == "" ||
					cronRetryCursorMode != model.TaskRunCronCursorModeRegularV1 {
					// Legacy/non-cron retries keep their historical
					// reservation in Task.NextRunAt.
					taskPayload["next_run_at"] = nil
					committedNextRunAt = nil
				} else {
					// Current cron retries reserve only the effect deadline;
					// Task.NextRunAt remains the regular cron cursor.
					delete(taskPayload, "next_run_at")
				}
			} else if strings.TrimSpace(lockedTask.CronSpec) == "" {
				taskPayload["next_run_at"] = nil
				committedNextRunAt = nil
			} else {
				// A normal cron/manual run must not clear the durable cursor
				// advanced by its scheduler callback or by reconciliation.
				delete(taskPayload, "next_run_at")
			}
			if err := validateTaskTargetOwnershipTx(tx, &lockedTask, isBackupTaskRunTrigger(reason)); err != nil {
				return err
			}
			if isBackupTaskRunTrigger(reason) {
				if err := rejectUnresolvedMutableGenerationTx(tx, &lockedTask); err != nil {
					return err
				}
				if err := admitPolicySlot(tx, policySnapshot, runID); err != nil {
					return err
				}
			}
		}
		if cronBlocked {
			return nil
		}
		if m.nodeWriteAdmission != nil {
			if err := m.nodeWriteAdmission.EnterTaskExecutionTx(ctx, tx, runID, nodeID, startedAt); err != nil {
				return err
			}
		} else {
			result := tx.Model(&model.TaskRun{}).
				Where("id = ? AND node_id_snapshot = ? AND status = ?", runID, nodeID, model.TaskRunStatusPending).
				Updates(map[string]interface{}{"status": model.TaskRunStatusRunning, "started_at": &startedAt})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return ErrNodeWriteStartLost
			}
		}

		if taskEntity == nil {
			return nil
		}
		result := tx.Model(&model.Task{}).
			Where("id = ? AND status = ?", taskEntity.ID, expectedTaskStatus).
			Updates(taskPayload)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrNodeWriteStartLost
		}
		return enterCacheWriter(tx, *taskEntity, runID, taskPayload)
	})
	if err != nil {
		return err
	}
	if cronBlocked {
		return errCronTaskBlocked
	}
	if taskBlocked {
		return errTaskPaused
	}
	if taskEntity != nil {
		taskEntity.Status = string(StatusRunning)
		taskEntity.LastRunAt = &startedAt
		taskEntity.NextRunAt = committedNextRunAt
		taskEntity.LastError = ""
	}
	return nil
}

var errTaskPaused = errors.New("task execution blocked because task is paused")
var errCronTaskBlocked = errors.New("cron task execution blocked")
var errBatchCommandBindingMismatch = errors.New("batch command execution binding mismatch")
var errComposedLegacyRestore = errors.New("组合备份仅支持受控恢复")

func validateBatchCommandExecutionBindingTx(tx *gorm.DB, taskEntity *model.Task, runID uint) error {
	if tx == nil || taskEntity == nil || taskEntity.ID == 0 || runID == 0 ||
		strings.TrimSpace(taskEntity.BatchID) == "" {
		return nil
	}
	receiptClass, err := model.ClassifyBatchCommandTaskReceipt(tx, taskEntity.ID, taskEntity.BatchID)
	if err != nil {
		return err
	}
	switch receiptClass {
	case model.BatchCommandTaskReceiptLegacy:
		// Pre-000081 tasks may retain a BatchID without a durable receipt.
		return nil
	case model.BatchCommandTaskReceiptV1SourceMissing:
		return errBatchCommandBindingMismatch
	case model.BatchCommandTaskReceiptV1:
		// Continue below with the authoritative v1 rows.
	default:
		return errBatchCommandBindingMismatch
	}
	var batch model.BatchCommand
	batchResult := tx.Model(&model.BatchCommand{}).
		Select("id", "provenance_version", "source_batch_id").
		Where("id = ?", taskEntity.BatchID).
		Limit(1).
		Find(&batch)
	if batchResult.Error != nil {
		return batchResult.Error
	}
	if batchResult.RowsAffected != 1 {
		return errBatchCommandBindingMismatch
	}
	if batch.ProvenanceVersion == 0 || batch.ProvenanceVersion != 1 {
		return errBatchCommandBindingMismatch
	}
	var runIdentity struct {
		TaskID         uint `gorm:"column:task_id"`
		NodeIDSnapshot uint `gorm:"column:node_id_snapshot"`
	}
	runResult := tx.Model(&model.TaskRun{}).
		Select("task_id", "node_id_snapshot").
		Where("id = ?", runID).
		Limit(1).
		Find(&runIdentity)
	if runResult.Error != nil {
		return runResult.Error
	}
	if runResult.RowsAffected != 1 {
		return errBatchCommandBindingMismatch
	}
	var evidence model.BatchCommandRunEvidence
	evidenceResult := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		Where("run_id = ?", runID).
		Limit(1).
		Find(&evidence)
	if evidenceResult.Error != nil {
		return evidenceResult.Error
	}
	if evidenceResult.RowsAffected != 1 ||
		evidence.TaskID != taskEntity.ID ||
		runIdentity.TaskID != taskEntity.ID ||
		evidence.NodeID != runIdentity.NodeIDSnapshot ||
		strings.TrimSpace(evidence.Outcome) != "pending" {
		return errBatchCommandBindingMismatch
	}
	evidenceFingerprint := strings.TrimSpace(evidence.CommandFingerprint)
	if evidenceFingerprint != "" {
		currentFingerprint := model.BatchCommandTaskFingerprint(*taskEntity)
		if currentFingerprint == "" || currentFingerprint != evidenceFingerprint {
			return errBatchCommandBindingMismatch
		}
	}
	if batch.SourceBatchID != nil {
		var dispatch model.BatchCommandDispatch
		dispatchResult := tx.Model(&model.BatchCommandDispatch{}).
			Select("command_fingerprint").
			Where("task_id = ? AND batch_id = ?", taskEntity.ID, taskEntity.BatchID).
			Limit(1).
			Find(&dispatch)
		if dispatchResult.Error != nil {
			return dispatchResult.Error
		}
		dispatchFingerprint := strings.TrimSpace(dispatch.CommandFingerprint)
		if dispatchResult.RowsAffected != 1 || evidenceFingerprint == "" ||
			dispatchFingerprint == "" || evidenceFingerprint != dispatchFingerprint {
			return errBatchCommandBindingMismatch
		}
	}
	return nil
}

func (m *Manager) cancelQueuedCronRunTx(tx *gorm.DB, runID, nodeID uint, message string) error {
	now := time.Now().UTC()
	var run model.TaskRun
	loaded := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND node_id_snapshot = ?", runID, nodeID).Limit(1).Find(&run)
	if loaded.Error != nil {
		return loaded.Error
	}
	if loaded.RowsAffected != 1 || run.Status != model.TaskRunStatusPending {
		return ErrNodeWriteStartLost
	}
	if strings.TrimSpace(run.ExecutionOwnerID) != "" &&
		run.ExecutionOwnerID != m.executionOwnerID {
		return errTaskRunNotOwner
	}
	markNoStart, err := rcloneNoStartStateForRunTx(tx, &run)
	if err != nil {
		return err
	}
	updates := map[string]interface{}{
		"status":                model.TaskRunStatusCanceled,
		"started_at":            nil,
		"finished_at":           &now,
		"duration_ms":           int64(0),
		"last_error":            sanitizeTaskLastError(message),
		"execution_owner_id":    "",
		"execution_lease_until": nil,
	}
	if markNoStart {
		updates["backup_generation_state"] = model.TaskRunGenerationStateNoStart
	}
	result := tx.Model(&model.TaskRun{}).
		Where(`id = ? AND node_id_snapshot = ? AND status = ? AND
			(execution_owner_id = '' OR execution_owner_id = ?)`,
			runID, nodeID, model.TaskRunStatusPending, m.executionOwnerID).
		Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrNodeWriteStartLost
	}
	if err := completeBatchCommandEvidenceTx(tx, run, StatusCanceled, taskRunTerminalOptions{}, now); err != nil {
		return err
	}
	return nil
}

func (m *Manager) cancelTaskExecutionBeforeExecutor(
	runID uint,
	taskID uint,
	nodeID uint,
	previous *model.Task,
	message string,
) error {
	if value, ok := m.pendingRuns.Load(taskID); ok {
		if ownership, ok := value.(*pendingRunOwnership); ok &&
			ownership.cancellationKind() == pendingRunCancellationUser {
			// Explicit Cancel owns the Task/TaskRun decision once it has
			// signaled this runner; do not let runner compensation race it.
			ownership.waitCancellationPersistence()
		}
	}
	canceledAt := time.Now().UTC()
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
			Where("id = ? AND task_id = ? AND node_id_snapshot = ?", runID, taskID, nodeID).
			Limit(1).Find(&run)
		if loaded.Error != nil {
			return loaded.Error
		}
		if loaded.RowsAffected != 1 {
			return ErrNodeWriteStartLost
		}
		if run.Status == model.TaskRunStatusCanceled {
			return nil
		}
		if run.Status != model.TaskRunStatusRunning {
			return ErrNodeWriteStartLost
		}
		if strings.TrimSpace(run.ExecutionOwnerID) != "" &&
			run.ExecutionOwnerID != m.executionOwnerID {
			return errTaskRunNotOwner
		}
		markNoStart, err := rcloneNoStartStateForPreProviderRunTx(tx, &run)
		if err != nil {
			return err
		}
		runUpdates := map[string]interface{}{
			"status":                model.TaskRunStatusCanceled,
			"started_at":            nil,
			"finished_at":           &canceledAt,
			"duration_ms":           int64(0),
			"last_error":            sanitizeTaskLastError(message),
			"execution_owner_id":    "",
			"execution_lease_until": nil,
		}
		if markNoStart && strings.TrimSpace(run.BackupGenerationState) == "" {
			runUpdates["backup_generation_state"] = model.TaskRunGenerationStateNoStart
		}
		runResult := tx.Model(&model.TaskRun{}).
			Where(`id = ? AND task_id = ? AND node_id_snapshot = ? AND status = ? AND
				(execution_owner_id = '' OR execution_owner_id = ?)`,
				runID, taskID, nodeID, model.TaskRunStatusRunning, m.executionOwnerID).
			Updates(runUpdates)
		if runResult.Error != nil {
			return runResult.Error
		}
		if runResult.RowsAffected != 1 {
			return ErrNodeWriteStartLost
		}
		if err := completeBatchCommandEvidenceTx(tx, run, StatusCanceled, taskRunTerminalOptions{}, canceledAt); err != nil {
			return err
		}

		if previous == nil {
			return nil
		}

		taskUpdates := map[string]interface{}{
			"status":      previous.Status,
			"last_run_at": previous.LastRunAt,
			"last_error":  previous.LastError,
		}
		if strings.TrimSpace(previous.CronSpec) == "" {
			// Non-cron outcomes restore the pre-entry snapshot.
			taskUpdates["next_run_at"] = previous.NextRunAt
		} else if ParseStatus(previous.Status) == StatusRetrying {
			cursorMode, modeErr := retryCursorModeForTerminalRunTx(tx, *previous, run)
			if modeErr != nil {
				return modeErr
			}
			if cursorMode == model.TaskRunCronCursorModeRegularV1 {
				// Current cron retry attempts reserve only their effect
				// deadline; restore the durable regular cursor unchanged.
				taskUpdates["next_run_at"] = previous.NextRunAt
			} else {
				// Legacy retry rows used Task.NextRunAt as the deadline.
				// Re-anchor that field at the next regular cron occurrence.
				taskUpdates["next_run_at"] = cronutil.Next(previous.CronSpec)
			}
		}
		restoreResult := tx.Model(&model.Task{}).
			Where("id = ? AND status = ?", previous.ID, string(StatusRunning)).
			Updates(taskUpdates)
		if restoreResult.Error != nil {
			return restoreResult.Error
		}
		if restoreResult.RowsAffected != 1 {
			return ErrNodeWriteStartLost
		}
		return restoreCacheWriter(tx, taskEntity)
	})
}

func retryableNodeWriteReservationError(err error) bool {
	if errors.Is(err, ErrNodeWriteUnavailable) || errors.Is(err, errTaskPolicyChanged) {
		return true
	}
	var sqliteError sqlite3.Error
	if errors.As(err, &sqliteError) {
		return sqliteError.Code == sqlite3.ErrBusy || sqliteError.Code == sqlite3.ErrLocked
	}
	var sqliteCode sqlite3.ErrNo
	if errors.As(err, &sqliteCode) {
		return sqliteCode == sqlite3.ErrBusy || sqliteCode == sqlite3.ErrLocked
	}
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) {
		return postgresError.Code == "40001" || postgresError.Code == "40P01" || postgresError.Code == "55P03"
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "database is locked") || strings.Contains(message, "database table is locked")
}

func isActiveDrillReservationConflict(err error) bool {
	var sqliteError sqlite3.Error
	if errors.As(err, &sqliteError) && sqliteError.Code == sqlite3.ErrConstraint &&
		(sqliteError.ExtendedCode == sqlite3.ErrConstraintUnique || sqliteError.ExtendedCode == sqlite3.ErrConstraintPrimaryKey) {
		return true
	}
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) {
		return postgresError.Code == "23505" && postgresError.ConstraintName == activeDrillRunIndex
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, activeDrillRunIndex) ||
		strings.Contains(message, "unique constraint failed: task_runs.task_id")
}

func isActiveMutableResourceConflict(err error) bool {
	if err == nil {
		return false
	}
	var sqliteError sqlite3.Error
	if errors.As(err, &sqliteError) &&
		sqliteError.Code == sqlite3.ErrConstraint &&
		(sqliteError.ExtendedCode == sqlite3.ErrConstraintUnique ||
			sqliteError.ExtendedCode == sqlite3.ErrConstraintPrimaryKey) {
		message := strings.ToLower(sqliteError.Error())
		return strings.Contains(message, activeMutableResourceIndex) ||
			strings.Contains(message, "unique constraint failed: task_runs.resource_key")
	}
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) {
		return postgresError.Code == "23505" &&
			postgresError.ConstraintName == activeMutableResourceIndex
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, activeMutableResourceIndex)
}

func waitForNodeWriteReservationRetry(ctx context.Context, attempt int) error {
	delay := time.Duration(attempt+1) * 5 * time.Millisecond
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (m *Manager) LoadSchedules(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	// Startup is a durable recovery boundary, not just a scheduler reload.
	// Reconcile expired ordinary owners, drain terminal effects, and launch
	// committed pending automation/retry runs before accepting new cron work.
	if err := m.reconcileExpiredOrdinaryRuns(ctx); err != nil {
		return fmt.Errorf("reconcile interrupted task runs: %w", err)
	}
	if err := m.reconcileMissingRetryEffects(ctx); err != nil {
		return fmt.Errorf("reconcile missing retry effects: %w", err)
	}
	if err := m.drainReadyTaskRunEffects(ctx); err != nil {
		return fmt.Errorf("drain task terminal effects: %w", err)
	}
	if err := m.reconcilePendingDurableRuns(ctx); err != nil {
		return fmt.Errorf("reconcile pending durable task runs: %w", err)
	}
	if err := m.reconcileExpiredDrills(ctx); err != nil {
		m.drillRecoveryBlocked.Store(true)
		return fmt.Errorf("reconcile interrupted restore drills: %w", err)
	}
	if err := m.reconcileSchedules(ctx); err != nil {
		return err
	}
	if err := m.drainCronOccurrences(ctx); err != nil {
		return fmt.Errorf("drain durable cron occurrences: %w", err)
	}
	m.drillRecoveryBlocked.Store(false)
	return nil
}

func (m *Manager) reconcileSchedules(ctx context.Context) error {
	if m == nil || m.db == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var tasks []model.Task
	if err := m.db.WithContext(ctx).
		Where("cron_spec <> '' AND enabled = ? AND archived_at IS NULL", true).
		Find(&tasks).Error; err != nil {
		return err
	}
	keep := make(map[uint]struct{}, len(tasks))
	for _, one := range tasks {
		keep[one.ID] = struct{}{}
		if err := m.SyncSchedule(one); err != nil {
			if cronutil.IsInvalidSpecError(err) {
				m.RemoveSchedule(one.ID)
				logger.Module("task").Warn().Uint("task_id", one.ID).Err(err).
					Msg("跳过无效 cron 任务，继续加载其他任务")
				continue
			}
			return err
		}
	}
	if m.scheduler != nil {
		m.scheduleMu.Lock()
		m.scheduler.RemoveTasksExcept(keep)
		m.scheduleMu.Unlock()
	}
	return nil
}

func (m *Manager) hasActiveRetryRun(ctx context.Context, taskID uint) (bool, error) {
	if m == nil || m.db == nil || taskID == 0 {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var count int64
	result := m.db.WithContext(ctx).Model(&model.TaskRun{}).
		Where("task_id = ? AND trigger_type = ? AND status IN ?",
			taskID, "retry", model.TaskRunActiveStatuses()).
		Count(&count)
	if result.Error != nil {
		return false, result.Error
	}
	return count > 0, nil
}

// retryScheduleMode returns the strict provenance carried by the aggregate's
// newest ordinary retry effect. Callers must not infer legacy from malformed
// payloads; the shared query propagates that error.
func (m *Manager) retryScheduleMode(ctx context.Context, taskID uint) (model.TaskRunCronCursorMode, error) {
	if m == nil || m.db == nil || taskID == 0 {
		return model.TaskRunCronCursorModeLegacy, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return model.LatestTaskRetryEffectCronCursorModeTx(m.db.WithContext(ctx), taskID)
}

func (m *Manager) registerScheduleCallback(taskID uint, spec string) func(time.Time) {
	return func(scheduledAt time.Time) {
		if _, err := m.triggerCoreWithExpectedCronSpec(
			taskID, "cron", generateChainRunID(), nil, &scheduledAt, spec,
		); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Err(err).Msg("定时触发任务失败")
		}
	}
}

func (m *Manager) SyncSchedule(task model.Task) error {
	if m == nil || m.scheduler == nil {
		return nil
	}
	ctx := context.Background()
	type scheduleState struct {
		ArchivedAt *time.Time `gorm:"column:archived_at"`
		Status     string     `gorm:"column:status"`
		Enabled    bool       `gorm:"column:enabled"`
		CronSpec   string     `gorm:"column:cron_spec"`
		NextRunAt  *time.Time `gorm:"column:next_run_at"`
		PolicyID   *uint      `gorm:"column:policy_id"`
	}

	var registeredSpec string
	var registrationNext *time.Time
	for range 4 {
		var current scheduleState
		result := m.db.Model(&model.Task{}).
			Select("archived_at, status, enabled, cron_spec, next_run_at, policy_id").
			Where("id = ?", task.ID).Limit(1).Find(&current)
		if result.Error != nil {
			return fmt.Errorf("load task schedule state: %w", result.Error)
		}
		if result.RowsAffected != 1 {
			m.removeScheduleLocked(task.ID)
			return nil
		}
		if current.PolicyID != nil {
			var policyState struct {
				Enabled bool `gorm:"column:enabled"`
			}
			policyResult := m.db.Model(&model.Policy{}).
				Select("enabled").Where("id = ?", *current.PolicyID).Limit(1).Find(&policyState)
			if policyResult.Error != nil {
				return fmt.Errorf("load policy schedule state: %w", policyResult.Error)
			}
			// A disabled or missing policy owns no runnable schedule. Keep
			// explicit task cron text durable; Pause/Resume owns its cursor.
			if policyResult.RowsAffected != 1 || !policyState.Enabled {
				m.removeScheduleLocked(task.ID)
				return nil
			}
		}
		if !current.Enabled || current.ArchivedAt != nil ||
			strings.TrimSpace(current.CronSpec) == "" {
			m.removeScheduleLocked(task.ID)
			return nil
		}

		registeredSpec = strings.TrimSpace(current.CronSpec)
		if err := cronutil.Validate(registeredSpec); err != nil {
			return fmt.Errorf("task cron expression is invalid: %w", err)
		}
		registrationNext = normalizeCronOccurrence(current.NextRunAt)
		currentStatus := ParseStatus(current.Status)
		activeRetry := false
		if currentStatus == StatusRetrying || currentStatus == StatusRunning {
			var modeErr error
			activeRetry, modeErr = m.hasActiveRetryRun(ctx, task.ID)
			if modeErr != nil {
				return fmt.Errorf("load active retry state: %w", modeErr)
			}
		}
		retryCursorMode := model.TaskRunCronCursorModeLegacy
		if currentStatus == StatusRetrying || activeRetry {
			var modeErr error
			retryCursorMode, modeErr = m.retryScheduleMode(ctx, task.ID)
			if modeErr != nil {
				return fmt.Errorf("load retry schedule provenance: %w", modeErr)
			}
		}
		retryReservation := currentStatus == StatusRetrying || activeRetry
		if retryReservation && retryCursorMode != model.TaskRunCronCursorModeRegularV1 {
			// process-local entry rather than letting it create a split phase;
			// durable queued occurrences remain untouched.
			m.removeScheduleLocked(task.ID)
			return nil
		}
		if retryReservation && registrationNext == nil && !m.scheduler.HasTask(task.ID) {
			// There is no regular cursor to register yet. The retry terminal
			// path (or a later reconciliation) will initialize it.
			return nil
		}
		if ParseStatus(current.Status) == StatusRetrying {
			break
		}
		if activeRetry && registrationNext == nil {
			// Preserve an existing live schedule, but never initialize a new
			// regular cursor from wall-clock time while retry is active.
			break
		}

		if current.NextRunAt == nil {
			// A nil cursor is the only state in which reconciliation may
			// initialize a new generation from the current clock.
			next := cronutil.Next(registeredSpec)
			if next == nil {
				break
			}
			update := m.db.Model(&model.Task{}).
				Where("id = ? AND cron_spec = ? AND enabled = ? AND archived_at IS NULL AND status <> ?",
					task.ID, current.CronSpec, true, string(StatusRetrying)).
				Where("next_run_at IS NULL").
				Update("next_run_at", next)
			if update.Error != nil {
				return fmt.Errorf("persist initial task schedule: %w", update.Error)
			}
			if update.RowsAffected != 1 {
				// A concurrent edit or runner won the compare-and-set. Re-read
				// the durable cursor before registering a process-local entry.
				continue
			}
			registrationNext = next
			break
		}

		dueAt := current.NextRunAt.UTC()
		if dueAt.After(time.Now().UTC()) {
			// Future durable deadlines are authoritative. In particular, do
			// not replace an @every anchor with now+interval on each sweep.
			break
		}

		// An overdue deadline is recovery evidence for this exact timestamp.
		// Persist its intent before advancing the cursor so a crash cannot
		// lose the activation.
		if _, err := m.ensureCronOccurrenceWithExpectedSpec(
			context.Background(), task.ID, dueAt, registeredSpec,
		); err != nil {
			if errors.Is(err, errCronScheduleChanged) ||
				strings.Contains(err.Error(), "任务不存在") {
				m.removeScheduleLocked(task.ID)
				return nil
			}
			return fmt.Errorf("persist due cron occurrence: %w", err)
		}
		next := cronutil.NextAfter(registeredSpec, dueAt)
		if next == nil {
			return fmt.Errorf("无法计算 cron 任务的下一次执行时间")
		}
		// Advance from the consumed deadline, never from the wall clock. The
		// exact CAS prevents a concurrent callback/edit from being regressed.
		update := m.db.Model(&model.Task{}).
			Where("id = ? AND cron_spec = ? AND enabled = ? AND archived_at IS NULL AND status <> ?",
				task.ID, current.CronSpec, true, string(StatusRetrying)).
			Where("next_run_at = ?", dueAt).
			Update("next_run_at", next)
		if update.Error != nil {
			return fmt.Errorf("persist next task schedule: %w", update.Error)
		}
		if update.RowsAffected != 1 {
			continue
		}
		registrationNext = next
		break
	}

	return m.scheduler.RegisterTaskAt(
		task.ID,
		registeredSpec,
		registrationNext,
		m.registerScheduleCallback(task.ID, registeredSpec),
	)
}

// advanceCronScheduleCursor publishes the next activation only when the
// callback still owns the exact durable deadline it delivered. A scheduler
// callback may be duplicated, delayed, or arrive after an edit; the
// generation/spec and compare-and-set fence all of those cases.
func (m *Manager) advanceCronScheduleCursor(
	ctx context.Context,
	taskID uint,
	scheduledAt time.Time,
	expectedSpec string,
) error {
	if m == nil || m.db == nil || taskID == 0 || scheduledAt.IsZero() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dueAt := scheduledAt.UTC()
	spec := strings.TrimSpace(expectedSpec)
	if spec == "" {
		var current struct {
			CronSpec string `gorm:"column:cron_spec"`
		}
		result := m.db.WithContext(ctx).Model(&model.Task{}).
			Select("cron_spec").Where("id = ?", taskID).Limit(1).Find(&current)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return nil
		}
		spec = strings.TrimSpace(current.CronSpec)
	}
	if spec == "" {
		return nil
	}
	next := cronutil.NextAfter(spec, dueAt)
	if next == nil {
		// Invalid/deleted generations are fenced by the scheduler registration
		// and occurrence authority. Leave the durable row untouched so a later
		// reconciliation can report the invalid configuration.
		return nil
	}
	result := m.db.WithContext(ctx).Model(&model.Task{}).
		Where("id = ? AND TRIM(cron_spec) = ? AND enabled = ? AND archived_at IS NULL AND status <> ?",
			taskID, spec, true, string(StatusRetrying)).
		Where("next_run_at = ?", dueAt).
		Update("next_run_at", next)
	return result.Error
}

func (m *Manager) RemoveSchedule(taskID uint) {
	if m.scheduler == nil {
		return
	}
	m.scheduleMu.Lock()
	defer m.scheduleMu.Unlock()
	m.removeScheduleLocked(taskID)
}

func (m *Manager) removeScheduleLocked(taskID uint) {
	if m.scheduler == nil {
		return
	}
	m.scheduler.RemoveTask(taskID)
}

// Archive disables the Task, unlinks its active repository binding, then
// removes the schedule after commit. It never deletes Provider bytes.
func (m *Manager) Archive(ctx context.Context, taskID uint) (ArchiveResult, error) {
	return NewArchiveService(ArchiveDependencies{
		DB: m.db,
		RemoveSchedule: func(id uint) error {
			m.RemoveSchedule(id)
			return nil
		},
		WriteTx: NewArchiveAuditWriteTx(m.db, nil),
	}).Archive(ctx, taskID)
}

func (m *Manager) TriggerManual(taskID uint) (uint, error) {
	return m.triggerCore(taskID, "manual", generateChainRunID(), nil, nil)
}

// TriggerManualAtRevision retains protected trigger semantics while fencing task edits.
func (m *Manager) TriggerManualAtRevision(ctx context.Context, taskID uint, revision, policyRevision string) (uint, error) {
	parsed, err := ParseTaskRevision(revision)
	if err != nil || parsed.UnixNano() <= 0 {
		return 0, ErrTaskRevisionConflict
	}
	if policyRevision != "" {
		parsed, err = ParseTaskRevision(policyRevision)
		if err != nil || parsed.UnixNano() <= 0 {
			return 0, ErrTaskRevisionConflict
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return m.triggerCoreWithAdmission(ctx, taskID, "manual", generateChainRunID(), nil, nil, "", &manualBackupAdmission{expectedRevision: revision, expectedPolicyRevision: policyRevision})
}

// TriggerManualForActor rechecks the operator's complete node ownership while
// reserving a protected manual trigger. Revision values remain optional.
func (m *Manager) TriggerManualForActor(ctx context.Context, taskID, userID uint, role, revision, policyRevision string) (uint, error) {
	if userID == 0 || role != "operator" {
		return 0, ErrManualBackupForbidden
	}
	if revision != "" {
		parsed, err := ParseTaskRevision(revision)
		if err != nil || parsed.UnixNano() <= 0 {
			return 0, ErrTaskRevisionConflict
		}
	}
	if policyRevision != "" {
		parsed, err := ParseTaskRevision(policyRevision)
		if err != nil || parsed.UnixNano() <= 0 || revision == "" {
			return 0, ErrTaskRevisionConflict
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return m.triggerCoreWithAdmission(ctx, taskID, "manual", generateChainRunID(), nil, nil, "", &manualBackupAdmission{
		userID: userID, role: role, protected: true, expectedRevision: revision, expectedPolicyRevision: policyRevision,
	})
}

// TriggerManualBackup admits a session-authorized ordinary backup only.
func (m *Manager) TriggerManualBackup(ctx context.Context, taskID, userID uint, role string) (uint, error) {
	if userID == 0 || (role != "admin" && role != "operator") {
		return 0, ErrManualBackupForbidden
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return m.triggerCoreWithAdmission(ctx, taskID, "manual", generateChainRunID(), nil, nil, "", &manualBackupAdmission{userID: userID, role: role})
}

// TriggerLinkedManualBackup binds an explicit continuation to the reviewed task revision.
func (m *Manager) TriggerLinkedManualBackup(ctx context.Context, taskID, userID uint, role, revision string) (uint, error) {
	if userID == 0 || role != "admin" {
		return 0, ErrManualBackupForbidden
	}
	parsed, err := ParseTaskRevision(revision)
	if err != nil || parsed.UnixNano() <= 0 {
		return 0, ErrManualBackupLinkedConflict
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return m.triggerCoreWithAdmission(ctx, taskID, "manual", generateChainRunID(), nil, nil, "", &manualBackupAdmission{userID: userID, role: role, expectedLinkedRevision: revision})
}

func (m *Manager) TriggerAutomation(taskID uint) (uint, error) {
	return m.triggerCore(taskID, "auto", generateChainRunID(), nil, nil)
}
func cancelQueuedCronOccurrencesForPolicyTx(tx *gorm.DB, policyID uint, reason string) error {
	if tx == nil || policyID == 0 {
		return nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = "策略已禁用，定时执行已取消"
	}
	now := time.Now().UTC()
	return tx.Model(&model.TaskCronOccurrence{}).
		Where("task_id IN (SELECT id FROM tasks WHERE policy_id = ?) AND state = ?",
			policyID, model.TaskCronOccurrenceStateQueued).
		Updates(map[string]interface{}{
			"state":                model.TaskCronOccurrenceStateCanceled,
			"dispatch_owner_id":    "",
			"dispatch_lease_until": nil,
			"reason":               sanitizeTaskLastError(reason),
			"updated_at":           now,
		}).Error
}

func (m *Manager) PausePolicyNext(ctx context.Context, policyID uint) error {
	return policy.NewControlService(m.db, m).PauseNext(ctx, policyID)
}

func cancelPendingPolicyRunsTx(tx *gorm.DB, policyID uint, message string) error {
	if tx == nil || policyID == 0 {
		return nil
	}
	if strings.TrimSpace(message) == "" {
		message = "策略已禁用，排队执行已取消"
	}
	now := time.Now().UTC()
	var runs []model.TaskRun
	result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where(`task_id IN (SELECT id FROM tasks WHERE policy_id = ?)`, policyID).
		Where("status = ?", model.TaskRunStatusPending).
		Where("lower(COALESCE(trigger_type, '')) NOT IN ?", []string{"restore", "drill"}).
		Find(&runs)
	if result.Error != nil {
		return result.Error
	}
	for i := range runs {
		run := &runs[i]
		markNoStart, err := rcloneNoStartStateForRunTx(tx, run)
		if err != nil {
			return err
		}
		updates := map[string]interface{}{
			"status":                model.TaskRunStatusCanceled,
			"started_at":            nil,
			"finished_at":           &now,
			"execution_owner_id":    "",
			"execution_lease_until": nil,
			"last_error":            message,
		}
		if markNoStart {
			updates["backup_generation_state"] = model.TaskRunGenerationStateNoStart
		}
		result = tx.Model(&model.TaskRun{}).
			Where("id = ? AND status = ?", run.ID, model.TaskRunStatusPending).
			Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errTaskRunCASLost
		}
		if err := completeBatchCommandEvidenceTx(tx, *run, StatusCanceled, taskRunTerminalOptions{}, now); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) DisablePolicy(ctx context.Context, policyID uint) error {
	if m == nil || m.db == nil {
		return fmt.Errorf("policy control unavailable")
	}
	var taskIDs []uint
	if err := m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		taskIDs, err = m.DisablePolicyTx(ctx, tx, policyID)
		return err
	}); err != nil {
		return err
	}
	return m.ReconcilePolicySchedules(policyID, taskIDs)
}

// PausePolicyNextTx applies policy control inside a caller-owned transaction.
// Scheduler state is intentionally reconciled only after that transaction
// commits.
func (m *Manager) PausePolicyNextTx(ctx context.Context, tx *gorm.DB, policyID uint) error {
	if m == nil || tx == nil {
		return fmt.Errorf("policy control unavailable")
	}
	return policy.NewControlService(m.db, m).PauseNextTx(ctx, tx, policyID)
}

// DisablePolicyTx applies policy control inside a caller-owned transaction and
// returns generated task IDs for post-commit schedule removal.
func (m *Manager) DisablePolicyTx(ctx context.Context, tx *gorm.DB, policyID uint) ([]uint, error) {
	if m == nil || tx == nil {
		return nil, fmt.Errorf("policy control unavailable")
	}
	taskIDs, err := policy.NewControlService(m.db, m).DisableTx(ctx, tx, policyID)
	if err != nil {
		return nil, err
	}
	if err := cancelPendingPolicyRunsTx(tx, policyID, "策略已禁用，排队执行已取消"); err != nil {
		return nil, err
	}
	if err := cancelQueuedCronOccurrencesForPolicyTx(tx, policyID, "策略已禁用，定时执行已取消"); err != nil {
		return nil, err
	}
	return taskIDs, nil
}

// ReconcilePolicySchedules removes schedules after a committed policy control
// transaction. The policy ID is retained for the callback contract and does
// not affect the task-ID based removal.
func (m *Manager) ReconcilePolicySchedules(_ uint, taskIDs []uint) error {
	if m == nil {
		return fmt.Errorf("policy schedule reconciler unavailable")
	}
	policy.RemovePolicySchedules(m, taskIDs)
	return nil
}

func (m *Manager) TriggerFromScheduler(taskID uint, scheduledAt time.Time) error {
	_, err := m.triggerCore(taskID, "cron", generateChainRunID(), nil, &scheduledAt)
	return err
}

func (m *Manager) loadRestoreTaskWithProvenance(ctx context.Context, taskID uint) (model.Task, error) {
	var taskEntity model.Task
	err := m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		policySnapshot, err := lockTaskPolicyForFingerprint(tx, taskID)
		if err != nil {
			return err
		}
		result := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Preload("Node").
			Preload("Node.SSHKey").
			Where("id = ?", taskID).
			Limit(1).
			Find(&taskEntity)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("任务不存在")
		}
		if !taskPolicySnapshotMatches(taskEntity, policySnapshot) {
			return errTaskPolicyChanged
		}
		taskEntity.Policy = policySnapshot
		if taskEntity.ArchivedAt != nil {
			return ErrTaskArchived
		}
		if taskEntity.ExecutorType == backupsource.ExecutorType {
			return errComposedLegacyRestore
		}
		if !model.IsTaskRunNodeSnapshotAuthoritative(taskEntity.NodeID) {
			return ErrNodeWriteStartLost
		}
		if taskEntity.Node.ID == 0 {
			if err := loadTaskNodeForFingerprint(tx, &taskEntity); err != nil {
				return err
			}
		}
		currentFingerprint := model.TaskRunBackupConfigFingerprint(taskEntity)
		if currentFingerprint == "" {
			return fmt.Errorf("%w: 该任务没有成功的执行记录与当前节点配置匹配，请先创建新的成功备份", ErrRestoreRequiresNewBackup)
		}
		legacyMutable := isLegacyMutableTask(taskEntity)
		if legacyMutable {
			var activeOrdinary int64
			activeResult := tx.Model(&model.TaskRun{}).
				Where(`task_id = ? AND node_id_snapshot = ? AND status IN ? AND
					lower(COALESCE(trigger_type, '')) NOT IN ?`,
					taskID, taskEntity.NodeID, model.TaskRunActiveStatuses(), []string{"restore", "drill"}).
				Count(&activeOrdinary)
			if activeResult.Error != nil {
				return activeResult.Error
			}
			if activeOrdinary > 0 {
				return fmt.Errorf("%w: 任务仍有未完成的写入尝试", ErrRestoreRequiresNewBackup)
			}
		}
		var latestBackup model.TaskRun
		allowEmptyRcloneGeneration := false
		if isLegacyMutableRcloneTask(taskEntity) {
			selection, selectionErr := latestRcloneMutableGeneration(tx, taskID, taskEntity.NodeID)
			if selectionErr != nil {
				return selectionErr
			}
			latestBackup = selection.run
			allowEmptyRcloneGeneration = selection.allowEmpty
		} else {
			latestQuery := tx.Where(`task_id = ? AND node_id_snapshot = ? AND
				lower(COALESCE(trigger_type, '')) NOT IN ?`,
				taskID, taskEntity.NodeID, []string{"restore", "drill"})
			if isLegacyMutableRsyncTask(taskEntity) {
				latestQuery = latestQuery.Where("COALESCE(backup_generation_state, '') <> ''")
			} else {
				latestQuery = latestQuery.Where("status = ?", model.TaskRunStatusSuccess)
			}
			runResult := latestQuery.Order("id DESC").Limit(1).Find(&latestBackup)
			if runResult.Error != nil {
				return runResult.Error
			}
		}
		if latestBackup.ID == 0 {
			return fmt.Errorf("%w: 该任务没有成功的执行记录与当前节点配置匹配，请先创建新的成功备份", ErrRestoreRequiresNewBackup)
		}
		if strings.TrimSpace(latestBackup.BackupConfigFingerprint) == "" ||
			latestBackup.BackupConfigFingerprint != currentFingerprint {
			return fmt.Errorf("%w: 该任务没有成功的执行记录与当前恢复源、目标、节点配置匹配，请先创建新的成功备份", ErrRestoreRequiresNewBackup)
		}
		if isLegacyMutableRsyncTask(taskEntity) {
			if latestBackup.Status != model.TaskRunStatusSuccess ||
				latestBackup.BackupGenerationState != model.TaskRunGenerationStateVerified ||
				strings.TrimSpace(latestBackup.BackupCaptureLayout) == "" ||
				strings.TrimSpace(latestBackup.BackupCaptureManifest) == "" {
				return fmt.Errorf("%w: 最近一次备份尚未生成可恢复的 RSync 捕获证据，请先创建新的成功备份", ErrRestoreRequiresNewBackup)
			}
			capture, decodeErr := model.DecodeRsyncCaptureManifest(latestBackup.BackupCaptureManifest)
			captureRoot, rootDecodeErr := model.DecodeRsyncCaptureRootSidecar(latestBackup.BackupCaptureRoot, capture.Version)
			if decodeErr != nil ||
				rootDecodeErr != nil ||
				capture.Layout != latestBackup.BackupCaptureLayout ||
				capture.Root != captureRoot {
				return fmt.Errorf("%w: 最近一次备份的 RSync 捕获证据无效，请先创建新的成功备份", ErrRestoreRequiresNewBackup)
			}
			taskEntity.RsyncCaptureLayout = latestBackup.BackupCaptureLayout
			taskEntity.RsyncCaptureRoot = captureRoot
			taskEntity.RsyncCaptureManifest = latestBackup.BackupCaptureManifest
			taskEntity.RsyncCaptureGenerationID = latestBackup.ID
		} else if isLegacyMutableRcloneTask(taskEntity) {
			state := strings.TrimSpace(latestBackup.BackupGenerationState)
			if latestBackup.Status != model.TaskRunStatusSuccess ||
				(state != "" && state != model.TaskRunGenerationStateVerified) ||
				(state == "" && !allowEmptyRcloneGeneration) {
				return fmt.Errorf("%w: 最近一次 RClone 写入尝试未证明完成，请先创建新的成功备份", ErrRestoreRequiresNewBackup)
			}
			// Rclone has no source-side manifest. Binding the exact durable
			// run prevents a later mutable write from silently changing the
			// restore source between validation and reservation.
			taskEntity.RsyncCaptureGenerationID = latestBackup.ID
		}
		return nil
	})
	if err != nil {
		return model.Task{}, err
	}
	return taskEntity, nil
}

// TriggerRestore 触发备份恢复：将备份目标反向同步回源路径（或自定义路径）。
// 要求该任务至少有一次成功的执行记录，且恢复路径通过安全校验。
func (m *Manager) TriggerRestore(taskID uint, targetPath string) (uint, error) {
	if m.shuttingDown.Load() {
		return 0, fmt.Errorf("系统维护中，请稍候再试")
	}

	// 互斥检查：防止与同任务的备份/恢复并发执行
	launchCtx, ownership, claimed := m.claimPendingRunOwnership(taskID)
	if !claimed {
		return 0, fmt.Errorf("该任务正在执行中，请勿重复触发")
	}
	scheduled := false
	nodeIDForCleanup := uint(0)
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
			// 如果 restoreNodes 已注册但 goroutine 未启动，需要清理
			if nodeIDForCleanup > 0 {
				m.restoreNodes.Delete(nodeIDForCleanup)
			}
			m.pendingRuns.CompareAndDelete(taskID, ownership)
		}
	}()

	var taskEntity model.Task
	if err := m.db.Preload("Node").Preload("Node.SSHKey").Preload("Policy").First(&taskEntity, taskID).Error; err != nil {
		return 0, fmt.Errorf("任务不存在")
	}
	if taskEntity.ArchivedAt != nil {
		return 0, ErrTaskArchived
	}
	if taskEntity.ExecutorType == backupsource.ExecutorType {
		return 0, errComposedLegacyRestore
	}
	if !model.IsTaskRunNodeSnapshotAuthoritative(taskEntity.NodeID) {
		return 0, ErrNodeWriteStartLost
	}
	if m.afterTriggerRestoreLoad != nil {
		m.afterTriggerRestoreLoad()
	}

	validatedTask, err := m.loadRestoreTaskWithProvenance(launchCtx, taskID)
	if err != nil {
		return 0, err
	}
	taskEntity = validatedTask

	// 仅支持文件级同步执行器的恢复
	switch taskEntity.ExecutorType {
	case "rsync", "restic", "rclone":
	default:
		return 0, fmt.Errorf("该执行器类型（%s）不支持备份恢复", taskEntity.ExecutorType)
	}

	// 确定恢复目标路径
	restoreTo := strings.TrimSpace(targetPath)
	if restoreTo == "" && databaseOnlyWriter(taskEntity) {
		return 0, fmt.Errorf("仅数据库备份需要指定独立的文件交付目录，不会自动导入数据库")
	}
	if restoreTo == "" {
		restoreTo = taskEntity.RsyncSource // 默认恢复到原始源路径
	}
	if err := validateRestorePath(restoreTo); err != nil {
		return 0, err
	}
	// Register before the durable reservation so a concurrent Cancel can abort
	// the reservation itself; registering only before goroutine launch still
	// leaves a committed-pending window.
	restoreTask := taskEntity
	restoreTask.RsyncSource = taskEntity.RsyncTarget // 备份目的地作为源
	restoreTask.RsyncTarget = restoreTo              // 恢复到目标路径
	execCtx, cancel := m.newRunContext(launchCtx, computeExecTimeout(restoreTask))
	ownership.addCancel(cancel)
	if err := launchCtx.Err(); err != nil {
		return 0, err
	}
	if err := execCtx.Err(); err != nil {
		return 0, err
	}

	// 恢复是破坏性操作，需要节点级互斥（比备份的策略级互斥更严格）。
	// nodeLock keeps the compatibility markers atomic in this process; the
	// caller-owned DB transaction below is the durable cross-process boundary.
	nLock := m.nodeLock(taskEntity.NodeID)
	nLock.Lock()
	if m.isNodeRestoring(taskEntity.NodeID) {
		nLock.Unlock()
		return 0, fmt.Errorf("同节点已有恢复任务正在运行，请稍候再试")
	}
	conflicted, err := m.hasNodeConflictForRestore(taskEntity)
	if err != nil {
		nLock.Unlock()
		return 0, err
	}
	if conflicted {
		nLock.Unlock()
		return 0, fmt.Errorf("同节点有任务正在运行，请稍候再试")
	}
	requestedRun := model.TaskRun{
		TaskID:            taskID,
		TriggerType:       "restore",
		Status:            model.TaskRunStatusPending,
		BackupSourceRunID: validatedTask.RsyncCaptureGenerationID,
	}
	run, err := m.reserveTaskRun(execCtx, taskEntity.NodeID, requestedRun)
	if err != nil {
		nLock.Unlock()
		if errors.Is(err, ErrNodeWriteConflict) {
			return 0, fmt.Errorf("同节点有恢复任务正在运行，请稍候再试: %w", err)
		}
		if errors.Is(err, ErrNodeWriteUnavailable) {
			return 0, fmt.Errorf("节点写入协调暂不可用，请稍候再试: %w", err)
		}
		return 0, fmt.Errorf("创建恢复执行记录失败: %w", err)
	}
	// Register only after the durable pending run commits. A rejected admission
	// therefore leaves neither a TaskRun nor an in-memory restore marker.
	m.restoreNodes.Store(taskEntity.NodeID, taskID)
	nodeIDForCleanup = taskEntity.NodeID
	nLock.Unlock()

	// Replace the reservation-only audit context with the exact durable TaskRun
	// binding before any credential or remote operation can begin.
	execCtx = m.withTaskCredentialAuditContext(execCtx, restoreTask, run.ID, "restore", map[string]any{
		"operation": "restore_task",
	})
	if !m.handoffPendingRunAdmission(ownership) {
		if run.ID != 0 {
			if cancelErr := m.cancelTaskRunBeforeExecutorWithOwnership(taskID, run.ID, "恢复任务已取消", ownership); cancelErr != nil &&
				!errors.Is(cancelErr, errTaskRunCASLost) && !errors.Is(cancelErr, gorm.ErrRecordNotFound) {
				logger.Module("task").Warn().Uint("task_id", taskID).Uint("task_run_id", run.ID).
					Err(cancelErr).Msg("关闭期间放弃恢复执行记录失败")
			}
		}
		return 0, fmt.Errorf("系统维护中，请稍候再试")
	}
	scheduled = true
	go func() {
		defer m.taskWG.Done()
		m.runRestoreTaskWithContext(taskID, run.ID, restoreTask, execCtx, ownership, ownership.cancel)
	}()
	return run.ID, nil
}

// validateRestorePath 校验恢复路径的安全性。
func validateRestorePath(path string) error {
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("恢复路径必须是绝对路径")
	}
	if strings.Contains(path, "..") {
		return fmt.Errorf("恢复路径不允许包含 '..'")
	}
	if strings.ContainsAny(path, ";|&$`\\\"'(){}[]<>!#~*?\n\r") {
		return fmt.Errorf("恢复路径包含非法字符")
	}
	forbidden := []string{"/", "/etc", "/usr", "/bin", "/sbin", "/boot"}
	cleanPath := strings.TrimRight(path, "/")
	if cleanPath == "" {
		cleanPath = "/"
	}
	for _, dir := range forbidden {
		if cleanPath == dir {
			return fmt.Errorf("禁止恢复到系统目录: %s", dir)
		}
	}
	return nil
}

func (m *Manager) Cancel(taskID uint) error {
	return m.cancelForActor(taskID, 0)
}

func (m *Manager) CancelForActor(taskID, userID uint) error {
	if userID == 0 {
		return ErrManualBackupForbidden
	}
	return m.cancelForActor(taskID, userID)
}

func lockCancellationOwner(tx *gorm.DB, taskID, userID uint) error {
	var entity model.Task
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&entity, taskID).Error; err != nil {
		return ErrManualBackupAdmissionUnavailable
	}
	return authorizeOperatorTaskTx(tx, entity, userID)
}

func (m *Manager) cancelForActor(taskID, userID uint) error {
	barrier := &taskCancelTriggerBarrier{}
	existing, loaded := m.pendingRuns.LoadOrStore(taskID, barrier)
	if loaded {
		if _, canceling := existing.(*taskCancelTriggerBarrier); canceling {
			return errTaskCancelInProgress
		}
		ownership, owned := existing.(*pendingRunOwnership)
		if !owned {
			return errTaskCancelInProgress
		}
		ownership.beginCancellationPersistence()
		defer ownership.markCancellationPersistenceSettled()
		if err := m.cancelLiveOwnedTask(taskID, userID, false); err != nil {
			if !errors.Is(err, errTaskCancelInProgress) {
				return err
			}
			// The runner may have released its process-local ownership
			// between LoadOrStore and the signal. Reconcile the durable row
			// instead of reporting a spurious in-progress result to the
			// explicit caller; an active foreign owner still fences here.
			if _, reconcileErr := m.reconcileOrphanTaskRuns(taskID, userID, true); reconcileErr != nil {
				return reconcileErr
			}
		} else if err := m.cancelQueuedCronOccurrences(context.Background(), taskID, userID, "任务已取消，定时执行已取消"); err != nil {
			return err
		}
		if drillRunID, handedOff := ownership.handedOffDrillRunID(); handedOff {
			terminal, err := m.drillRunTerminal(drillRunID)
			if err != nil {
				logger.Module("task").Error().Err(err).Uint("task_id", taskID).Uint("task_run_id", drillRunID).
					Msg("验证恢复演练启动补偿终态失败")
				return errTaskCancelUnavailable
			}
			if !terminal {
				return errTaskCancelConflict
			}
			if ownership.claimDrillRecoveryCleanup(drillRunID) {
				m.chainRunner.Delete(taskID)
				m.pendingRuns.CompareAndDelete(taskID, ownership)
			}
		}
		return nil
	}

	// A legacy/direct runner may have registered only in chainRunner. Preserve
	// that live-owner path even though the barrier won pendingRuns.
	if _, owned := m.chainRunner.Load(taskID); owned {
		defer m.pendingRuns.CompareAndDelete(taskID, barrier)
		if err := m.cancelLiveOwnedTask(taskID, userID, true); err != nil {
			return err
		}
		return m.cancelQueuedCronOccurrences(context.Background(), taskID, userID, "任务已取消，定时执行已取消")
	}
	defer m.pendingRuns.CompareAndDelete(taskID, barrier)
	status, err := m.reconcileOrphanTaskRuns(taskID, userID, true)
	if err != nil {
		return err
	}
	m.logDispatcher.Dispatch(taskID, nil, "warn", "已取消任务的待执行或活动请求", status)
	return nil
}

func (m *Manager) cancelLiveOwnedTask(taskID, userID uint, signalBeforeRead bool) (resultErr error) {
	// Context cancellation cannot be rolled back. Hold the authority locks only
	// through the signal, then finish the signaled run outside the transaction.
	var signalCommitErr error
	defer func() {
		if signalCommitErr != nil {
			resultErr = errors.Join(resultErr, signalCommitErr)
		}
	}()
	signal := func() error {
		if userID == 0 {
			return m.cancelTaskRunOwner(taskID)
		}
		sent := false
		err := m.db.Transaction(func(tx *gorm.DB) error {
			if err := lockCancellationOwner(tx, taskID, userID); err != nil {
				return err
			}
			if err := m.cancelTaskRunOwner(taskID); err != nil {
				return err
			}
			sent = true
			return nil
		})
		if sent && err != nil {
			signalCommitErr = errTaskCancelUnavailable
			return nil
		}
		if err != nil && !errors.Is(err, ErrManualBackupForbidden) && !errors.Is(err, errTaskCancelConflict) && !errors.Is(err, errTaskCancelInProgress) {
			return errTaskCancelUnavailable
		}
		return err
	}
	if signalBeforeRead {
		if err := signal(); err != nil {
			return err
		}
	}
	var taskEntity model.Task
	if err := m.db.First(&taskEntity, taskID).Error; err != nil {
		return err
	}
	// Preserve the established pre-signal snapshot read for direct runners,
	// then immediately use the locked running-owner terminal boundary. The
	// boundary re-reads Task/TaskRun after this signal, so a retrying snapshot
	// cannot overwrite an entry transaction that committed in the gap.
	if !signalBeforeRead {
		if err := signal(); err != nil {
			return err
		}
	}

	// A runner that already crossed durable entry owns the only safe
	// Task/TaskRun terminalization boundary. It re-reads both rows under locks
	// and publishes no failure effects.
	if canceled, err := m.cancelOwnedRunningTask(taskID, "任务已取消"); err != nil {
		return err
	} else if canceled {
		if _, err := m.cancelDrillTaskRuns(taskID, "任务已取消"); err != nil {
			return err
		}
		m.logDispatcher.Dispatch(taskID, nil, "warn", "任务已取消", string(StatusCanceled))
		return nil
	}
	if m.providerStartedForTask(taskID) {
		// The runner crossed the provider boundary before cancellation won.
		// Its cancellation path remains the sole terminal owner.
		return nil
	}

	// Pending/retrying rows are handled by the same locked orphan transaction
	// before the compatibility fallback below. This closes a second entry race
	// without restoring any stale whole Task row.
	if _, err := m.reconcileOrphanTaskRuns(taskID, 0, false); err == nil {
		return nil
	} else if !errors.Is(err, errTaskCancelUnsupported) {
		return err
	}
	retryCursorMode := model.TaskRunCronCursorModeLegacy
	if ParseStatus(taskEntity.Status) == StatusRetrying &&
		strings.TrimSpace(taskEntity.CronSpec) != "" {
		var modeErr error
		retryCursorMode, modeErr = m.retryScheduleMode(context.Background(), taskID)
		if modeErr != nil {
			return modeErr
		}
	}

	switch ParseStatus(taskEntity.Status) {
	case StatusPending, StatusRetrying:
		if _, err := m.cancelDrillTaskRuns(taskID, "任务已取消"); err != nil {
			return err
		}
		canceledRuns, err := m.cancelPendingTaskRuns(taskID, "任务已取消")
		if err != nil {
			return err
		}
		if canceledRuns == 0 && ParseStatus(taskEntity.Status) == StatusPending {
			m.logDispatcher.Dispatch(taskID, nil, "warn", "任务取消请求已发送", taskEntity.Status)
			return nil
		}
		taskUpdates := map[string]interface{}{"last_error": "任务已取消"}
		legacyReanchor := false
		if strings.TrimSpace(taskEntity.CronSpec) == "" ||
			!taskEntity.Enabled || taskEntity.ArchivedAt != nil {
			taskUpdates["next_run_at"] = nil
		} else if ParseStatus(taskEntity.Status) == StatusRetrying &&
			retryCursorMode != model.TaskRunCronCursorModeRegularV1 {
			next := cronutil.Next(taskEntity.CronSpec)
			taskUpdates["next_run_at"] = next
			legacyReanchor = next != nil
		}
		if err := m.updateStatus(&taskEntity, StatusCanceled, taskUpdates); err != nil {
			return err
		}
		if legacyReanchor {
			if err := m.SyncSchedule(taskEntity); err != nil {
				return fmt.Errorf("reconcile legacy retry schedule after cancellation: %w", err)
			}
		}
		m.logDispatcher.Dispatch(taskID, nil, "warn", "任务已取消", taskEntity.Status)
		return nil
	case StatusRunning:
		// The helper may have lost a concurrent terminal winner. Never
		// overwrite that winner from this stale read.
		if canceled, err := m.cancelOwnedRunningTask(taskID, "任务已取消"); err != nil {
			return err
		} else if canceled {
			return nil
		}
		m.logDispatcher.Dispatch(taskID, nil, "warn", "任务已取消，正在终止执行进程", taskEntity.Status)
		return nil
	default:
		if _, err := m.cancelDrillTaskRuns(taskID, "任务已取消"); err != nil {
			return err
		}
		if _, err := m.cancelPendingTaskRuns(taskID, "任务已取消"); err != nil {
			return err
		}
		m.logDispatcher.Dispatch(taskID, nil, "warn", "任务已取消", taskEntity.Status)
		return nil
	}
}

// Without a local owner, settle the queue under the same Task lock used by
// reservation. Live owners already signal their runner and clear the queue once.
func (m *Manager) reconcileOrphanTaskRuns(taskID, userID uint, cancelQueue bool) (string, error) {
	finishedAt := time.Now().UTC()
	activeStatuses := model.TaskRunActiveStatuses()
	observedTaskStatus := ""
	legacyReanchor := false
	err := m.db.Transaction(func(tx *gorm.DB) error {
		var taskEntity model.Task
		result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", taskID).Limit(1).Find(&taskEntity)
		if result.Error != nil {
			logger.Module("task").Error().Err(result.Error).Uint("task_id", taskID).Msg("加载待取消任务失败")
			return errTaskCancelUnavailable
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if userID != 0 {
			if err := authorizeOperatorTaskTx(tx, taskEntity, userID); err != nil {
				return err
			}
		}
		observedTaskStatus = taskEntity.Status
		if !model.IsTaskRunNodeSnapshotAuthoritative(taskEntity.NodeID) {
			return errTaskCancelConflict
		}

		var runs []model.TaskRun
		if err := tx.Where("task_id = ? AND node_id_snapshot = ? AND status IN ?", taskID, taskEntity.NodeID, activeStatuses).
			Order("id ASC").Find(&runs).Error; err != nil {
			logger.Module("task").Error().Err(err).Uint("task_id", taskID).Msg("加载待取消执行记录失败")
			return errTaskCancelUnavailable
		}
		for i := range runs {
			run := &runs[i]
			if owner := strings.TrimSpace(run.ExecutionOwnerID); owner != "" &&
				owner != m.executionOwnerID &&
				(run.ExecutionLeaseUntil == nil || run.ExecutionLeaseUntil.After(finishedAt)) {
				return errTaskCancelConflict
			}
		}

		taskStatus := TaskStatus(taskEntity.Status)
		taskIsActive := taskStatus == StatusPending || taskStatus == StatusRunning || taskStatus == StatusRetrying
		retryCursorMode := model.TaskRunCronCursorModeLegacy
		if taskStatus == StatusRetrying && strings.TrimSpace(taskEntity.CronSpec) != "" {
			var modeErr error
			retryCursorMode, modeErr = model.LatestTaskRetryEffectCronCursorModeTx(tx, taskID)
			if modeErr != nil {
				return modeErr
			}
		}
		taskIsTerminal := taskStatus == StatusSuccess || taskStatus == StatusFailed || taskStatus == StatusCanceled ||
			taskStatus == StatusWarning || taskStatus == StatusSkipped
		if cancelQueue {
			count, err := cancelQueuedCronRowsTx(tx, taskID, "已取消排队的定时执行")
			if err != nil {
				return err
			}
			if count > 0 && len(runs) == 0 && (taskStatus == StatusPending || taskIsTerminal) {
				// A queued intent does not prove ownership of an active run on
				// another or unknown node. Roll back if any such run exists.
				var active model.TaskRun
				check := tx.Select("id").Where("task_id = ? AND status IN ?", taskID, activeStatuses).Limit(1).Find(&active)
				if check.Error != nil {
					return check.Error
				}
				if check.RowsAffected != 0 {
					return errTaskCancelConflict
				}
				return nil
			}
		}
		if taskIsActive && len(runs) == 0 {
			if taskStatus == StatusRetrying {
				var retryEffects int64
				if err := tx.Model(&model.TaskRunEffect{}).
					Where(`effect_type = ? AND status <> ? AND task_run_id IN
						(SELECT id FROM task_runs WHERE task_id = ? AND
							lower(COALESCE(trigger_type, '')) NOT IN ?)`,
						model.TaskRunEffectTypeRetry, model.TaskRunEffectStatusSucceeded,
						taskID, []string{"drill", "restore"}).
					Count(&retryEffects).Error; err != nil {
					return errTaskCancelUnavailable
				}
				if retryEffects > 0 {
					taskUpdates := map[string]interface{}{
						"status":     string(StatusCanceled),
						"last_error": "任务已取消",
					}
					if strings.TrimSpace(taskEntity.CronSpec) == "" ||
						!taskEntity.Enabled || taskEntity.ArchivedAt != nil {
						taskUpdates["next_run_at"] = nil
					} else if retryCursorMode != model.TaskRunCronCursorModeRegularV1 {
						next := cronutil.Next(taskEntity.CronSpec)
						taskUpdates["next_run_at"] = next
						legacyReanchor = next != nil
					}
					updated := tx.Model(&model.Task{}).
						Where("id = ? AND status = ?", taskID, taskEntity.Status).
						Updates(taskUpdates)
					if updated.Error != nil || updated.RowsAffected != 1 {
						return errTaskCancelUnavailable
					}
					observedTaskStatus = string(StatusCanceled)
					return updateCacheWriter(tx, taskEntity, 0, taskUpdates)
				}
			}
			if !cancelQueue {
				// Only a signaled local owner without a durable run may use
				// the compatibility fallback. Never bypass a lease or CAS conflict.
				return errTaskCancelUnsupported
			}
			return errTaskCancelConflict
		}
		if !taskIsActive && (!taskIsTerminal || len(runs) == 0) {
			return errTaskCancelUnsupported
		}

		for i := range runs {
			run := &runs[i]
			if run.TriggerType == "drill" {
				won, err := cancelOneDrillRunTx(tx, taskID, run.ID, taskEntity.NodeID, "任务已取消", finishedAt)
				if err != nil {
					logger.Module("task").Error().Err(err).Uint("task_id", taskID).Uint("task_run_id", run.ID).Msg("取消孤立恢复演练失败")
					return errTaskCancelUnavailable
				}
				if !won {
					return errTaskCancelConflict
				}
				continue
			}
			markNoStart := false
			if run.Status == model.TaskRunStatusPending {
				var markErr error
				markNoStart, markErr = rcloneNoStartStateForRunTx(tx, run)
				if markErr != nil {
					return errTaskCancelUnavailable
				}
			}
			durationMs := int64(0)
			if run.StartedAt != nil {
				durationMs = finishedAt.Sub(run.StartedAt.UTC()).Milliseconds()
				if durationMs < 0 {
					durationMs = 0
				}
			}
			updates := map[string]any{
				"status":                model.TaskRunStatusCanceled,
				"finished_at":           &finishedAt,
				"duration_ms":           durationMs,
				"last_error":            "任务已取消",
				"execution_owner_id":    "",
				"execution_lease_until": nil,
			}
			if run.Status == model.TaskRunStatusPending {
				updates["started_at"] = nil
				updates["duration_ms"] = int64(0)
			}
			if markNoStart {
				updates["backup_generation_state"] = model.TaskRunGenerationStateNoStart
			}
			updated := tx.Model(&model.TaskRun{}).
				Where(`id = ? AND task_id = ? AND node_id_snapshot = ? AND status = ? AND
					(execution_owner_id = '' OR execution_owner_id = ? OR
						execution_lease_until IS NULL OR execution_lease_until <= ?)`,
					run.ID, taskID, taskEntity.NodeID, run.Status, m.executionOwnerID, finishedAt).
				Updates(updates)
			if updated.Error != nil {
				logger.Module("task").Error().Err(updated.Error).Uint("task_id", taskID).Uint("task_run_id", run.ID).Msg("取消孤立执行记录失败")
				return errTaskCancelUnavailable
			}
			if updated.RowsAffected != 1 {
				return errTaskCancelConflict
			}
			if err := completeBatchCommandEvidenceTx(tx, *run, StatusCanceled, taskRunTerminalOptions{}, finishedAt); err != nil {
				logger.Module("task").Error().Err(err).Uint("task_id", taskID).Uint("task_run_id", run.ID).Msg("关闭孤立命令证据失败")
				return errTaskCancelUnavailable
			}
		}

		if !taskIsActive {
			return nil
		}
		taskUpdates := map[string]any{
			"status":     string(StatusCanceled),
			"last_error": "任务已取消",
		}
		if strings.TrimSpace(taskEntity.CronSpec) == "" ||
			!taskEntity.Enabled || taskEntity.ArchivedAt != nil {
			taskUpdates["next_run_at"] = nil
		} else if taskStatus == StatusRetrying &&
			retryCursorMode != model.TaskRunCronCursorModeRegularV1 {
			next := cronutil.Next(taskEntity.CronSpec)
			taskUpdates["next_run_at"] = next
			legacyReanchor = next != nil
		}
		updated := tx.Model(&model.Task{}).
			Where("id = ? AND node_id = ? AND status = ?", taskID, taskEntity.NodeID, taskEntity.Status).
			Updates(taskUpdates)
		if updated.Error != nil {
			logger.Module("task").Error().Err(updated.Error).Uint("task_id", taskID).Msg("取消任务聚合状态失败")
			return errTaskCancelUnavailable
		}
		if updated.RowsAffected != 1 {
			return errTaskCancelConflict
		}
		if err := discardPriorCacheWriter(tx, taskEntity); err != nil {
			return err
		}
		return updateCacheWriter(tx, taskEntity, 0, taskUpdates)
	})
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) &&
		!errors.Is(err, errTaskCancelConflict) && !errors.Is(err, errTaskCancelUnavailable) &&
		!errors.Is(err, errTaskCancelUnsupported) && !errors.Is(err, ErrManualBackupForbidden) {
		logger.Module("task").Error().Err(err).Uint("task_id", taskID).Msg("取消任务事务失败")
		err = errTaskCancelUnavailable
	}
	if err == nil && legacyReanchor {
		if scheduleErr := m.SyncSchedule(model.Task{ID: taskID}); scheduleErr != nil {
			return observedTaskStatus, fmt.Errorf("reconcile legacy retry schedule after cancellation: %w", scheduleErr)
		}
	}
	return observedTaskStatus, err
}

func (m *Manager) cancelTaskRunOwner(taskID uint) error {
	owned := false
	if value, ok := m.pendingRuns.Load(taskID); ok {
		if ownership, ok := value.(*pendingRunOwnership); ok {
			if !ownership.requestUserCancel() {
				return errTaskCancelConflict
			}
			owned = true
		}
	}
	if cancel, ok := m.chainRunner.Load(taskID); ok {
		cancel()
		owned = true
	}
	if !owned {
		return errTaskCancelInProgress
	}
	return nil
}

func (m *Manager) cancelPendingTaskRuns(taskID uint, message string) (int64, error) {
	canceledAt := time.Now().UTC()
	message = sanitizeTaskLastError(message)
	var canceled int64
	err := m.db.Transaction(func(tx *gorm.DB) error {
		var taskEntity model.Task
		taskResult := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", taskID).Limit(1).Find(&taskEntity)
		if taskResult.Error != nil {
			return taskResult.Error
		}
		if taskResult.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		var runs []model.TaskRun
		result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where(`task_id = ?
				AND node_id_snapshot > ?
				AND node_id_snapshot = (SELECT node_id FROM tasks WHERE tasks.id = task_runs.task_id)
				AND status = ?`, taskID, model.TaskRunNodeIDLegacyUnknown, model.TaskRunStatusPending).
			Find(&runs)
		if result.Error != nil {
			return result.Error
		}
		for i := range runs {
			run := &runs[i]
			markNoStart, markErr := rcloneNoStartStateForRunTx(tx, run)
			if markErr != nil {
				return markErr
			}
			updates := map[string]interface{}{
				"status":                model.TaskRunStatusCanceled,
				"started_at":            nil,
				"finished_at":           &canceledAt,
				"duration_ms":           int64(0),
				"last_error":            message,
				"execution_owner_id":    "",
				"execution_lease_until": nil,
			}
			if markNoStart {
				updates["backup_generation_state"] = model.TaskRunGenerationStateNoStart
			}
			result = tx.Model(&model.TaskRun{}).
				Where("id = ? AND status = ?", run.ID, model.TaskRunStatusPending).
				Updates(updates)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return errTaskRunCASLost
			}
			if err := completeBatchCommandEvidenceTx(tx, *run, StatusCanceled, taskRunTerminalOptions{}, canceledAt); err != nil {
				return err
			}
			canceled++
		}
		return nil
	})
	return canceled, err
}

func (m *Manager) cancelOneDrillRun(
	taskID uint,
	drillRunID uint,
	message string,
	canceledAt time.Time,
) (bool, error) {
	canceledAt = canceledAt.UTC()
	message = sanitizeTaskLastError(message)
	won := false
	err := m.db.Transaction(func(tx *gorm.DB) error {
		var err error
		won, err = cancelOneDrillRunTx(tx, taskID, drillRunID, 0, message, canceledAt)
		return err
	})
	return won, err
}

func cancelOneDrillRunTx(
	tx *gorm.DB,
	taskID uint,
	drillRunID uint,
	expectedNodeID uint,
	message string,
	canceledAt time.Time,
) (bool, error) {
	var run model.TaskRun
	query := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND task_id = ? AND trigger_type = ? AND status IN ?",
			drillRunID, taskID, "drill", model.TaskRunActiveStatuses())
	if model.IsTaskRunNodeSnapshotAuthoritative(expectedNodeID) {
		query = query.Where("node_id_snapshot = ?", expectedNodeID)
	}
	result := query.Limit(1).Find(&run)
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		return false, nil
	}

	var evidence model.RestoreDrillEvidence
	evidenceResult := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("task_run_id = ? AND task_id = ?", drillRunID, taskID).Limit(1).Find(&evidence)
	if evidenceResult.Error != nil {
		return false, evidenceResult.Error
	}
	evidenceExists := evidenceResult.RowsAffected == 1
	if evidenceExists && evidence.Status != model.TaskRunStatusPending && evidence.Status != model.TaskRunStatusRunning {
		return false, fmt.Errorf("active restore drill has terminal evidence")
	}
	if run.Status != model.TaskRunStatusPending && !evidenceExists {
		return false, fmt.Errorf("active restore drill evidence is unavailable")
	}

	durationMs := int64(0)
	startedAt := run.StartedAt
	if run.Status != model.TaskRunStatusPending {
		if startedAt == nil {
			if run.Status != model.TaskRunStatusRetrying {
				return false, fmt.Errorf("active restore drill task run has no start time")
			}
		} else {
			durationMs = drillDurationMs(startedAt.UTC(), canceledAt)
		}
	} else {
		startedAt = nil
	}

	runQuery := tx.Model(&model.TaskRun{}).
		Where("id = ? AND task_id = ? AND trigger_type = ? AND status = ?",
			run.ID, taskID, "drill", run.Status)
	if model.IsTaskRunNodeSnapshotAuthoritative(expectedNodeID) {
		runQuery = runQuery.Where("node_id_snapshot = ?", expectedNodeID)
	}
	runResult := runQuery.Updates(map[string]interface{}{
		"status":                model.TaskRunStatusCanceled,
		"started_at":            startedAt,
		"finished_at":           &canceledAt,
		"duration_ms":           durationMs,
		"last_error":            message,
		"execution_owner_id":    "",
		"execution_lease_until": nil,
	})
	if runResult.Error != nil {
		return false, runResult.Error
	}
	if runResult.RowsAffected != 1 {
		return false, nil
	}

	if evidenceExists {
		updates := map[string]interface{}{
			"status":               model.TaskRunStatusCanceled,
			"failed_step":          "",
			"confidence_eligible":  false,
			"finished_at":          &canceledAt,
			"duration_ms":          durationMs,
			"recovery_owner_id":    "",
			"recovery_lease_until": nil,
			"updated_at":           canceledAt,
		}
		if run.Status == model.TaskRunStatusPending {
			updates["started_at"] = nil
		}
		addDrillCanceledPhase(updates, evidence, message, canceledAt)
		updatedEvidence := tx.Model(&model.RestoreDrillEvidence{}).
			Where("id = ? AND task_run_id = ? AND task_id = ? AND status = ?",
				evidence.ID, drillRunID, taskID, evidence.Status).
			Updates(updates)
		if updatedEvidence.Error != nil {
			return false, updatedEvidence.Error
		}
		if updatedEvidence.RowsAffected != 1 {
			return false, fmt.Errorf("restore drill evidence cancellation transition lost")
		}
	}
	return true, nil
}

func (m *Manager) cancelDrillTaskRuns(taskID uint, message string) (int64, error) {
	var runs []model.TaskRun
	if err := m.db.Select("id").
		Where("task_id = ? AND trigger_type = ? AND status IN ?", taskID, "drill", model.TaskRunActiveStatuses()).
		Order("id ASC").Find(&runs).Error; err != nil {
		return 0, err
	}
	canceledAt := time.Now().UTC()
	canceled := int64(0)
	for i := range runs {
		won, err := m.cancelOneDrillRun(taskID, runs[i].ID, message, canceledAt)
		if err != nil {
			return canceled, err
		}
		if won {
			canceled++
		}
	}
	return canceled, nil
}

func (m *Manager) hasCancelableActiveRun(taskEntity model.Task) (bool, error) {
	if _, ok := m.pendingRuns.Load(taskEntity.ID); ok {
		return true, nil
	}
	if _, ok := m.chainRunner.Load(taskEntity.ID); ok {
		return true, nil
	}
	var activeRunCount int64
	if err := m.db.Model(&model.TaskRun{}).Where("task_id = ? AND status IN ?", taskEntity.ID, model.TaskRunActiveStatuses()).Count(&activeRunCount).Error; err != nil {
		return false, err
	}
	if activeRunCount > 0 || ParseStatus(taskEntity.Status) == StatusRunning || ParseStatus(taskEntity.Status) == StatusRetrying {
		return true, nil
	}
	var retryEffects int64
	if err := m.db.Model(&model.TaskRunEffect{}).Where(`effect_type = ? AND status <> ? AND task_run_id IN (SELECT id FROM task_runs WHERE task_id = ?)`, model.TaskRunEffectTypeRetry, model.TaskRunEffectStatusSucceeded, taskEntity.ID).Count(&retryEffects).Error; err != nil {
		return false, err
	}
	return retryEffects > 0, nil
}

// Pause atomically disables scheduling and cancels queued occurrences.
func (m *Manager) Pause(taskID uint, cancelRunning bool) error {
	return m.pauseForActor(taskID, cancelRunning, 0)
}

func (m *Manager) PauseForActor(taskID uint, cancelRunning bool, userID uint) error {
	if userID == 0 {
		return ErrManualBackupForbidden
	}
	return m.pauseForActor(taskID, cancelRunning, userID)
}

func (m *Manager) pauseForActor(taskID uint, cancelRunning bool, userID uint) error {
	var taskEntity model.Task
	err := m.db.Transaction(func(tx *gorm.DB) error {
		result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", taskID).Limit(1).Find(&taskEntity)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if userID != 0 {
			if err := authorizeOperatorTaskTx(tx, taskEntity, userID); err != nil {
				return err
			}
		}
		updates := map[string]interface{}{"enabled": false, "skip_next": false, "next_run_at": nil}
		// Old retrying aggregates may have no run or durable retry effect.
		if ParseStatus(taskEntity.Status) == StatusRetrying {
			var active int64
			if err := tx.Model(&model.TaskRun{}).Where("task_id = ? AND status IN ?", taskID, model.TaskRunActiveStatuses()).Count(&active).Error; err != nil {
				return err
			}
			if active == 0 {
				var retryEffects int64
				if err := tx.Model(&model.TaskRunEffect{}).Where(`effect_type = ? AND status <> ? AND task_run_id IN (SELECT id FROM task_runs WHERE task_id = ?)`, model.TaskRunEffectTypeRetry, model.TaskRunEffectStatusSucceeded, taskID).Count(&retryEffects).Error; err != nil {
					return err
				}
				if retryEffects == 0 {
					updates["status"] = string(StatusCanceled)
					updates["last_error"] = "任务已暂停"
					taskEntity.Status = string(StatusCanceled)
				}
			}
		}
		if err := tx.Model(&model.Task{}).Where("id = ?", taskID).Updates(updates).Error; err != nil {
			return err
		}
		if err := updateCacheWriter(tx, taskEntity, 0, updates); err != nil {
			return err
		}
		return cancelQueuedCronOccurrencesTx(tx, taskID, "任务已暂停，定时执行已取消")
	})
	if err != nil {
		return err
	}
	m.RemoveSchedule(taskID)
	if cancelRunning {
		// Read the paused aggregate and the exact active runs observed for this
		// cancellation attempt. A pending aggregate can outlive its queued run.
		if err := m.db.First(&taskEntity, taskID).Error; err != nil {
			return &pauseCancellationError{category: ErrPauseCancellationUnavailable, cause: err}
		}
		var observed []model.TaskRun
		if err := m.db.Select("id").Where("task_id = ? AND status IN ?", taskID, model.TaskRunActiveStatuses()).Find(&observed).Error; err != nil {
			return &pauseCancellationError{category: ErrPauseCancellationUnavailable, cause: err}
		}
		active, activeErr := m.hasCancelableActiveRun(taskEntity)
		if activeErr == nil && active {
			activeErr = m.cancelForActor(taskID, userID)
		}
		if activeErr != nil {
			// A terminal winner can settle between preflight and Cancel.
			if errors.Is(activeErr, errTaskCancelUnsupported) || errors.Is(activeErr, errTaskCancelConflict) {
				var current model.Task
				var activeCount, settledCount, retryEffects int64
				barrier := &taskCancelTriggerBarrier{}
				_, pending := m.pendingRuns.LoadOrStore(taskID, barrier)
				if !pending {
					defer m.pendingRuns.CompareAndDelete(taskID, barrier)
				}
				_, chain := m.chainRunner.Load(taskID)
				ids := make([]uint, 0, len(observed))
				for _, run := range observed {
					ids = append(ids, run.ID)
				}
				if !pending && !chain && m.db.First(&current, taskID).Error == nil && !current.Enabled &&
					m.db.Model(&model.TaskRun{}).Where("task_id = ? AND status IN ?", taskID, model.TaskRunActiveStatuses()).Count(&activeCount).Error == nil && activeCount == 0 &&
					m.db.Model(&model.TaskRunEffect{}).Where(`effect_type = ? AND status <> ? AND task_run_id IN (SELECT id FROM task_runs WHERE task_id = ?)`, model.TaskRunEffectTypeRetry, model.TaskRunEffectStatusSucceeded, taskID).Count(&retryEffects).Error == nil && retryEffects == 0 {
					if model.IsTerminalTaskRunStatus(current.Status) {
						return nil
					}
					if ParseStatus(current.Status) == StatusPending && len(ids) > 0 &&
						m.db.Model(&model.TaskRun{}).Where("task_id = ? AND id IN ? AND status IN ?", taskID, ids, []string{model.TaskRunStatusSuccess, model.TaskRunStatusFailed, model.TaskRunStatusCanceled, model.TaskRunStatusWarning, model.TaskRunStatusSkipped}).Count(&settledCount).Error == nil && settledCount == int64(len(ids)) {
						return nil
					}
				}
			}
			m.logDispatcher.Dispatch(taskID, nil, "warn", "任务已暂停，但取消当前运行未完成", taskEntity.Status)
			if errors.Is(activeErr, errTaskCancelConflict) || errors.Is(activeErr, errTaskCancelInProgress) || errors.Is(activeErr, errTaskRunNotOwner) {
				return &pauseCancellationError{category: ErrPauseCancellationConflict, cause: activeErr}
			}
			return &pauseCancellationError{category: ErrPauseCancellationUnavailable, cause: activeErr}
		}
	}
	m.logDispatcher.Dispatch(taskID, nil, "info", "任务已暂停", taskEntity.Status)
	return nil
}

func authorizeOperatorTaskTx(tx *gorm.DB, taskEntity model.Task, userID uint) error {
	allowed, err := model.TaskNodesOwned(tx, taskEntity, userID, true)
	if err != nil {
		return fmt.Errorf("%w: query owner: %w", ErrManualBackupAdmissionUnavailable, err)
	}
	if !allowed {
		return ErrManualBackupForbidden
	}
	return nil
}

// ResumeForActor authorizes and commits enablement against one locked task.
func (m *Manager) ResumeForActor(taskID, userID uint) error {
	if userID == 0 {
		return ErrManualBackupForbidden
	}
	var seed model.Task
	if err := m.db.First(&seed, taskID).Error; err != nil {
		return fmt.Errorf("任务不存在")
	}
	allowed, err := model.TaskNodesOwned(m.db, seed, userID, false)
	if err != nil {
		return fmt.Errorf("%w: query owner: %w", ErrManualBackupAdmissionUnavailable, err)
	}
	if !allowed {
		return ErrManualBackupForbidden
	}
	if seed.ExecutorType == backupsource.ExecutorType {
		if err := m.requireComposedActivation(seed); err != nil {
			return err
		}
	}
	var taskEntity model.Task
	changed := false
	err = m.db.Transaction(func(tx *gorm.DB) error {
		result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", taskID).Limit(1).Find(&taskEntity)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if err := authorizeOperatorTaskTx(tx, taskEntity, userID); err != nil {
			return err
		}
		if taskEntity.ArchivedAt != nil {
			return ErrTaskArchived
		}
		if TaskRevision(taskEntity) != TaskRevision(seed) {
			return ErrTaskRevisionConflict
		}
		if taskEntity.Enabled {
			return nil
		}
		if err := tx.Model(&model.Task{}).Where("id = ?", taskID).Update("enabled", true).Error; err != nil {
			return err
		}
		taskEntity.Enabled = true
		changed = true
		return nil
	})
	if err != nil || !changed {
		return err
	}
	if taskEntity.CronSpec != "" {
		if err := m.SyncSchedule(taskEntity); err != nil {
			return err
		}
	}
	m.logDispatcher.Dispatch(taskID, nil, "info", "任务已恢复", taskEntity.Status)
	return nil
}

// SetSkipNextForActor checks the same locked row it updates.
func (m *Manager) SetSkipNextForActor(taskID, userID uint) error {
	if userID == 0 {
		return ErrManualBackupForbidden
	}
	var taskEntity model.Task
	changed := false
	err := m.db.Transaction(func(tx *gorm.DB) error {
		result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", taskID).Limit(1).Find(&taskEntity)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if err := authorizeOperatorTaskTx(tx, taskEntity, userID); err != nil {
			return err
		}
		if taskEntity.CronSpec == "" {
			return fmt.Errorf("仅定时任务支持跳过下次执行")
		}
		if !taskEntity.Enabled {
			return fmt.Errorf("任务已暂停，无需跳过")
		}
		if taskEntity.SkipNext {
			return nil
		}
		if err := tx.Model(&model.Task{}).Where("id = ?", taskID).Update("skip_next", true).Error; err != nil {
			return err
		}
		changed = true
		return nil
	})
	if err == nil && changed {
		m.logDispatcher.Dispatch(taskID, nil, "info", "已设置跳过下次执行", taskEntity.Status)
	}
	return err
}

// Resume 恢复任务调度。
func (m *Manager) Resume(taskID uint) error {
	var taskEntity model.Task
	if err := m.db.First(&taskEntity, taskID).Error; err != nil {
		return fmt.Errorf("任务不存在")
	}
	if taskEntity.ArchivedAt != nil {
		return ErrTaskArchived
	}
	if taskEntity.ExecutorType == backupsource.ExecutorType {
		if err := m.requireComposedActivation(taskEntity); err != nil {
			return err
		}
	}
	if taskEntity.Enabled {
		return nil // 幂等
	}

	updates := map[string]interface{}{
		"enabled": true,
	}
	if err := m.db.Model(&taskEntity).Updates(updates).Error; err != nil {
		return err
	}
	taskEntity.Enabled = true

	if taskEntity.CronSpec != "" {
		if err := m.SyncSchedule(taskEntity); err != nil {
			return err
		}
	}

	m.logDispatcher.Dispatch(taskID, nil, "info", "任务已恢复", taskEntity.Status)
	return nil
}

// SetSkipNext 设置跳过下次 cron 执行。
func (m *Manager) SetSkipNext(taskID uint) error {
	var taskEntity model.Task
	if err := m.db.First(&taskEntity, taskID).Error; err != nil {
		return fmt.Errorf("任务不存在")
	}
	if taskEntity.CronSpec == "" {
		return fmt.Errorf("仅定时任务支持跳过下次执行")
	}
	if !taskEntity.Enabled {
		return fmt.Errorf("任务已暂停，无需跳过")
	}
	if taskEntity.SkipNext {
		return nil // 幂等
	}
	if err := m.db.Model(&taskEntity).Update("skip_next", true).Error; err != nil {
		return err
	}
	m.logDispatcher.Dispatch(taskID, nil, "info", "已设置跳过下次执行", taskEntity.Status)
	return nil
}

func (m *Manager) StopAccepting() {
	m.sealTaskAdmission()
}

// Run owns bounded recovery sweeps for process-lost ordinary runs, durable
// terminal effects, and restore drills. It is intentionally independent from
// DrillAvailable so a deployment without drill transport still converges rows
// left by an earlier process.
func (m *Manager) Run(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, runCancel := context.WithCancel(ctx)
	runDone := make(chan struct{})
	m.managerRunMu.Lock()
	if m.shuttingDown.Load() || m.managerRunCancel != nil {
		m.managerRunMu.Unlock()
		runCancel()
		return
	}
	m.managerRunCancel = runCancel
	m.managerRunDone = runDone
	m.managerRunMu.Unlock()
	defer func() {
		runCancel()
		m.managerRunMu.Lock()
		if m.managerRunDone == runDone {
			m.managerRunCancel = nil
			m.managerRunDone = nil
		}
		close(runDone)
		m.managerRunMu.Unlock()
	}()
	ctx = runCtx

	if err := m.reconcileExpiredOrdinaryRuns(ctx); err != nil {
		if ctx.Err() == nil {
			logger.Module("task").Warn().Err(err).Msg("普通任务启动对账失败")
		}
	}
	if err := m.reconcileMissingRetryEffects(ctx); err != nil && ctx.Err() == nil {
		logger.Module("task").Warn().Err(err).Msg("缺失重试副作用启动对账失败")
	}
	if err := m.drainReadyTaskRunEffects(ctx); err != nil && ctx.Err() == nil {
		logger.Module("task").Warn().Err(err).Msg("任务终态副作用启动投递失败")
	}
	if err := m.reconcilePendingDurableRuns(ctx); err != nil && ctx.Err() == nil {
		logger.Module("task").Warn().Err(err).Msg("持久化待执行任务启动对账失败")
	}
	if err := m.reconcileSchedules(ctx); err != nil && ctx.Err() == nil {
		logger.Module("task").Warn().Err(err).Msg("任务调度启动对账失败")
	}
	if err := m.drainCronOccurrences(ctx); err != nil && ctx.Err() == nil {
		logger.Module("task").Warn().Err(err).Msg("持久化定时意图启动投递失败")
	}
	if err := m.reconcileExpiredDrills(ctx); err != nil {
		m.drillRecoveryBlocked.Store(true)
		if ctx.Err() == nil {
			logger.Module("task").Warn().Err(err).Msg("恢复演练启动对账失败")
		}
	} else {
		m.drillRecoveryBlocked.Store(false)
	}

	interval := m.drillRecoveryInterval
	if interval <= 0 {
		interval = defaultDrillRecoveryInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := m.reconcileExpiredOrdinaryRuns(ctx); err != nil && ctx.Err() == nil {
				logger.Module("task").Warn().Err(err).Msg("普通任务周期对账失败")
			}
			if err := m.reconcileMissingRetryEffects(ctx); err != nil && ctx.Err() == nil {
				logger.Module("task").Warn().Err(err).Msg("缺失重试副作用周期对账失败")
			}
			if err := m.drainReadyTaskRunEffects(ctx); err != nil && ctx.Err() == nil {
				logger.Module("task").Warn().Err(err).Msg("任务终态副作用周期投递失败")
			}
			if err := m.reconcilePendingDurableRuns(ctx); err != nil && ctx.Err() == nil {
				logger.Module("task").Warn().Err(err).Msg("持久化待执行任务周期对账失败")
			}
			if err := m.drainCronOccurrences(ctx); err != nil && ctx.Err() == nil {
				logger.Module("task").Warn().Err(err).Msg("持久化定时意图周期投递失败")
			}
			if err := m.reconcileSchedules(ctx); err != nil && ctx.Err() == nil {
				logger.Module("task").Warn().Err(err).Msg("任务调度周期对账失败")
			}
			if err := m.reconcileExpiredDrills(ctx); err != nil {
				m.drillRecoveryBlocked.Store(true)
				if ctx.Err() == nil {
					logger.Module("task").Warn().Err(err).Msg("恢复演练周期对账失败")
				}
			} else {
				m.drillRecoveryBlocked.Store(false)
			}
		}
	}
}

// markPendingRunsForShutdown changes only the cancellation intent. The runner
// still owns the durable pending-row transition and will release, rather than
// terminalize, any run that has not entered executor admission.
func (m *Manager) markPendingRunsForShutdown() {
	if m == nil {
		return
	}
	m.pendingRuns.Range(func(_, value interface{}) bool {
		if ownership, ok := value.(*pendingRunOwnership); ok {
			ownership.cancelForShutdown()
		}
		return true
	})
}

func (m *Manager) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	// Seal the same boundary used by every claim and worker handoff before
	// signaling owners. This makes the later taskWG.Wait race-free while the
	// cancellation signal still reaches callers blocked in admission I/O.
	m.sealTaskAdmission()
	m.markPendingRunsForShutdown()
	if m.chainRunner != nil {
		m.chainRunner.CancelAll()
	}

	m.managerRunMu.Lock()
	runCancel := m.managerRunCancel
	runDone := m.managerRunDone
	m.managerRunMu.Unlock()
	if runCancel != nil {
		runCancel()
	}
	if runDone != nil {
		select {
		case <-runDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := m.waitPendingRunAdmissions(ctx); err != nil {
		return err
	}

	if err := m.stopDrillLoop(ctx); err != nil {
		return err
	}
	taskDone := make(chan struct{})
	go func() {
		m.taskWG.Wait()
		close(taskDone)
	}()

	select {
	case <-taskDone:
	case <-ctx.Done():
		return ctx.Err()
	}

	if err := m.logDispatcher.Stop(ctx); err != nil {
		return err
	}
	if err := m.sampleWriter.Stop(ctx); err != nil {
		return err
	}
	if m.rootCancel != nil {
		m.rootCancel()
	}
	return nil
}

// dispatchDrillFailure 在恢复演练失败时向 automation.Dispatcher 派发事件。
func (m *Manager) dispatchDrillFailure(policyID, taskRunID uint) {
	if m.autoDispatcher == nil {
		return
	}
	_ = m.autoDispatcher.Dispatch(context.Background(), automation.Event{
		Type: automation.EventDrillFailed,
		Context: map[string]interface{}{
			"policy_id":   policyID,
			"task_run_id": taskRunID,
		},
	})
}

// cleanupExpiredTaskRuns removes TaskRun records older than the effective
// retention setting while retaining the minimum capture evidence needed by
// restore admission. Candidate selection and dependent cleanup run in one
// transaction. The task rows are locked before the candidate predicate is
// evaluated again so a concurrent reservation and cleanup have one serialized
// answer about whether a source run is still referenced.
func (m *Manager) cleanupExpiredTaskRuns() {
	if m == nil || m.db == nil {
		return
	}

	m.taskRunCleanupMu.Lock()
	defer m.taskRunCleanupMu.Unlock()

	now := time.Now().UTC()
	if !m.lastTaskRunCleanupAt.IsZero() && now.Sub(m.lastTaskRunCleanupAt) < defaultSampleCleanupInterval {
		return
	}

	retentionDays, err := resolveRetentionDays(m.settingsSvc, "retention.task_run_days", m.taskRunRetentionDays)
	if err != nil {
		logger.Module("task").Warn().Str("setting", "retention.task_run_days").Msg("任务执行记录保留设置不可用，本轮跳过清理")
		return
	}
	if retentionDays <= 0 {
		return
	}

	cutoff := now.AddDate(0, 0, -retentionDays)
	for {
		deleted, err := m.cleanupExpiredTaskRunBatch(cutoff)
		if err != nil {
			logger.Module("task").Warn().Err(err).Msg("清理过期执行记录失败")
			return
		}
		if deleted == 0 {
			break
		}
	}
	m.lastTaskRunCleanupAt = now
}

func expiredTaskRunCleanupQuery(tx *gorm.DB, cutoff time.Time) *gorm.DB {
	if tx.Migrator().HasTable(&model.DatabaseBackupRepair{}) || tx.Migrator().HasTable("schema_migrations") {
		tx = tx.Where("NOT EXISTS (SELECT 1 FROM database_backup_repairs AS old_copy WHERE old_copy.run_id = task_runs.id)")
		if tx.Migrator().HasTable(&model.DatabaseBackupArtifact{}) || tx.Migrator().HasTable("schema_migrations") {
			tx = tx.Where("NOT EXISTS (SELECT 1 FROM database_backup_artifacts AS artifact WHERE artifact.run_id = task_runs.id)")
		}
	}
	return tx.Model(&model.TaskRun{}).
		Where("task_runs.created_at < ? AND task_runs.status NOT IN ?", cutoff, model.TaskRunActiveStatuses()).
		Where("NOT EXISTS (SELECT 1 FROM task_run_effects AS effect WHERE effect.task_run_id = task_runs.id AND effect.status <> ?)", model.TaskRunEffectStatusSucceeded).
		// Unresolved mutable generations are never deletion candidates: they
		// are the durable operator hold after a crash or unknown remote result.
		// For known states, an older generation is removable only after a
		// newer ordinary generation reaches a terminal status.
		Where(`(
			(
				TRIM(COALESCE(task_runs.backup_generation_state, '')) = ''
				AND NOT (
					EXISTS (
						SELECT 1
						FROM tasks AS mutable_rclone_task
						WHERE mutable_rclone_task.id = task_runs.task_id
							AND lower(trim(mutable_rclone_task.executor_type)) = 'rclone'
					)
					AND NOT EXISTS (
						SELECT 1
						FROM task_runs AS newer_rclone
						WHERE newer_rclone.task_id = task_runs.task_id
							AND newer_rclone.node_id_snapshot = task_runs.node_id_snapshot
							AND lower(COALESCE(newer_rclone.trigger_type, '')) NOT IN ?
							AND TRIM(COALESCE(newer_rclone.backup_generation_state, '')) <> ?
							AND newer_rclone.id > task_runs.id
					)
				)
			)
			OR (
				TRIM(COALESCE(task_runs.backup_generation_state, '')) NOT IN ?
				AND EXISTS (
					SELECT 1
					FROM task_runs AS newer_generation
					WHERE newer_generation.task_id = task_runs.task_id
						AND newer_generation.node_id_snapshot = task_runs.node_id_snapshot
						AND lower(COALESCE(newer_generation.trigger_type, '')) NOT IN ?
						AND TRIM(COALESCE(newer_generation.backup_generation_state, '')) <> ''
						AND TRIM(COALESCE(newer_generation.backup_generation_state, '')) <> ?
						AND newer_generation.status IN ?
						AND newer_generation.id > task_runs.id
				)
			)
		)`,
			[]string{"restore", "drill"}, model.TaskRunGenerationStateNoStart,
			[]string{model.TaskRunGenerationStateWriting, model.TaskRunGenerationStateUnknown},
			[]string{"restore", "drill"}, model.TaskRunGenerationStateNoStart,
			model.TaskRunTerminalStatuses()).
		// A task can move to a different remote while another task still has
		// an older completion for its original remote. Keep the latest actual
		// generation of each immutable Rclone resource as invalidation evidence.
		// Reservation IDs do not order writes: a pre-hook can delay an earlier
		// reservation. The keyed writing hold is released in the terminal
		// transaction, after finished_at is captured. Equal or missing finish
		// times cannot establish a later generation; no_start and ambiguous
		// states are not proof of a later write.
		Where(`(
			TRIM(COALESCE(task_runs.resource_key, '')) = ''
			OR lower(trim(COALESCE(task_runs.executor_type_snapshot, ''))) <> ?
			OR lower(trim(COALESCE(task_runs.trigger_type, ''))) IN ?
			OR TRIM(COALESCE(task_runs.backup_generation_state, '')) = ?
			OR EXISTS (
				SELECT 1 FROM task_runs AS later_resource_generation
				WHERE later_resource_generation.resource_key = task_runs.resource_key
					AND lower(trim(COALESCE(later_resource_generation.trigger_type, ''))) NOT IN ?
					AND TRIM(COALESCE(later_resource_generation.backup_generation_state, '')) IN ?
					AND later_resource_generation.status IN ?
					AND later_resource_generation.finished_at > task_runs.finished_at
			)
		)`, model.TaskRunResourceProviderRclone, []string{"restore", "drill", "migration"},
			model.TaskRunGenerationStateNoStart, []string{"restore", "drill", "migration"},
			[]string{model.TaskRunGenerationStateVerified, model.TaskRunGenerationStateDirty}, model.TaskRunTerminalStatuses()).
		// A restore run may still need the capture represented by this row.
		// Keep the source for every durable binding, including terminal
		// historical restore rows; it becomes eligible once that binding is
		// itself removed.
		Where(`NOT EXISTS (
			SELECT 1
			FROM task_runs AS source_reference
			WHERE source_reference.backup_source_run_id = task_runs.id
		)`).
		// A RecoveryPoint producer reference keeps the TaskRun and all
		// dependent history attached to its consumer, regardless of point
		// state or retention metadata.
		Where(`NOT EXISTS (
			SELECT 1
			FROM recovery_points AS point_reference
			WHERE point_reference.producing_task_run_id = task_runs.id
		)`).
		// Drill evidence is retained only for active recovery work. Terminal
		// drill provenance is intentionally not a retention dependency here.
		Where(`NOT EXISTS (
			SELECT 1
			FROM restore_drill_evidences AS drill_evidence
			WHERE drill_evidence.source_task_run_id = task_runs.id
				AND (
					drill_evidence.status IN ?
					OR EXISTS (
						SELECT 1
						FROM task_runs AS drill_run
						WHERE drill_run.id = drill_evidence.task_run_id
							AND lower(drill_run.trigger_type) = ?
							AND drill_run.status IN ?
					)
				)
		)`, model.TaskRunActiveStatuses(), "drill", model.TaskRunActiveStatuses())
}

func (m *Manager) cleanupExpiredTaskRunBatch(cutoff time.Time) (int64, error) {
	var deleted int64
	err := m.db.Transaction(func(tx *gorm.DB) error {
		var candidateIDs []uint
		if err := expiredTaskRunCleanupQuery(tx, cutoff).
			Select("task_runs.id").
			Order("task_runs.id").
			Limit(defaultSampleCleanupBatchSize).
			Pluck("task_runs.id", &candidateIDs).Error; err != nil {
			return err
		}
		if len(candidateIDs) == 0 {
			return nil
		}

		var taskIDs []uint
		if err := tx.Model(&model.TaskRun{}).
			Where("id IN ?", candidateIDs).
			Distinct().
			Order("task_id").
			Pluck("task_id", &taskIDs).Error; err != nil {
			return err
		}
		if err := gormrepo.LockTaskIDsForUpdate(tx, taskIDs); err != nil {
			return err
		}

		// Re-evaluate under the same task-row locks used by reservation and
		// terminal transitions. Restricting to locked tasks prevents deleting a
		// run whose task was not part of this batch.
		candidateIDs = candidateIDs[:0]
		if err := expiredTaskRunCleanupQuery(tx, cutoff).
			Where("task_runs.task_id IN ?", taskIDs).
			Select("task_runs.id").
			Order("task_runs.id").
			Limit(defaultSampleCleanupBatchSize).
			Pluck("task_runs.id", &candidateIDs).Error; err != nil {
			return err
		}
		if len(candidateIDs) == 0 {
			return nil
		}

		// Copy only source identities needed by surviving consumers before the
		// run and its source rows are deleted. Multiple runs can share a sample's
		// start time, so the sample keeps the union across cleanup batches.
		if err := tx.Exec(`INSERT INTO alert_source_nodes (alert_id, node_id)
			SELECT DISTINCT alerts.id, source.node_id
			FROM alerts JOIN task_run_source_nodes AS source ON source.run_id = alerts.task_run_id
			WHERE alerts.task_run_id IN ?
			ON CONFLICT (alert_id, node_id) DO NOTHING`, candidateIDs).Error; err != nil {
			return err
		}
		if err := tx.Exec(`INSERT INTO traffic_sample_source_nodes (sample_id, node_id)
			SELECT DISTINCT sample.id, source.node_id
			FROM task_traffic_samples AS sample
			JOIN task_runs AS run ON run.task_id = sample.task_id AND run.started_at = sample.run_started_at
			JOIN task_run_source_nodes AS source ON source.run_id = run.id
			WHERE run.id IN ?
			ON CONFLICT (sample_id, node_id) DO NOTHING`, candidateIDs).Error; err != nil {
			return err
		}

		if err := tx.Where("task_run_id IN ?", candidateIDs).Delete(&model.TaskLog{}).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.Alert{}).
			Where("task_run_id IN ?", candidateIDs).
			Update("task_run_id", nil).Error; err != nil {
			return err
		}
		result := tx.Where("id IN ?", candidateIDs).Delete(&model.TaskRun{})
		if result.Error != nil {
			return result.Error
		}
		deleted = result.RowsAffected
		return nil
	})
	return deleted, err
}
