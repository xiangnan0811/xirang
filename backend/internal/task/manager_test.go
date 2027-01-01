package task

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/anomaly"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/credentialaudit"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/sshutil"
	taskexec "xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/scheduler"

	"github.com/mattn/go-sqlite3"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type stubExecutorFactory struct {
	executor taskexec.Executor
}

func shutdownManagerOnCleanup(t *testing.T, manager *Manager) {
	t.Helper()
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("shutdown task manager: %v", err)
		}
	})
}

func (f stubExecutorFactory) Resolve(_ string) taskexec.Executor {
	return f.executor
}

func (f stubExecutorFactory) ResolveRsyncBackupCapture(_ *taskexec.RsyncBackupCapture) taskexec.Executor {
	return f.executor
}

type nodeWriteAdmissionFake struct {
	mu                  sync.Mutex
	calls               int
	nodeIDs             []uint
	taskRunCountsAtCall []int64
	errs                []error
	admitEntered        chan struct{}
	admitRelease        <-chan struct{}
	admitEnteredOnce    sync.Once
	startCalls          int
	startRunIDs         []uint
	startNodeIDs        []uint
	startErrs           []error
	startEntered        chan struct{}
	startRelease        <-chan struct{}
	startEnteredOnce    sync.Once
	drillCalls          int
	drillSourceNodeIDs  []uint
	drillSandboxNodeIDs []uint
	drillErrs           []error
	drillStartCalls     int
	drillStartRunIDs    []uint
	drillStartNodeIDs   []uint
	drillStartErrs      []error
}

func (admission *nodeWriteAdmissionFake) AdmitTaskTx(ctx context.Context, tx *gorm.DB, nodeID uint) error {
	admission.mu.Lock()
	var taskRunCount int64
	if err := tx.Model(&model.TaskRun{}).Count(&taskRunCount).Error; err != nil {
		admission.mu.Unlock()
		return err
	}
	admission.calls++
	admission.nodeIDs = append(admission.nodeIDs, nodeID)
	admission.taskRunCountsAtCall = append(admission.taskRunCountsAtCall, taskRunCount)
	var admitErr error
	if len(admission.errs) > 0 {
		admitErr = admission.errs[0]
		admission.errs = admission.errs[1:]
	}
	admitEntered := admission.admitEntered
	admitRelease := admission.admitRelease
	admission.mu.Unlock()
	if admitEntered != nil {
		admission.admitEnteredOnce.Do(func() { close(admitEntered) })
	}
	if admitRelease != nil {
		<-admitRelease
	}
	if admitErr != nil {
		return admitErr
	}
	return ctx.Err()
}

func (admission *nodeWriteAdmissionFake) snapshot() (int, []uint, []int64) {
	admission.mu.Lock()
	defer admission.mu.Unlock()
	return admission.calls, append([]uint(nil), admission.nodeIDs...), append([]int64(nil), admission.taskRunCountsAtCall...)
}

func (admission *nodeWriteAdmissionFake) EnterTaskExecutionTx(
	ctx context.Context,
	tx *gorm.DB,
	runID uint,
	nodeID uint,
	startedAt time.Time,
) error {
	admission.mu.Lock()
	admission.startCalls++
	admission.startRunIDs = append(admission.startRunIDs, runID)
	admission.startNodeIDs = append(admission.startNodeIDs, nodeID)
	var startErr error
	if len(admission.startErrs) > 0 {
		startErr = admission.startErrs[0]
		admission.startErrs = admission.startErrs[1:]
	}
	startEntered := admission.startEntered
	startRelease := admission.startRelease
	admission.mu.Unlock()
	if startErr != nil {
		return startErr
	}
	if startEntered != nil {
		admission.startEnteredOnce.Do(func() { close(startEntered) })
	}
	if startRelease != nil {
		<-startRelease
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	result := tx.Model(&model.TaskRun{}).
		Where("id = ? AND node_id_snapshot = ? AND status = ?", runID, nodeID, "pending").
		Updates(map[string]interface{}{"status": "running", "started_at": &startedAt})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrNodeWriteStartLost
	}
	return nil
}

func (admission *nodeWriteAdmissionFake) AdmitDrillTx(
	ctx context.Context,
	_ *gorm.DB,
	sourceNodeID uint,
	sandboxNodeID uint,
) error {
	admission.mu.Lock()
	admission.drillCalls++
	admission.drillSourceNodeIDs = append(admission.drillSourceNodeIDs, sourceNodeID)
	admission.drillSandboxNodeIDs = append(admission.drillSandboxNodeIDs, sandboxNodeID)
	var admitErr error
	if len(admission.drillErrs) > 0 {
		admitErr = admission.drillErrs[0]
		admission.drillErrs = admission.drillErrs[1:]
	}
	admission.mu.Unlock()
	if admitErr != nil {
		return admitErr
	}
	return ctx.Err()
}

func (admission *nodeWriteAdmissionFake) EnterDrillExecutionTx(
	ctx context.Context,
	tx *gorm.DB,
	runID uint,
	sandboxNodeID uint,
	startedAt time.Time,
) error {
	admission.mu.Lock()
	admission.drillStartCalls++
	admission.drillStartRunIDs = append(admission.drillStartRunIDs, runID)
	admission.drillStartNodeIDs = append(admission.drillStartNodeIDs, sandboxNodeID)
	var startErr error
	if len(admission.drillStartErrs) > 0 {
		startErr = admission.drillStartErrs[0]
		admission.drillStartErrs = admission.drillStartErrs[1:]
	}
	admission.mu.Unlock()
	if startErr != nil {
		return startErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	result := tx.Model(&model.TaskRun{}).
		Where("id = ? AND trigger_type = ? AND status = ?", runID, "drill", model.TaskRunStatusPending).
		Updates(map[string]interface{}{"status": model.TaskRunStatusRunning, "started_at": &startedAt})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrNodeWriteStartLost
	}
	return nil
}

func (admission *nodeWriteAdmissionFake) drillSnapshot() (int, []uint, []uint) {
	admission.mu.Lock()
	defer admission.mu.Unlock()
	return admission.drillCalls,
		append([]uint(nil), admission.drillSourceNodeIDs...),
		append([]uint(nil), admission.drillSandboxNodeIDs...)
}

func (admission *nodeWriteAdmissionFake) drillStartSnapshot() (int, []uint, []uint) {
	admission.mu.Lock()
	defer admission.mu.Unlock()
	return admission.drillStartCalls,
		append([]uint(nil), admission.drillStartRunIDs...),
		append([]uint(nil), admission.drillStartNodeIDs...)
}

type taskEntryCommitBarrierPool struct {
	*sql.DB
	armed      atomic.Bool
	commitOnce sync.Once
	committed  chan struct{}
	release    <-chan struct{}
}

func (pool *taskEntryCommitBarrierPool) BeginTx(ctx context.Context, options *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := pool.DB.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &taskEntryCommitBarrierTx{Tx: tx, pool: pool}, nil
}

type taskEntryCommitBarrierTx struct {
	*sql.Tx
	pool *taskEntryCommitBarrierPool
}

func (tx *taskEntryCommitBarrierTx) Commit() error {
	err := tx.Tx.Commit()
	if err == nil && tx.pool.armed.CompareAndSwap(true, false) {
		tx.pool.commitOnce.Do(func() { close(tx.pool.committed) })
		<-tx.pool.release
	}
	return err
}

// taskEntryDeadlineContext lets the no-executor timeout boundary be released
// only after the executor-entry transaction has durably committed.
type taskEntryDeadlineContext struct {
	done chan struct{}
	once sync.Once
}

func newTaskEntryDeadlineContext() *taskEntryDeadlineContext {
	return &taskEntryDeadlineContext{done: make(chan struct{})}
}

func (ctx *taskEntryDeadlineContext) Deadline() (time.Time, bool) {
	return time.Time{}, false
}

func (ctx *taskEntryDeadlineContext) Done() <-chan struct{} {
	return ctx.done
}

func (ctx *taskEntryDeadlineContext) Err() error {
	select {
	case <-ctx.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (*taskEntryDeadlineContext) Value(any) any {
	return nil
}

func (ctx *taskEntryDeadlineContext) Expire() {
	ctx.once.Do(func() { close(ctx.done) })
}

func (admission *nodeWriteAdmissionFake) startSnapshot() (int, []uint, []uint) {
	admission.mu.Lock()
	defer admission.mu.Unlock()
	return admission.startCalls, append([]uint(nil), admission.startRunIDs...), append([]uint(nil), admission.startNodeIDs...)
}

type successExecutor struct {
	calls int32
}

func (e *successExecutor) Run(_ context.Context, _ model.Task, _ taskexec.LogFunc, _ taskexec.ProgressFunc) (int, error) {
	atomic.AddInt32(&e.calls, 1)
	return 0, nil
}

func (e *successExecutor) Calls() int {
	return int(atomic.LoadInt32(&e.calls))
}

type blockingExecutor struct {
	calls    int32
	started  chan struct{}
	release  chan struct{}
	startMux sync.Once
}

func newBlockingExecutor() *blockingExecutor {
	return &blockingExecutor{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (e *blockingExecutor) Run(ctx context.Context, _ model.Task, _ taskexec.LogFunc, _ taskexec.ProgressFunc) (int, error) {
	atomic.AddInt32(&e.calls, 1)
	e.startMux.Do(func() {
		close(e.started)
	})

	select {
	case <-e.release:
		return 0, nil
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

type sampleExecutor struct {
	samples []taskexec.ProgressSample
	called  int32
}

type contextAuditExecutor struct{}

func (e *contextAuditExecutor) Run(ctx context.Context, task model.Task, _ taskexec.LogFunc, _ taskexec.ProgressFunc) (int, error) {
	return 0, credentialaudit.WriteRuntime(ctx, credentialaudit.Event{
		Action:           "task.credential.use",
		Purpose:          sshutil.PurposeTaskBackup,
		CredentialKind:   "ssh_key",
		CredentialSource: "ssh_key_id=42",
		SSHKeyID:         credentialaudit.PtrUint(42),
		NodeID:           credentialaudit.PtrUint(task.NodeID),
		Outcome:          credentialaudit.OutcomeSuccess,
		Metadata: map[string]any{
			"stage":   "test_boundary",
			"command": "FAKE_COMMAND_FOR_TEST_ONLY",
		},
	})
}

func (e *sampleExecutor) Run(_ context.Context, _ model.Task, _ taskexec.LogFunc, progressf taskexec.ProgressFunc) (int, error) {
	atomic.AddInt32(&e.called, 1)
	for _, sample := range e.samples {
		progressf(sample)
	}
	return 0, nil
}

func (e *blockingExecutor) Calls() int {
	return int(atomic.LoadInt32(&e.calls))
}

func openManagerTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	// Use a per-test file-backed SQLite database. An in-memory database is
	// tied to its physical connection; a canceled query can retire that
	// connection, after which database/sql may open a fresh empty database for
	// a post-shutdown assertion. Keep one connection to serialize manager
	// workers and test reads; _busy_timeout remains a contention fallback.
	dsn := fmt.Sprintf("file:%s/manager.db?_busy_timeout=5000&_txlock=immediate&_loc=UTC", t.TempDir())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		NowFunc: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("获取底层连接失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.SSHKey{}, &model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.TaskCronOccurrence{}, &model.BackupCompletion{}, &model.TaskRunEffect{}, &model.RestoreDrillEvidence{}, &model.CredentialAuditEvent{}, &model.TaskLog{}, &model.Alert{}, &model.RecoveryPoint{}, &model.Integration{}, &model.BatchCommand{}, &model.BatchCommandDispatch{}, &model.BatchCommandRunEvidence{}); err != nil {
		t.Fatalf("初始化测试数据库表失败: %v", err)
	}
	if err := db.AutoMigrate(&model.TaskTrafficSample{}); err != nil {
		t.Fatalf("初始化采样表失败: %v", err)
	}
	createRetentionSourceTables(t, db)
	if err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_task_runs_resource_active_unique
		ON task_runs(resource_key)
		WHERE resource_key <> '' AND backup_generation_state IN ('writing', 'unknown')`).Error; err != nil {
		t.Fatalf("初始化可变目标唯一索引失败: %v", err)
	}
	return db
}

func openConcurrentManagerTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	dsn := fmt.Sprintf("file:%s/manager.db?_busy_timeout=5000&_txlock=immediate&_loc=UTC", t.TempDir())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		NowFunc: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		t.Fatalf("打开并发测试数据库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("获取并发测试底层连接失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.SSHKey{}, &model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.TaskCronOccurrence{}, &model.BackupCompletion{}, &model.TaskRunEffect{}, &model.RestoreDrillEvidence{}, &model.CredentialAuditEvent{}, &model.TaskLog{}, &model.Alert{}, &model.Integration{}, &model.RecoveryPoint{}, &model.TaskTrafficSample{}, &model.BatchCommand{}, &model.BatchCommandDispatch{}, &model.BatchCommandRunEvidence{}); err != nil {
		t.Fatalf("初始化并发测试数据表失败: %v", err)
	}
	createRetentionSourceTables(t, db)
	if err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_task_runs_resource_active_unique
		ON task_runs(resource_key)
		WHERE resource_key <> '' AND backup_generation_state IN ('writing', 'unknown')`).Error; err != nil {
		t.Fatalf("初始化并发可变目标唯一索引失败: %v", err)
	}
	return db
}

func createTestTaskRun(t *testing.T, db *gorm.DB, taskID uint, reason string) uint {
	t.Helper()
	run := model.TaskRun{
		TaskID:      taskID,
		TriggerType: reason,
		Status:      "pending",
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("创建测试执行记录失败: %v", err)
	}
	return run.ID
}
func createSuccessfulBackupTaskRun(t *testing.T, db *gorm.DB, taskID uint) uint {
	t.Helper()
	var task model.Task
	if err := db.Preload("Node").Preload("Policy").First(&task, taskID).Error; err != nil {
		t.Fatalf("加载成功备份任务失败: %v", err)
	}
	captureManifest, err := model.EncodeRsyncCaptureManifest(model.RsyncCaptureManifest{
		Version: 1, Layout: model.TaskRunCaptureLayoutDirectoryContents,
		Entries: []model.RsyncCaptureManifestEntry{{Path: "", Kind: "directory"}},
	})
	if err != nil {
		t.Fatalf("编码成功备份捕获证据失败: %v", err)
	}
	capture, err := model.DecodeRsyncCaptureManifest(captureManifest)
	if err != nil {
		t.Fatalf("解码成功备份捕获证据失败: %v", err)
	}
	captureRoot, err := model.EncodeRsyncCaptureRootSidecar(capture.Root)
	if err != nil {
		t.Fatalf("编码成功备份捕获根失败: %v", err)
	}
	run := model.TaskRun{
		TaskID:                  taskID,
		TriggerType:             "manual",
		Status:                  model.TaskRunStatusSuccess,
		BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task),
		BackupCaptureLayout:     model.TaskRunCaptureLayoutDirectoryContents,
		BackupCaptureRoot:       captureRoot,
		BackupCaptureManifest:   captureManifest,
		BackupGenerationState:   model.TaskRunGenerationStateVerified,
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("创建成功备份执行记录失败: %v", err)
	}
	return run.ID
}

func seedTaskForManagerTest(t *testing.T, db *gorm.DB) model.Task {
	t.Helper()
	source := t.TempDir()
	target := t.TempDir()
	node := model.Node{
		Name:     "node-manager-test",
		Host:     "",
		Port:     22,
		Username: "root",
		AuthType: "key",
	}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	taskEntity := model.Task{
		Name:         "task-manager-test",
		NodeID:       node.ID,
		ExecutorType: "rsync",
		Status:       string(StatusPending),
		RsyncSource:  source + "/",
		RsyncTarget:  target,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	return taskEntity
}

func TestRunTaskCleansUpLockEntries(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)

	taskEntity := seedTaskForManagerTest(t, db)
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	m.runTask(taskEntity.ID, runID, "manual", generateChainRunID())

	if exec.Calls() != 1 {
		t.Fatalf("期望执行器调用 1 次，实际: %d", exec.Calls())
	}

	// 任务执行完毕后，taskID 级别的锁应被清理以防止 sync.Map 无限增长
	if _, ok := m.locks.Load(taskEntity.ID); ok {
		t.Fatalf("期望任务锁条目已清理，实际仍保留")
	}
	// strategyLocks 和 nodeLocks 按 nodeID/policyID 存储，数量有上界，无需清理
	strategyKey := buildStrategyKey(taskEntity.NodeID, taskEntity.PolicyID)
	if _, ok := m.strategyLocks.Load(strategyKey); !ok {
		t.Fatalf("期望策略锁条目保留，实际已删除")
	}
}

func TestRunTaskRejectsNonAuthoritativeNodeSnapshotBeforeExecutor(t *testing.T) {
	for _, testCase := range []struct {
		name     string
		snapshot func(model.Task) uint
	}{
		{name: "legacy_unknown", snapshot: func(model.Task) uint { return model.TaskRunNodeIDLegacyUnknown }},
		{name: "mismatch", snapshot: func(taskEntity model.Task) uint { return taskEntity.NodeID + 1 }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			exec := &successExecutor{}
			manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			taskEntity := seedTaskForManagerTest(t, db)
			runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
			if err := db.Model(&model.TaskRun{}).Where("id = ?", runID).UpdateColumn("node_id_snapshot", testCase.snapshot(taskEntity)).Error; err != nil {
				t.Fatal(err)
			}

			manager.runTask(taskEntity.ID, runID, "manual", generateChainRunID())
			if exec.Calls() != 0 {
				t.Fatalf("non-authoritative TaskRun reached executor %d time(s)", exec.Calls())
			}
			var run model.TaskRun
			if err := db.First(&run, runID).Error; err != nil {
				t.Fatal(err)
			}
			if run.Status != model.TaskRunStatusFailed {
				t.Fatalf("non-authoritative TaskRun status=%q, want failed", run.Status)
			}
		})
	}
}

func TestRunTaskRejectsTaskRunOwnedByAnotherTaskBeforeExecutor(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	otherTask := model.Task{
		Name: "same-node-other-task", NodeID: taskEntity.NodeID, ExecutorType: "rsync", Status: string(StatusPending),
	}
	if err := db.Create(&otherTask).Error; err != nil {
		t.Fatal(err)
	}
	runID := createTestTaskRun(t, db, otherTask.ID, "manual")

	manager.runTask(taskEntity.ID, runID, "manual", generateChainRunID())
	if exec.Calls() != 0 {
		t.Fatalf("foreign TaskRun reached executor %d time(s)", exec.Calls())
	}
	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != model.TaskRunStatusFailed {
		t.Fatalf("foreign TaskRun status=%q, want failed", run.Status)
	}
}

func TestTriggerRegistersCancelOwnerBeforeReturning(t *testing.T) {
	t.Run("ordinary", func(t *testing.T) {
		db := openConcurrentManagerTestDB(t)
		exec := newBlockingExecutor()
		manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
		shutdownManagerOnCleanup(t, manager)
		taskEntity := seedTaskForManagerTest(t, db)

		previousProcs := runtime.GOMAXPROCS(1)
		runID, triggerErr := manager.TriggerManual(taskEntity.ID)
		_, registered := manager.chainRunner.Load(taskEntity.ID)
		runtime.GOMAXPROCS(previousProcs)

		if triggerErr != nil {
			t.Fatalf("trigger ordinary task: %v", triggerErr)
		}
		if cancelErr := manager.Cancel(taskEntity.ID); cancelErr != nil {
			t.Fatalf("cancel ordinary task after trigger: %v", cancelErr)
		}
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer shutdownCancel()
		if err := manager.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("shutdown ordinary task manager: %v", err)
		}
		if runID == 0 {
			t.Fatal("ordinary trigger returned zero TaskRun ID")
		}
		if !registered {
			t.Fatal("ordinary TriggerManual returned before its cancel owner was registered")
		}
	})

	t.Run("legacy_restore", func(t *testing.T) {
		db := openConcurrentManagerTestDB(t)
		restoreExecutor := &trackingRestoreExecutor{}
		manager := NewManager(db, stubExecutorFactory{executor: restoreExecutor}, nil, nil, nil, nil, 8, 90)
		shutdownManagerOnCleanup(t, manager)
		taskEntity := seedTaskForManagerTest(t, db)
		if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).
			Update("status", string(StatusSuccess)).Error; err != nil {
			t.Fatal(err)
		}
		taskEntity.Status = string(StatusSuccess)
		createSuccessfulBackupTaskRun(t, db, taskEntity.ID)
		// Hold the async runner at its context-aware semaphore so the test
		// observes the trigger-owned cancellation boundary, not a restore that
		// happened to finish before Cancel was called.
		for range cap(manager.semaphore) {
			manager.semaphore <- struct{}{}
		}
		defer func() {
			for range cap(manager.semaphore) {
				<-manager.semaphore
			}
		}()

		runID, triggerErr := manager.TriggerRestore(taskEntity.ID, "/tmp/restore-test")
		_, registered := manager.chainRunner.Load(taskEntity.ID)

		if triggerErr != nil {
			t.Fatalf("trigger legacy restore: %v", triggerErr)
		}
		cancelErr := manager.Cancel(taskEntity.ID)
		if cancelErr != nil && !registered {
			deadline := time.After(3 * time.Second)
			for {
				if _, ok := manager.chainRunner.Load(taskEntity.ID); ok {
					cancelErr = manager.Cancel(taskEntity.ID)
					break
				}
				select {
				case <-deadline:
					t.Fatal("legacy restore runner never registered its cancel owner for cleanup")
				case <-time.After(time.Millisecond):
				}
			}
		}
		if cancelErr != nil {
			t.Fatalf("cancel legacy restore after trigger: %v", cancelErr)
		}
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer shutdownCancel()
		if err := manager.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("shutdown legacy restore manager: %v", err)
		}
		if runID == 0 {
			t.Fatal("legacy restore trigger returned zero TaskRun ID")
		}
		if !registered {
			t.Fatal("legacy TriggerRestore returned before its cancel owner was registered")
		}
	})
}

func TestCancelAtPublicTriggerOwnerRegistrationPreventsScheduling(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		restore bool
	}{
		{name: "ordinary"},
		{name: "legacy_restore", restore: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db := openConcurrentManagerTestDB(t)
			ordinaryExecutor := &successExecutor{}
			restoreExecutor := &trackingRestoreExecutor{}
			factoryExecutor := taskexec.Executor(ordinaryExecutor)
			if testCase.restore {
				factoryExecutor = restoreExecutor
			}

			contextFactoryEntered := make(chan struct{})
			contextFactoryRelease := make(chan struct{})
			var factoryOnce sync.Once
			manager := NewManager(
				db,
				stubExecutorFactory{executor: factoryExecutor},
				nil,
				nil,
				nil,
				nil,
				8,
				90,
				WithRunContextFactory(func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
					factoryOnce.Do(func() { close(contextFactoryEntered) })
					<-contextFactoryRelease
					return context.WithCancel(parent)
				}),
			)
			shutdownManagerOnCleanup(t, manager)
			taskEntity := seedTaskForManagerTest(t, db)
			if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).
				Update("status", string(StatusSuccess)).Error; err != nil {
				t.Fatal(err)
			}
			createSuccessfulBackupTaskRun(t, db, taskEntity.ID)
			admission := &nodeWriteAdmissionFake{}
			manager.SetNodeWriteAdmission(admission)
			var precheckCalls atomic.Int32
			manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
				precheckCalls.Add(1)
				return nil
			}
			for range cap(manager.semaphore) {
				manager.semaphore <- struct{}{}
			}

			type triggerResult struct {
				runID uint
				err   error
			}
			resultCh := make(chan triggerResult, 1)
			go func() {
				var result triggerResult
				if testCase.restore {
					result.runID, result.err = manager.TriggerRestore(taskEntity.ID, "/tmp/public-owner-registration")
				} else {
					result.runID, result.err = manager.TriggerManual(taskEntity.ID)
				}
				resultCh <- result
			}()

			select {
			case <-contextFactoryEntered:
			case <-time.After(3 * time.Second):
				t.Fatal("public trigger did not reach the owner-registration boundary")
			}
			cancelErr := manager.Cancel(taskEntity.ID)
			close(contextFactoryRelease)
			var result triggerResult
			select {
			case result = <-resultCh:
			case <-time.After(3 * time.Second):
				t.Fatal("public trigger did not return after releasing owner registration")
			}

			if result.err == nil {
				_ = manager.Cancel(taskEntity.ID)
			}
			for range cap(manager.semaphore) {
				<-manager.semaphore
			}
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer shutdownCancel()
			shutdownErr := manager.Shutdown(shutdownCtx)

			if cancelErr != nil {
				t.Fatalf("Cancel at public owner registration: %v", cancelErr)
			}
			if !errors.Is(result.err, context.Canceled) || result.runID != 0 {
				t.Fatalf("canceled public trigger result run=%d error=%v, want zero/context canceled", result.runID, result.err)
			}
			if shutdownErr != nil {
				t.Fatalf("shutdown manager: %v", shutdownErr)
			}
			calls, _, _ := admission.snapshot()
			if calls != 0 {
				t.Fatalf("canceled public trigger reached durable admission %d time(s)", calls)
			}
			if ordinaryExecutor.Calls() != 0 {
				t.Fatalf("canceled public ordinary trigger reached executor %d time(s)", ordinaryExecutor.Calls())
			}
			if got := precheckCalls.Load(); got != 0 {
				t.Fatalf("canceled public legacy restore reached precheck %d time(s)", got)
			}
			if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
				t.Fatalf("canceled public legacy restore reached executor %d time(s)", got)
			}
			var activeRuns int64
			if err := db.Model(&model.TaskRun{}).
				Where("task_id = ? AND status IN ?", taskEntity.ID, []string{"pending", "running"}).
				Count(&activeRuns).Error; err != nil {
				t.Fatal(err)
			}
			if activeRuns != 0 {
				t.Fatalf("canceled public trigger left %d active TaskRun(s)", activeRuns)
			}
			var finalTask model.Task
			if err := db.First(&finalTask, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			if finalTask.Status != string(StatusSuccess) {
				t.Fatalf("canceled public trigger changed prior terminal Task status=%q", finalTask.Status)
			}
		})
	}
}

func TestCancelReadsTaskOutcomeBeforeSignalingLiveOwner(t *testing.T) {
	db := openConcurrentManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("status", string(StatusSuccess)).Error; err != nil {
		t.Fatal(err)
	}
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")

	ownerCanceled := make(chan struct{})
	ownership := &pendingRunOwnership{}
	ownership.addCancel(func() { close(ownerCanceled) })
	manager.pendingRuns.Store(taskEntity.ID, ownership)
	t.Cleanup(func() { manager.pendingRuns.CompareAndDelete(taskEntity.ID, ownership) })

	readEntered := make(chan struct{})
	readRelease := make(chan struct{})
	var readEnteredOnce sync.Once
	var readReleaseOnce sync.Once
	releaseRead := func() { readReleaseOnce.Do(func() { close(readRelease) }) }
	var blockRead atomic.Bool
	blockRead.Store(true)
	callbackName := fmt.Sprintf("test:cancel-read-before-owner-signal-%d", taskEntity.ID)
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "tasks" || !blockRead.CompareAndSwap(true, false) {
			return
		}
		readEnteredOnce.Do(func() { close(readEntered) })
		<-readRelease
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		releaseRead()
		_ = db.Callback().Query().Remove(callbackName)
	})

	cancelResult := make(chan error, 1)
	go func() { cancelResult <- manager.Cancel(taskEntity.ID) }()
	select {
	case <-readEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("Cancel did not read the prior Task outcome")
	}
	select {
	case <-ownerCanceled:
		t.Fatal("Cancel signaled the live owner before reading the prior Task outcome")
	default:
	}

	releaseRead()
	select {
	case <-ownerCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("Cancel did not signal the live owner after reading the Task outcome")
	}
	select {
	case err := <-cancelResult:
		if err != nil {
			t.Fatalf("Cancel live owner: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Cancel did not return after signaling the live owner")
	}

	var finalRun model.TaskRun
	if err := db.First(&finalRun, runID).Error; err != nil {
		t.Fatal(err)
	}
	if finalRun.Status != model.TaskRunStatusCanceled {
		t.Fatalf("TaskRun status=%q, want canceled", finalRun.Status)
	}
}

func TestCancelTerminalPausedTaskReconcilesAuthoritativeRunningOrphan(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("shutdown task manager: %v", err)
		}
	})

	taskEntity := seedTaskForManagerTest(t, db)
	startedAt := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Millisecond)
	nextRunAt := startedAt.Add(30 * time.Minute)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"status":        string(StatusCanceled),
		"enabled":       false,
		"last_run_at":   &startedAt,
		"next_run_at":   &nextRunAt,
		"last_error":    "previous terminal outcome",
		"retry_count":   2,
		"skip_next":     true,
		"verify_status": "warning",
	}).Error; err != nil {
		t.Fatal(err)
	}
	var before model.Task
	if err := db.First(&before, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	orphan := model.TaskRun{
		TaskID:       taskEntity.ID,
		TriggerType:  "cron",
		Status:       model.TaskRunStatusRunning,
		StartedAt:    &startedAt,
		DurationMs:   0,
		LastError:    "",
		VerifyStatus: "none",
		Progress:     37,
	}
	if err := db.Create(&orphan).Error; err != nil {
		t.Fatal(err)
	}

	if err := manager.Cancel(taskEntity.ID); err != nil {
		t.Fatalf("Cancel terminal paused orphan: %v", err)
	}

	var after model.Task
	if err := db.First(&after, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("terminal Task aggregate changed:\n before=%+v\n after=%+v", before, after)
	}
	var reconciled model.TaskRun
	if err := db.First(&reconciled, orphan.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reconciled.Status != model.TaskRunStatusCanceled {
		t.Fatalf("TaskRun status=%q, want canceled", reconciled.Status)
	}
	if reconciled.FinishedAt == nil {
		t.Fatal("reconciled TaskRun finished_at is nil")
	}
	if reconciled.StartedAt == nil || !reconciled.StartedAt.Equal(startedAt) {
		t.Fatalf("reconciled TaskRun started_at=%v, want preserved %v", reconciled.StartedAt, startedAt)
	}
	wantDuration := reconciled.FinishedAt.Sub(startedAt).Milliseconds()
	if wantDuration < 0 {
		wantDuration = 0
	}
	if reconciled.DurationMs != wantDuration {
		t.Fatalf("reconciled TaskRun duration_ms=%d, want %d", reconciled.DurationMs, wantDuration)
	}
	if reconciled.LastError != "任务已取消" {
		t.Fatalf("reconciled TaskRun last_error=%q, want fixed sanitized reason", reconciled.LastError)
	}
	if _, owned := manager.pendingRuns.Load(taskEntity.ID); owned {
		t.Fatal("Cancel leaked process-local trigger barrier")
	}
}

func TestCancelActiveTaskWithoutAuthoritativeActiveRunFailsClosed(t *testing.T) {
	for _, testCase := range []struct {
		name           string
		seedMismatched bool
	}{
		{name: "missing"},
		{name: "node_mismatched", seedMismatched: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			t.Cleanup(func() {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := manager.Shutdown(shutdownCtx); err != nil {
					t.Fatalf("shutdown task manager: %v", err)
				}
			})

			taskEntity := seedTaskForManagerTest(t, db)
			lastRunAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
			if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
				"status":      string(StatusRunning),
				"last_run_at": &lastRunAt,
				"last_error":  "previous active outcome",
			}).Error; err != nil {
				t.Fatal(err)
			}
			var mismatched *model.TaskRun
			if testCase.seedMismatched {
				run := model.TaskRun{
					TaskID: taskEntity.ID, TriggerType: "cron", Status: model.TaskRunStatusRunning, StartedAt: &lastRunAt,
				}
				if err := db.Create(&run).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).
					UpdateColumn("node_id_snapshot", taskEntity.NodeID+1).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.First(&run, run.ID).Error; err != nil {
					t.Fatal(err)
				}
				mismatched = &run
			}
			var before model.Task
			if err := db.First(&before, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}

			err := manager.Cancel(taskEntity.ID)
			if !errors.Is(err, errTaskCancelConflict) {
				t.Fatalf("Cancel error=%v, want fixed authority conflict", err)
			}
			var after model.Task
			if err := db.First(&after, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("authority-gap Cancel changed Task:\n before=%+v\n after=%+v", before, after)
			}
			if mismatched != nil {
				var afterRun model.TaskRun
				if err := db.First(&afterRun, mismatched.ID).Error; err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(afterRun, *mismatched) {
					t.Fatalf("authority-gap Cancel changed mismatched TaskRun:\n before=%+v\n after=%+v", *mismatched, afterRun)
				}
			}
			if _, owned := manager.pendingRuns.Load(taskEntity.ID); owned {
				t.Fatal("failed Cancel leaked process-local trigger barrier")
			}
		})
	}
}

func TestCancelActiveTaskAndAuthoritativeRunsCommitAtomically(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("shutdown task manager: %v", err)
		}
	})

	taskEntity := seedTaskForManagerTest(t, db)
	lastRunAt := time.Now().UTC().Add(-3 * time.Minute).Truncate(time.Millisecond)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"status":      string(StatusRunning),
		"last_run_at": &lastRunAt,
		"last_error":  "previous active outcome",
	}).Error; err != nil {
		t.Fatal(err)
	}

	runningStartedAt := lastRunAt
	retryingStartedAt := lastRunAt.Add(-time.Minute)
	matching := []model.TaskRun{
		{TaskID: taskEntity.ID, TriggerType: "manual", Status: model.TaskRunStatusPending},
		{TaskID: taskEntity.ID, TriggerType: "cron", Status: model.TaskRunStatusRunning, StartedAt: &runningStartedAt},
		{TaskID: taskEntity.ID, TriggerType: "retry", Status: model.TaskRunStatusRetrying, StartedAt: &retryingStartedAt},
	}
	for i := range matching {
		if err := db.Create(&matching[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	alreadyTerminalAt := lastRunAt.Add(-time.Minute)
	alreadyTerminal := model.TaskRun{
		TaskID: taskEntity.ID, TriggerType: "manual", Status: model.TaskRunStatusSuccess,
		StartedAt: &alreadyTerminalAt, FinishedAt: &lastRunAt, DurationMs: time.Minute.Milliseconds(),
	}
	if err := db.Create(&alreadyTerminal).Error; err != nil {
		t.Fatal(err)
	}
	mismatched := model.TaskRun{
		TaskID: taskEntity.ID, TriggerType: "cron", Status: model.TaskRunStatusRunning, StartedAt: &lastRunAt,
	}
	if err := db.Create(&mismatched).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", mismatched.ID).
		UpdateColumn("node_id_snapshot", taskEntity.NodeID+1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&mismatched, mismatched.ID).Error; err != nil {
		t.Fatal(err)
	}
	legacyUnknown := model.TaskRun{
		TaskID: taskEntity.ID, TriggerType: "retry", Status: model.TaskRunStatusRetrying, StartedAt: &retryingStartedAt,
	}
	if err := db.Create(&legacyUnknown).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", legacyUnknown.ID).
		UpdateColumn("node_id_snapshot", model.TaskRunNodeIDLegacyUnknown).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&legacyUnknown, legacyUnknown.ID).Error; err != nil {
		t.Fatal(err)
	}
	otherTask := model.Task{
		Name:         "task-manager-other",
		NodeID:       taskEntity.NodeID,
		ExecutorType: "rsync",
		Status:       string(StatusRunning),
		RsyncSource:  "/tmp/src-other",
		RsyncTarget:  "/tmp/dst-other",
	}
	if err := db.Create(&otherTask).Error; err != nil {
		t.Fatal(err)
	}
	otherStartedAt := time.Now().UTC().Truncate(time.Millisecond)
	otherRun := model.TaskRun{
		TaskID: otherTask.ID, TriggerType: "cron", Status: model.TaskRunStatusRunning, StartedAt: &otherStartedAt,
	}
	if err := db.Create(&otherRun).Error; err != nil {
		t.Fatal(err)
	}
	untouchedBefore := make([]model.TaskRun, 0, 4)
	for _, runID := range []uint{alreadyTerminal.ID, mismatched.ID, legacyUnknown.ID, otherRun.ID} {
		var run model.TaskRun
		if err := db.First(&run, runID).Error; err != nil {
			t.Fatal(err)
		}
		untouchedBefore = append(untouchedBefore, run)
	}

	if err := manager.Cancel(taskEntity.ID); err != nil {
		t.Fatalf("Cancel active orphan set: %v", err)
	}

	var sharedFinishedAt *time.Time
	for i := range matching {
		var run model.TaskRun
		if err := db.First(&run, matching[i].ID).Error; err != nil {
			t.Fatal(err)
		}
		if run.Status != model.TaskRunStatusCanceled || run.FinishedAt == nil || run.LastError != "任务已取消" {
			t.Fatalf("matching TaskRun %d terminal evidence status/finished/error=%q/%v/%q",
				run.ID, run.Status, run.FinishedAt, run.LastError)
		}
		if sharedFinishedAt == nil {
			finishedAt := *run.FinishedAt
			sharedFinishedAt = &finishedAt
		} else if !run.FinishedAt.Equal(*sharedFinishedAt) {
			t.Fatalf("matching TaskRun %d finished_at=%v, want shared %v", run.ID, run.FinishedAt, sharedFinishedAt)
		}
		if matching[i].Status == model.TaskRunStatusPending {
			if run.StartedAt != nil || run.DurationMs != 0 {
				t.Fatalf("pending TaskRun timing started_at/duration=%v/%d, want nil/0", run.StartedAt, run.DurationMs)
			}
			continue
		}
		if run.StartedAt == nil || matching[i].StartedAt == nil || !run.StartedAt.Equal(*matching[i].StartedAt) {
			t.Fatalf("started TaskRun %d start evidence changed: got=%v want=%v", run.ID, run.StartedAt, matching[i].StartedAt)
		}
		wantDuration := run.FinishedAt.Sub(run.StartedAt.UTC()).Milliseconds()
		if wantDuration < 0 {
			wantDuration = 0
		}
		if run.DurationMs != wantDuration {
			t.Fatalf("started TaskRun %d duration_ms=%d, want %d", run.ID, run.DurationMs, wantDuration)
		}
	}

	var finalTask model.Task
	if err := db.First(&finalTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if finalTask.Status != string(StatusCanceled) || finalTask.LastError != "任务已取消" || !finalTask.Enabled {
		t.Fatalf("active Task terminal status/error/enabled=%q/%q/%v", finalTask.Status, finalTask.LastError, finalTask.Enabled)
	}
	for _, untouched := range untouchedBefore {
		var after model.TaskRun
		if err := db.First(&after, untouched.ID).Error; err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(after, untouched) {
			t.Fatalf("out-of-authority TaskRun %d changed:\n before=%+v\n after=%+v", untouched.ID, untouched, after)
		}
	}
	if _, owned := manager.pendingRuns.Load(taskEntity.ID); owned {
		t.Fatal("successful active-set Cancel leaked process-local trigger barrier")
	}
}

func seedRunningOrphanDrillPair(t *testing.T, db *gorm.DB, taskEntity model.Task) (model.TaskRun, model.RestoreDrillEvidence) {
	t.Helper()
	startedAt := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Millisecond)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"status":      string(StatusRunning),
		"last_run_at": &startedAt,
		"last_error":  "",
	}).Error; err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{
		TaskID: taskEntity.ID, TriggerType: "drill", Status: model.TaskRunStatusRunning, StartedAt: &startedAt,
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	evidence := model.RestoreDrillEvidence{
		PolicyID: 1, TaskID: taskEntity.ID, TaskRunID: run.ID,
		SandboxNodeID: taskEntity.NodeID, SandboxPath: "/tmp/orphan-drill",
		Status: model.TaskRunStatusRunning, StartedAt: &startedAt,
		RestoreStatus: model.TaskRunStatusSuccess, VerifyStatus: model.TaskRunStatusRunning,
		PostVerifyStatus: model.TaskRunStatusSkipped, CleanupStatus: model.TaskRunStatusSkipped,
	}
	if err := db.Create(&evidence).Error; err != nil {
		t.Fatal(err)
	}
	return run, evidence
}

func TestCancelOrphanReconciliationFinalizesDrillPairAtomically(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	run, evidence := seedRunningOrphanDrillPair(t, db, taskEntity)

	if err := manager.Cancel(taskEntity.ID); err != nil {
		t.Fatalf("Cancel orphan drill pair: %v", err)
	}
	if err := db.First(&run, run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&evidence, evidence.ID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != model.TaskRunStatusCanceled || evidence.Status != model.TaskRunStatusCanceled {
		t.Fatalf("orphan drill terminal pair split: TaskRun=%q Evidence=%q", run.Status, evidence.Status)
	}
	if run.FinishedAt == nil || evidence.FinishedAt == nil || !run.FinishedAt.Equal(*evidence.FinishedAt) {
		t.Fatalf("orphan drill finished_at mismatch: TaskRun=%v Evidence=%v", run.FinishedAt, evidence.FinishedAt)
	}
	if run.DurationMs != evidence.DurationMs {
		t.Fatalf("orphan drill duration mismatch: TaskRun=%d Evidence=%d", run.DurationMs, evidence.DurationMs)
	}
	if evidence.FailedStep != "verify" || evidence.VerifyStatus != model.TaskRunStatusCanceled ||
		evidence.VerifyFinishedAt == nil || !evidence.VerifyFinishedAt.Equal(*run.FinishedAt) || evidence.VerifyError != "任务已取消" {
		t.Fatalf("orphan drill phase evidence not terminalized: %+v", evidence)
	}
	if evidence.ConfidenceEligible {
		t.Fatal("canceled orphan drill must not remain confidence eligible")
	}
}

func TestLoadSchedulesRecoversProcessLostDrillPairOnRestart(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	run, evidence := seedRunningOrphanDrillPair(t, db, taskEntity)

	// A fresh Manager has no process-local pendingRuns/chainRunner ownership from
	// the process that created this durable pair.
	restarted := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, restarted)
	if err := restarted.LoadSchedules(context.Background()); err != nil {
		t.Fatalf("startup drill reconciliation: %v", err)
	}

	if err := db.First(&run, run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&evidence, evidence.ID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != model.TaskRunStatusCanceled || evidence.Status != model.TaskRunStatusCanceled {
		t.Fatalf("restart left process-lost drill active: TaskRun=%q Evidence=%q", run.Status, evidence.Status)
	}
	if run.FinishedAt == nil || evidence.FinishedAt == nil || !run.FinishedAt.Equal(*evidence.FinishedAt) {
		t.Fatalf("restart reconciliation split finished_at: TaskRun=%v Evidence=%v", run.FinishedAt, evidence.FinishedAt)
	}
	if run.DurationMs != evidence.DurationMs || evidence.ConfidenceEligible {
		t.Fatalf("restart reconciliation duration/confidence mismatch: TaskRun=%d Evidence=%d eligible=%v",
			run.DurationMs, evidence.DurationMs, evidence.ConfidenceEligible)
	}
	if evidence.FailedStep != "verify" || evidence.VerifyStatus != model.TaskRunStatusCanceled || evidence.VerifyFinishedAt == nil {
		t.Fatalf("restart reconciliation did not terminalize the active phase: %+v", evidence)
	}
}

func TestLoadSchedulesRepairsActiveTaskRunFromTerminalDrillEvidence(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	run, evidence := seedRunningOrphanDrillPair(t, db, taskEntity)
	finishedAt := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	wantDuration := finishedAt.Sub(run.StartedAt.UTC()).Milliseconds()
	if err := db.Model(&model.RestoreDrillEvidence{}).Where("id = ?", evidence.ID).Updates(map[string]interface{}{
		"status":               model.TaskRunStatusSuccess,
		"finished_at":          &finishedAt,
		"duration_ms":          wantDuration,
		"restore_status":       model.TaskRunStatusSuccess,
		"verify_status":        model.TaskRunStatusSuccess,
		"post_verify_status":   model.TaskRunStatusSkipped,
		"cleanup_status":       model.TaskRunStatusSkipped,
		"confidence_eligible":  true,
		"recovery_owner_id":    "",
		"recovery_lease_until": nil,
	}).Error; err != nil {
		t.Fatal(err)
	}

	restarted := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, restarted)
	if err := restarted.LoadSchedules(context.Background()); err != nil {
		t.Fatalf("repair split drill pair: %v", err)
	}
	if err := db.First(&run, run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != model.TaskRunStatusSuccess || run.FinishedAt == nil || !run.FinishedAt.Equal(finishedAt) || run.DurationMs != wantDuration {
		t.Fatalf("terminal Evidence was not authoritative for split TaskRun: %+v", run)
	}
}

func TestLoadSchedulesRepairsActiveDrillEvidenceFromTerminalTaskRun(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	run, evidence := seedRunningOrphanDrillPair(t, db, taskEntity)
	finishedAt := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	wantDuration := finishedAt.Sub(run.StartedAt.UTC()).Milliseconds()
	validLease := time.Now().UTC().Add(time.Hour)
	if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).Updates(map[string]interface{}{
		"status":      model.TaskRunStatusCanceled,
		"finished_at": &finishedAt,
		"duration_ms": wantDuration,
		"last_error":  "任务已取消",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RestoreDrillEvidence{}).Where("id = ?", evidence.ID).Updates(map[string]interface{}{
		"recovery_owner_id":    "lost-process-owner",
		"recovery_lease_until": &validLease,
	}).Error; err != nil {
		t.Fatal(err)
	}

	restarted := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, restarted)
	if err := restarted.LoadSchedules(context.Background()); err != nil {
		t.Fatalf("repair inverse split drill pair: %v", err)
	}
	if err := db.First(&evidence, evidence.ID).Error; err != nil {
		t.Fatal(err)
	}
	if evidence.Status != model.TaskRunStatusCanceled || evidence.FinishedAt == nil ||
		!evidence.FinishedAt.Equal(finishedAt) || evidence.DurationMs != wantDuration {
		t.Fatalf("terminal TaskRun was not authoritative for active Evidence: %+v", evidence)
	}
	if evidence.RecoveryOwnerID != "" || evidence.RecoveryLeaseUntil != nil || evidence.ConfidenceEligible {
		t.Fatalf("inverse split repair retained recovery authority or confidence: %+v", evidence)
	}
	if evidence.FailedStep != "verify" || evidence.VerifyStatus != model.TaskRunStatusCanceled ||
		evidence.VerifyFinishedAt == nil || !evidence.VerifyFinishedAt.Equal(finishedAt) {
		t.Fatalf("inverse split repair did not terminalize the active Evidence phase: %+v", evidence)
	}
}

func TestLoadSchedulesRejectsIncompleteActiveEvidenceForSuccessfulTaskRun(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	run, evidence := seedRunningOrphanDrillPair(t, db, taskEntity)
	finishedAt := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	wantDuration := finishedAt.Sub(run.StartedAt.UTC()).Milliseconds()
	if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).Updates(map[string]interface{}{
		"status":      model.TaskRunStatusSuccess,
		"finished_at": &finishedAt,
		"duration_ms": wantDuration,
		"last_error":  "",
	}).Error; err != nil {
		t.Fatal(err)
	}

	restarted := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, restarted)
	err := restarted.LoadSchedules(context.Background())
	if err == nil || !strings.Contains(err.Error(), "incomplete active evidence") {
		t.Fatalf("incomplete positive Evidence recovery error=%v, want fail-closed rejection", err)
	}
	if !restarted.drillRecoveryBlocked.Load() {
		t.Fatal("incomplete positive Evidence recovery cleared drill admission")
	}
	if err := db.First(&evidence, evidence.ID).Error; err != nil {
		t.Fatal(err)
	}
	if evidence.Status != model.TaskRunStatusRunning || evidence.ConfidenceEligible || evidence.FinishedAt != nil {
		t.Fatalf("incomplete positive Evidence recovery mutated the disputed row: %+v", evidence)
	}
}

func TestRepairActiveDrillEvidenceFromTerminalRunChecksRowsAffected(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	run, staleEvidence := seedRunningOrphanDrillPair(t, db, taskEntity)
	finishedAt := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	wantDuration := finishedAt.Sub(run.StartedAt.UTC()).Milliseconds()
	if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).Updates(map[string]interface{}{
		"status":      model.TaskRunStatusCanceled,
		"finished_at": &finishedAt,
		"duration_ms": wantDuration,
		"last_error":  "任务已取消",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&run, run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RestoreDrillEvidence{}).Where("id = ?", staleEvidence.ID).
		Update("status", model.TaskRunStatusFailed).Error; err != nil {
		t.Fatal(err)
	}

	won := true
	if err := db.Transaction(func(tx *gorm.DB) error {
		var repairErr error
		won, repairErr = repairActiveDrillEvidenceFromTerminalRunTx(tx, run, staleEvidence)
		return repairErr
	}); err != nil {
		t.Fatalf("stale inverse-split recovery CAS: %v", err)
	}
	if won {
		t.Fatal("stale inverse-split recovery ignored zero RowsAffected")
	}
	var current model.RestoreDrillEvidence
	if err := db.First(&current, staleEvidence.ID).Error; err != nil {
		t.Fatal(err)
	}
	if current.Status != model.TaskRunStatusFailed || current.FinishedAt != nil {
		t.Fatalf("stale inverse-split recovery overwrote concurrent terminal Evidence: %+v", current)
	}
}

func TestLoadSchedulesInverseSplitRecoveryRollsBackOnEvidenceUpdateFailure(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	run, evidence := seedRunningOrphanDrillPair(t, db, taskEntity)
	finishedAt := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	wantDuration := finishedAt.Sub(run.StartedAt.UTC()).Milliseconds()
	if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).Updates(map[string]interface{}{
		"status":      model.TaskRunStatusCanceled,
		"finished_at": &finishedAt,
		"duration_ms": wantDuration,
		"last_error":  "任务已取消",
	}).Error; err != nil {
		t.Fatal(err)
	}

	injected := errors.New("INTERNAL_INVERSE_SPLIT_EVIDENCE_UPDATE_FAILURE")
	callbackName := fmt.Sprintf("test:inverse-split-recovery-%d", run.ID)
	if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "restore_drill_evidences" {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })

	restarted := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, restarted)
	err := restarted.LoadSchedules(context.Background())
	if !errors.Is(err, injected) {
		t.Fatalf("inverse-split fault injection error=%v, want injected error", err)
	}
	if !restarted.drillRecoveryBlocked.Load() {
		t.Fatal("inverse-split persistence failure cleared drill admission")
	}
	if err := db.First(&evidence, evidence.ID).Error; err != nil {
		t.Fatal(err)
	}
	if evidence.Status != model.TaskRunStatusRunning || evidence.FinishedAt != nil || evidence.DurationMs != 0 {
		t.Fatalf("failed inverse-split transaction partially mutated Evidence: %+v", evidence)
	}
}

func TestLoadSchedulesSynthesizesEvidenceForProcessLostPendingDrill(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	run := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "drill", Status: model.TaskRunStatusPending}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	restarted := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, restarted)
	if err := restarted.LoadSchedules(context.Background()); err != nil {
		t.Fatalf("recover process-lost pending drill: %v", err)
	}
	var evidence model.RestoreDrillEvidence
	if err := db.First(&run, run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&evidence, "task_run_id = ?", run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != model.TaskRunStatusCanceled || run.StartedAt != nil || run.DurationMs != 0 ||
		evidence.Status != model.TaskRunStatusCanceled || evidence.StartedAt != nil || evidence.DurationMs != 0 ||
		evidence.FailedStep != "startup" || evidence.RestoreStatus != model.TaskRunStatusCanceled ||
		evidence.VerifyStatus != model.TaskRunStatusSkipped || evidence.ConfidenceEligible {
		t.Fatalf("pending restart recovery did not synthesize an atomic startup terminal pair: TaskRun=%+v Evidence=%+v", run, evidence)
	}
}

func TestLoadSchedulesRecoversLegacyRetryingDrillWithoutStartTime(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	run := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "drill", Status: model.TaskRunStatusRetrying}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	restarted := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, restarted)
	if err := restarted.LoadSchedules(context.Background()); err != nil {
		t.Fatalf("recover legacy retrying drill: %v", err)
	}
	var evidence model.RestoreDrillEvidence
	if err := db.First(&run, run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&evidence, "task_run_id = ?", run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != model.TaskRunStatusCanceled || run.StartedAt != nil || run.DurationMs != 0 ||
		evidence.Status != model.TaskRunStatusCanceled || evidence.DurationMs != 0 {
		t.Fatalf("legacy retrying drill did not converge as an unstarted pair: TaskRun=%+v Evidence=%+v", run, evidence)
	}
}

func TestLoadSchedulesReconcilesMoreThanOneDrillRecoveryBatch(t *testing.T) {
	db := openManagerTestDB(t)
	seed := seedTaskForManagerTest(t, db)
	const orphanCount = drillRecoveryBatchSize + 1
	for index := 0; index < orphanCount; index++ {
		taskEntity := model.Task{
			Name:         fmt.Sprintf("drill-recovery-batch-%02d", index),
			NodeID:       seed.NodeID,
			ExecutorType: "rsync",
			Status:       string(StatusRunning),
			RsyncSource:  fmt.Sprintf("/tmp/src-%02d", index),
			RsyncTarget:  fmt.Sprintf("/tmp/dst-%02d", index),
		}
		if err := db.Create(&taskEntity).Error; err != nil {
			t.Fatal(err)
		}
		seedRunningOrphanDrillPair(t, db, taskEntity)
	}

	restarted := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, restarted)
	if err := restarted.LoadSchedules(context.Background()); err != nil {
		var remaining int64
		if countErr := db.Model(&model.TaskRun{}).
			Where("trigger_type = ? AND status IN ?", "drill", model.TaskRunActiveStatuses()).
			Count(&remaining).Error; countErr != nil {
			t.Fatal(countErr)
		}
		var remainingRun model.TaskRun
		if queryErr := db.Where("trigger_type = ? AND status IN ?", "drill", model.TaskRunActiveStatuses()).First(&remainingRun).Error; queryErr != nil {
			t.Fatal(queryErr)
		}
		var remainingEvidence model.RestoreDrillEvidence
		if queryErr := db.Where("task_run_id = ?", remainingRun.ID).First(&remainingEvidence).Error; queryErr != nil {
			t.Fatal(queryErr)
		}
		t.Fatalf("reconcile multi-batch drill backlog with %d active rows remaining: run=%+v evidence=%+v err=%v", remaining, remainingRun, remainingEvidence, err)
	}
	var activeRuns int64
	if err := db.Model(&model.TaskRun{}).
		Where("trigger_type = ? AND status IN ?", "drill", model.TaskRunActiveStatuses()).
		Count(&activeRuns).Error; err != nil {
		t.Fatal(err)
	}
	if activeRuns != 0 {
		t.Fatalf("single startup sweep left %d active drills after a %d-row backlog", activeRuns, orphanCount)
	}
	var terminalEvidence int64
	if err := db.Model(&model.RestoreDrillEvidence{}).
		Where("status = ?", model.TaskRunStatusCanceled).Count(&terminalEvidence).Error; err != nil {
		t.Fatal(err)
	}
	if terminalEvidence != orphanCount {
		t.Fatalf("multi-batch startup terminal Evidence count=%d, want %d", terminalEvidence, orphanCount)
	}
}

func TestLoadSchedulesReconcilesMoreThanOneInverseDrillRecoveryBatch(t *testing.T) {
	db := openManagerTestDB(t)
	seed := seedTaskForManagerTest(t, db)
	const orphanCount = drillRecoveryBatchSize + 1
	for index := 0; index < orphanCount; index++ {
		taskEntity := model.Task{
			Name:         fmt.Sprintf("inverse-drill-recovery-batch-%02d", index),
			NodeID:       seed.NodeID,
			ExecutorType: "rsync",
			Status:       string(StatusRunning),
			RsyncSource:  fmt.Sprintf("/tmp/inverse-src-%02d", index),
			RsyncTarget:  fmt.Sprintf("/tmp/inverse-dst-%02d", index),
		}
		if err := db.Create(&taskEntity).Error; err != nil {
			t.Fatal(err)
		}
		run, _ := seedRunningOrphanDrillPair(t, db, taskEntity)
		finishedAt := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
		durationMs := finishedAt.Sub(run.StartedAt.UTC()).Milliseconds()
		if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).Updates(map[string]interface{}{
			"status":      model.TaskRunStatusCanceled,
			"finished_at": &finishedAt,
			"duration_ms": durationMs,
			"last_error":  "任务已取消",
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	restarted := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, restarted)
	if err := restarted.LoadSchedules(context.Background()); err != nil {
		t.Fatalf("reconcile multi-batch inverse drill backlog: %v", err)
	}
	var activeEvidence int64
	if err := db.Model(&model.RestoreDrillEvidence{}).
		Where("status IN ?", model.TaskRunActiveStatuses()).Count(&activeEvidence).Error; err != nil {
		t.Fatal(err)
	}
	if activeEvidence != 0 {
		t.Fatalf("single startup sweep left %d active Evidence rows after a %d-row inverse backlog", activeEvidence, orphanCount)
	}
	var terminalEvidence int64
	if err := db.Model(&model.RestoreDrillEvidence{}).
		Where("status = ?", model.TaskRunStatusCanceled).Count(&terminalEvidence).Error; err != nil {
		t.Fatal(err)
	}
	if terminalEvidence != orphanCount {
		t.Fatalf("multi-batch inverse startup terminal Evidence count=%d, want %d", terminalEvidence, orphanCount)
	}
}

func TestLoadSchedulesKeepsDrillRecoveryBlockedWhenBoundedPassHasBacklog(t *testing.T) {
	db := openManagerTestDB(t)
	seed := seedTaskForManagerTest(t, db)
	const orphanCount = drillRecoveryBatchSize*drillRecoveryMaxBatches + 1
	for index := 0; index < orphanCount; index++ {
		taskEntity := model.Task{
			Name:         fmt.Sprintf("drill-recovery-bounded-%03d", index),
			NodeID:       seed.NodeID,
			ExecutorType: "rsync",
			Status:       string(StatusRunning),
			RsyncSource:  fmt.Sprintf("/tmp/src-%03d", index),
			RsyncTarget:  fmt.Sprintf("/tmp/dst-%03d", index),
		}
		if err := db.Create(&taskEntity).Error; err != nil {
			t.Fatal(err)
		}
		seedRunningOrphanDrillPair(t, db, taskEntity)
	}

	restarted := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, restarted)
	err := restarted.LoadSchedules(context.Background())
	if err == nil || !strings.Contains(err.Error(), "backlog") {
		t.Fatalf("bounded recovery backlog error=%v, want fail-closed backlog error", err)
	}
	if !restarted.drillRecoveryBlocked.Load() {
		t.Fatal("bounded recovery backlog cleared the drill recovery admission block")
	}
	var activeRuns int64
	if err := db.Model(&model.TaskRun{}).
		Where("trigger_type = ? AND status IN ?", "drill", model.TaskRunActiveStatuses()).
		Count(&activeRuns).Error; err != nil {
		t.Fatal(err)
	}
	if activeRuns == 0 || activeRuns >= orphanCount {
		t.Fatalf("bounded pass left %d active drills, want finite progress with a retained backlog", activeRuns)
	}
}

func TestLoadSchedulesKeepsDrillRecoveryBlockedWhenScheduleQueryFails(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	injected := errors.New("INTERNAL_SCHEDULE_QUERY_FAILURE_CANARY")
	callbackName := "test:fail-load-schedules-query"
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "tasks" {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

	err := manager.LoadSchedules(context.Background())
	if !errors.Is(err, injected) {
		t.Fatalf("LoadSchedules schedule query error=%v, want injected failure", err)
	}
	if !manager.drillRecoveryBlocked.Load() {
		t.Fatal("LoadSchedules cleared drill recovery admission after schedule loading failed")
	}
}

func startManagerRecoveryWorker(t *testing.T, manager *Manager) <-chan struct{} {
	t.Helper()
	workerCtx, cancelWorker := context.WithCancel(context.Background())
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		manager.Run(workerCtx)
	}()
	deadline := time.Now().Add(time.Second)
	for {
		manager.managerRunMu.Lock()
		started := manager.managerRunDone != nil
		manager.managerRunMu.Unlock()
		if started {
			break
		}
		if time.Now().After(deadline) {
			cancelWorker()
			t.Fatal("Manager.Run did not register the drill recovery lifecycle")
		}
		time.Sleep(time.Millisecond)
	}
	t.Cleanup(func() {
		cancelWorker()
		select {
		case <-workerDone:
		case <-time.After(time.Second):
			t.Error("drill recovery worker did not stop during test cleanup")
		}
	})
	return workerDone
}

func TestManagerShutdownStopsDrillRecoverySweep(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	runDone := startManagerRecoveryWorker(t, manager)
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelShutdown()
	if err := manager.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown manager recovery lifecycle: %v", err)
	}
	select {
	case <-runDone:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("Manager.Shutdown returned while the drill recovery sweep remained live")
	}
}

func TestCancelOrphanReconciliationRollsBackWhenDrillEvidenceUpdateFails(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	run, evidence := seedRunningOrphanDrillPair(t, db, taskEntity)
	if err := db.First(&run, run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&evidence, evidence.ID).Error; err != nil {
		t.Fatal(err)
	}
	var beforeTask model.Task
	if err := db.First(&beforeTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}

	injected := errors.New("INTERNAL_ORPHAN_EVIDENCE_FAILURE_CANARY")
	injectedReached := false
	callbackName := fmt.Sprintf("test:fail-orphan-drill-evidence-%d", run.ID)
	if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		updates, ok := tx.Statement.Dest.(map[string]interface{})
		if !ok || tx.Statement.Table != "restore_drill_evidences" || updates["status"] != model.TaskRunStatusCanceled {
			return
		}
		injectedReached = true
		_ = tx.AddError(injected)
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })

	err := manager.Cancel(taskEntity.ID)
	if !errors.Is(err, errTaskCancelUnavailable) {
		t.Fatalf("Cancel error=%v, want sanitized unavailable", err)
	}
	if strings.Contains(fmt.Sprint(err), injected.Error()) {
		t.Fatalf("Cancel error leaked internal persistence detail: %v", err)
	}
	if !injectedReached {
		t.Fatal("orphan reconciliation did not attempt paired Evidence update")
	}

	var afterTask model.Task
	var afterRun model.TaskRun
	var afterEvidence model.RestoreDrillEvidence
	if err := db.First(&afterTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&afterRun, run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&afterEvidence, evidence.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterTask, beforeTask) || !reflect.DeepEqual(afterRun, run) || !reflect.DeepEqual(afterEvidence, evidence) {
		t.Fatalf("failed orphan transaction changed durable state:\n task before=%+v after=%+v\n run before=%+v after=%+v\n evidence before=%+v after=%+v",
			beforeTask, afterTask, run, afterRun, evidence, afterEvidence)
	}
	if _, owned := manager.pendingRuns.Load(taskEntity.ID); owned {
		t.Fatal("failed orphan reconciliation leaked process-local cancellation barrier")
	}
}

func TestCancelTerminalTaskWithoutAuthoritativeActiveRunRetainsUnsupported(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("shutdown task manager: %v", err)
		}
	})
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"status":     string(StatusSuccess),
		"last_error": "previous terminal outcome",
	}).Error; err != nil {
		t.Fatal(err)
	}
	terminalRun := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: model.TaskRunStatusSuccess}
	if err := db.Create(&terminalRun).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&terminalRun, terminalRun.ID).Error; err != nil {
		t.Fatal(err)
	}
	var beforeTask model.Task
	if err := db.First(&beforeTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}

	err := manager.Cancel(taskEntity.ID)
	if !errors.Is(err, errTaskCancelUnsupported) {
		t.Fatalf("terminal Task Cancel error=%v, want existing unsupported result", err)
	}
	var afterTask model.Task
	if err := db.First(&afterTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterTask, beforeTask) {
		t.Fatalf("unsupported terminal Cancel changed Task:\n before=%+v\n after=%+v", beforeTask, afterTask)
	}
	var afterRun model.TaskRun
	if err := db.First(&afterRun, terminalRun.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterRun, terminalRun) {
		t.Fatalf("unsupported terminal Cancel changed TaskRun:\n before=%+v\n after=%+v", terminalRun, afterRun)
	}
}

func TestCancelTriggerBarrierBlocksNewOwnerAndConcurrentCancel(t *testing.T) {
	db := openConcurrentManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	taskEntity := seedTaskForManagerTest(t, db)
	orphan := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: model.TaskRunStatusPending}
	if err := db.Create(&orphan).Error; err != nil {
		t.Fatal(err)
	}

	queryEntered := make(chan struct{})
	queryRelease := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(queryRelease) }) }
	callbackName := fmt.Sprintf("test:block-orphan-cancel-task-read-%d", taskEntity.ID)
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "tasks" {
			return
		}
		enteredOnce.Do(func() { close(queryEntered) })
		<-queryRelease
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		release()
		_ = db.Callback().Query().Remove(callbackName)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("shutdown task manager: %v", err)
		}
	})

	firstCancel := make(chan error, 1)
	go func() { firstCancel <- manager.Cancel(taskEntity.ID) }()
	select {
	case <-queryEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("Cancel did not acquire its barrier before durable inspection")
	}
	if _, err := manager.TriggerManual(taskEntity.ID); err == nil || !strings.Contains(err.Error(), "正在执行") {
		t.Fatalf("trigger under Cancel barrier error=%v, want existing duplicate-trigger rejection", err)
	}
	if err := manager.Cancel(taskEntity.ID); !errors.Is(err, errTaskCancelInProgress) {
		t.Fatalf("concurrent Cancel error=%v, want fixed in-progress result", err)
	}
	var runCount int64
	if err := db.Model(&model.TaskRun{}).Where("task_id = ?", taskEntity.ID).Count(&runCount).Error; err != nil {
		t.Fatal(err)
	}
	if runCount != 1 {
		t.Fatalf("trigger under Cancel barrier created TaskRun count=%d, want existing orphan only", runCount)
	}
	release()
	select {
	case err := <-firstCancel:
		if err != nil {
			t.Fatalf("barrier-owning Cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("barrier-owning Cancel did not complete")
	}
	var reconciled model.TaskRun
	if err := db.First(&reconciled, orphan.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reconciled.Status != model.TaskRunStatusCanceled {
		t.Fatalf("barrier-owning Cancel left TaskRun status=%q", reconciled.Status)
	}
	if _, owned := manager.pendingRuns.Load(taskEntity.ID); owned {
		t.Fatal("barrier-owning Cancel leaked process-local trigger barrier")
	}
}

func TestDirectRunnerCleanupDoesNotDeleteCancelBarrier(t *testing.T) {
	db := openConcurrentManagerTestDB(t)
	exec := newBlockingExecutor()
	taskEntity := seedTaskForManagerTest(t, db)
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")

	queryEntered := make(chan struct{})
	queryRelease := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(queryRelease) }) }
	var blockNextTaskQuery atomic.Bool
	callbackName := fmt.Sprintf("test:block-direct-runner-live-cancel-read-%d", taskEntity.ID)
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "tasks" {
			return
		}
		// The direct runner's terminal transaction locks its Task row. Only
		// block Cancel's unlocked live-owner read; otherwise the callback can
		// intercept the runner's next Task query and prevent it from observing
		// cancellation.
		if _, locked := tx.Statement.Clauses["FOR"]; locked {
			return
		}
		if _, singleTaskDestination := tx.Statement.Dest.(*model.Task); !singleTaskDestination {
			return
		}
		if !blockNextTaskQuery.CompareAndSwap(true, false) {
			return
		}
		enteredOnce.Do(func() { close(queryEntered) })
		<-queryRelease
	}); err != nil {
		t.Fatal(err)
	}

	manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	runDone := make(chan struct{})
	cancelResult := make(chan error, 1)
	cancelDone := make(chan struct{})
	var runStarted atomic.Bool
	var cancelStarted atomic.Bool
	t.Cleanup(func() {
		// Every callback mutation must happen after all users of the callback
		// have joined, including the manager's background workers.
		release()
		joined := true
		if runStarted.Load() {
			select {
			case <-runDone:
			case <-time.After(3 * time.Second):
				t.Errorf("direct runner did not finish during cleanup")
				joined = false
			}
		}
		if cancelStarted.Load() {
			select {
			case <-cancelDone:
			case <-time.After(3 * time.Second):
				t.Errorf("Cancel did not finish during cleanup")
				joined = false
			}
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.Shutdown(shutdownCtx); err != nil {
			t.Errorf("shutdown task manager: %v", err)
			joined = false
		}
		if joined {
			if err := db.Callback().Query().Remove(callbackName); err != nil {
				t.Errorf("remove test query callback: %v", err)
			}
		}
	})

	runStarted.Store(true)
	go func() {
		defer close(runDone)
		manager.runTask(taskEntity.ID, runID, "manual", generateChainRunID())
	}()
	select {
	case <-exec.started:
	case <-time.After(3 * time.Second):
		t.Fatal("direct runner did not enter executor")
	}

	blockNextTaskQuery.Store(true)
	cancelStarted.Store(true)
	go func() {
		defer close(cancelDone)
		cancelResult <- manager.Cancel(taskEntity.ID)
	}()
	select {
	case <-queryEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("Cancel did not reach the blocked live-owner Task read")
	}
	select {
	case <-runDone:
	case <-time.After(3 * time.Second):
		t.Fatal("direct runner did not finish after cancellation")
	}
	value, ok := manager.pendingRuns.Load(taskEntity.ID)
	if !ok {
		t.Fatal("direct runner cleanup erased the Cancel-owned trigger barrier")
	}
	if _, barrier := value.(*taskCancelTriggerBarrier); !barrier {
		t.Fatalf("pendingRuns value=%T, want Cancel-owned trigger barrier", value)
	}

	release()
	select {
	case err := <-cancelResult:
		if err != nil {
			t.Fatalf("Cancel direct runner: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Cancel did not finish after releasing its Task read")
	}
	select {
	case <-cancelDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Cancel goroutine did not return")
	}
	if _, ok := manager.pendingRuns.Load(taskEntity.ID); ok {
		t.Fatal("Cancel leaked its trigger barrier after returning")
	}
}

func TestCancelOrphanReconciliationRollsBackOnCASDrift(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		driftTask bool
	}{
		{name: "task_run"},
		{name: "task", driftTask: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			t.Cleanup(func() {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := manager.Shutdown(shutdownCtx); err != nil {
					t.Fatalf("shutdown task manager: %v", err)
				}
			})

			taskEntity := seedTaskForManagerTest(t, db)
			startedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
			if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
				"status":      string(StatusRunning),
				"last_run_at": &startedAt,
				"last_error":  "previous active outcome",
			}).Error; err != nil {
				t.Fatal(err)
			}
			runs := []model.TaskRun{
				{TaskID: taskEntity.ID, TriggerType: "cron", Status: model.TaskRunStatusRunning, StartedAt: &startedAt},
				{TaskID: taskEntity.ID, TriggerType: "retry", Status: model.TaskRunStatusRetrying, StartedAt: &startedAt},
			}
			for i := range runs {
				if err := db.Create(&runs[i]).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.First(&runs[i], runs[i].ID).Error; err != nil {
					t.Fatal(err)
				}
			}
			var beforeTask model.Task
			if err := db.First(&beforeTask, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}

			var runUpdateCount atomic.Int32
			var injected atomic.Bool
			callbackName := fmt.Sprintf("test:orphan-cancel-cas-drift-%s-%d", testCase.name, taskEntity.ID)
			if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
				updates, ok := tx.Statement.Dest.(map[string]any)
				if !ok || updates["status"] != model.TaskRunStatusCanceled {
					return
				}
				if testCase.driftTask {
					if tx.Statement.Table != "tasks" || !injected.CompareAndSwap(false, true) {
						return
					}
					if err := tx.Session(&gorm.Session{NewDB: true}).Exec(
						"UPDATE tasks SET status = ? WHERE id = ?", string(StatusWarning), taskEntity.ID,
					).Error; err != nil {
						_ = tx.AddError(err)
					}
					return
				}
				if tx.Statement.Table != "task_runs" || runUpdateCount.Add(1) != 2 || !injected.CompareAndSwap(false, true) {
					return
				}
				if err := tx.Session(&gorm.Session{NewDB: true}).Exec(
					"UPDATE task_runs SET status = ? WHERE id = ?", model.TaskRunStatusSuccess, runs[1].ID,
				).Error; err != nil {
					_ = tx.AddError(err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })

			err := manager.Cancel(taskEntity.ID)
			if !errors.Is(err, errTaskCancelConflict) {
				t.Fatalf("Cancel after %s CAS drift error=%v, want fixed conflict", testCase.name, err)
			}
			if !injected.Load() {
				t.Fatalf("%s CAS drift was not injected", testCase.name)
			}
			var afterTask model.Task
			if err := db.First(&afterTask, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(afterTask, beforeTask) {
				t.Fatalf("%s CAS drift partially changed Task:\n before=%+v\n after=%+v", testCase.name, beforeTask, afterTask)
			}
			for _, beforeRun := range runs {
				var afterRun model.TaskRun
				if err := db.First(&afterRun, beforeRun.ID).Error; err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(afterRun, beforeRun) {
					t.Fatalf("%s CAS drift partially changed TaskRun %d:\n before=%+v\n after=%+v",
						testCase.name, beforeRun.ID, beforeRun, afterRun)
				}
			}
			if _, owned := manager.pendingRuns.Load(taskEntity.ID); owned {
				t.Fatalf("%s CAS drift leaked process-local trigger barrier", testCase.name)
			}
		})
	}
}

func TestCancelOrphanReconciliationReturnsFixedSafeDatabaseError(t *testing.T) {
	db := openManagerTestDB(t)

	taskEntity := seedTaskForManagerTest(t, db)
	startedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"status":      string(StatusRunning),
		"last_run_at": &startedAt,
		"last_error":  "previous active outcome",
	}).Error; err != nil {
		t.Fatal(err)
	}
	orphan := model.TaskRun{
		TaskID: taskEntity.ID, TriggerType: "cron", Status: model.TaskRunStatusRunning, StartedAt: &startedAt,
	}
	if err := db.Create(&orphan).Error; err != nil {
		t.Fatal(err)
	}
	var beforeTask model.Task
	if err := db.First(&beforeTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&orphan, orphan.ID).Error; err != nil {
		t.Fatal(err)
	}

	rawCanary := "INTERNAL_DB_CANARY_FOR_TEST_ONLY"
	var injected atomic.Bool
	callbackName := fmt.Sprintf("test:orphan-cancel-db-error-%d", taskEntity.ID)
	if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		updates, ok := tx.Statement.Dest.(map[string]any)
		if !ok || tx.Statement.Table != "task_runs" || updates["status"] != model.TaskRunStatusCanceled ||
			!injected.CompareAndSwap(false, true) {
			return
		}
		_ = tx.AddError(errors.New(rawCanary))
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)

	err := manager.Cancel(taskEntity.ID)
	if !errors.Is(err, errTaskCancelUnavailable) {
		t.Fatalf("Cancel database error=%v, want fixed unavailable result", err)
	}
	if strings.Contains(err.Error(), rawCanary) {
		t.Fatalf("Cancel exposed raw database error: %q", err)
	}
	if !injected.Load() {
		t.Fatal("database error was not injected")
	}
	var afterTask model.Task
	if err := db.First(&afterTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterTask, beforeTask) {
		t.Fatalf("database error partially changed Task:\n before=%+v\n after=%+v", beforeTask, afterTask)
	}
	var afterRun model.TaskRun
	if err := db.First(&afterRun, orphan.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterRun, orphan) {
		t.Fatalf("database error partially changed TaskRun:\n before=%+v\n after=%+v", orphan, afterRun)
	}
	if _, owned := manager.pendingRuns.Load(taskEntity.ID); owned {
		t.Fatal("database error leaked process-local trigger barrier")
	}
}

func TestCancelAfterTriggerDurablyTerminatesPendingRunBeforeExecutor(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		restore bool
	}{
		{name: "ordinary"},
		{name: "legacy_restore", restore: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db := openConcurrentManagerTestDB(t)
			ordinaryExecutor := &successExecutor{}
			restoreExecutor := &trackingRestoreExecutor{}
			factoryExecutor := taskexec.Executor(ordinaryExecutor)
			if testCase.restore {
				factoryExecutor = restoreExecutor
			}
			manager := NewManager(db, stubExecutorFactory{executor: factoryExecutor}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			taskEntity := seedTaskForManagerTest(t, db)
			if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).
				Update("status", string(StatusSuccess)).Error; err != nil {
				t.Fatal(err)
			}
			taskEntity.Status = string(StatusSuccess)
			createSuccessfulBackupTaskRun(t, db, taskEntity.ID)

			startEntered := make(chan struct{})
			startRelease := make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(startRelease) }) }
			defer release()
			manager.SetNodeWriteAdmission(&nodeWriteAdmissionFake{
				startEntered: startEntered,
				startRelease: startRelease,
			})
			var precheckCalls atomic.Int32
			manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
				precheckCalls.Add(1)
				return nil
			}

			var (
				runID      uint
				triggerErr error
			)
			if testCase.restore {
				runID, triggerErr = manager.TriggerRestore(taskEntity.ID, "/tmp/restore-test")
			} else {
				runID, triggerErr = manager.TriggerManual(taskEntity.ID)
			}
			if triggerErr != nil {
				t.Fatalf("trigger task: %v", triggerErr)
			}
			select {
			case <-startEntered:
			case <-time.After(3 * time.Second):
				t.Fatal("runner did not reach its pending-to-running admission")
			}

			cancelErr := manager.Cancel(taskEntity.ID)
			var afterCancel model.TaskRun
			loadErr := db.First(&afterCancel, runID).Error
			release()
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer shutdownCancel()
			shutdownErr := manager.Shutdown(shutdownCtx)

			if cancelErr != nil {
				t.Fatalf("cancel pending run: %v", cancelErr)
			}
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if afterCancel.Status != "canceled" {
				t.Fatalf("Cancel returned with TaskRun status=%q, want durable canceled", afterCancel.Status)
			}
			if shutdownErr != nil {
				t.Fatalf("shutdown task manager: %v", shutdownErr)
			}
			if ordinaryExecutor.Calls() != 0 {
				t.Fatalf("canceled ordinary task entered executor %d time(s)", ordinaryExecutor.Calls())
			}
			if got := precheckCalls.Load(); got != 0 {
				t.Fatalf("canceled legacy restore entered precheck %d time(s)", got)
			}
			if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
				t.Fatalf("canceled legacy restore entered executor %d time(s)", got)
			}
		})
	}
}

func TestTriggerRestoreEarlyCancellationPreservesCommittedTerminalRun(t *testing.T) {
	db := openConcurrentManagerTestDB(t)
	restoreExecutor := &trackingRestoreExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: restoreExecutor}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).
		Update("status", string(StatusSuccess)).Error; err != nil {
		t.Fatal(err)
	}
	createSuccessfulBackupTaskRun(t, db, taskEntity.ID)
	for range cap(manager.semaphore) {
		manager.semaphore <- struct{}{}
	}

	overwriteEntered := make(chan struct{})
	overwriteRelease := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	releaseOverwrite := func() { releaseOnce.Do(func() { close(overwriteRelease) }) }
	callbackName := fmt.Sprintf("test:block-restore-early-cancel-overwrite-%d", taskEntity.ID)
	if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		updates, ok := tx.Statement.Dest.(map[string]interface{})
		if !ok || tx.Statement.Table != "task_runs" || updates["status"] != "canceled" ||
			updates["last_error"] != "恢复任务已取消" {
			return
		}
		enteredOnce.Do(func() { close(overwriteEntered) })
		<-overwriteRelease
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		releaseOverwrite()
		_ = db.Callback().Update().Remove(callbackName)
		for len(manager.semaphore) > 0 {
			<-manager.semaphore
		}
	})

	var precheckCalls atomic.Int32
	manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
		precheckCalls.Add(1)
		return nil
	}
	runID, err := manager.TriggerRestore(taskEntity.ID, "/tmp/restore-terminal-cancel")
	if err != nil {
		t.Fatalf("trigger legacy restore: %v", err)
	}
	if err := manager.Cancel(taskEntity.ID); err != nil {
		t.Fatalf("cancel pending legacy restore: %v", err)
	}

	select {
	case <-overwriteEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("legacy restore runner did not attempt its early cancellation update")
	}
	var committedCancel model.TaskRun
	if err := db.First(&committedCancel, runID).Error; err != nil {
		t.Fatal(err)
	}
	if committedCancel.Status != "canceled" || committedCancel.LastError != "任务已取消" || committedCancel.FinishedAt == nil {
		t.Fatalf("committed cancellation status/error/finished_at=%q/%q/%v", committedCancel.Status, committedCancel.LastError, committedCancel.FinishedAt)
	}

	releaseOverwrite()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer shutdownCancel()
	if err := manager.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown manager: %v", err)
	}
	var finalRun model.TaskRun
	if err := db.First(&finalRun, runID).Error; err != nil {
		t.Fatal(err)
	}
	if finalRun.Status != committedCancel.Status || finalRun.LastError != committedCancel.LastError ||
		finalRun.FinishedAt == nil || !finalRun.FinishedAt.Equal(*committedCancel.FinishedAt) {
		t.Fatalf("runner overwrote committed cancellation: before=%q/%q/%v after=%q/%q/%v",
			committedCancel.Status, committedCancel.LastError, committedCancel.FinishedAt,
			finalRun.Status, finalRun.LastError, finalRun.FinishedAt)
	}
	if got := precheckCalls.Load(); got != 0 {
		t.Fatalf("canceled legacy restore entered precheck %d time(s)", got)
	}
	if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
		t.Fatalf("canceled legacy restore entered executor %d time(s)", got)
	}
}

func TestCancelDuringTaskEntryCommitPreservesPriorOutcomeWithoutExecutor(t *testing.T) {
	for _, previousStatus := range []TaskStatus{StatusSuccess, StatusWarning} {
		t.Run(string(previousStatus), func(t *testing.T) {
			testCancelTaskEntryCommitPreservesPriorOutcomeWithoutExecutor(t, previousStatus, false)
		})
	}
}

func TestCancelAfterDurableTaskEntryPreservesPriorTerminalOutcomeWithoutExecutor(t *testing.T) {
	for _, previousStatus := range []TaskStatus{
		StatusSuccess,
		StatusWarning,
		StatusFailed,
		StatusCanceled,
		StatusSkipped,
	} {
		t.Run(string(previousStatus), func(t *testing.T) {
			testCancelTaskEntryCommitPreservesPriorOutcomeWithoutExecutor(t, previousStatus, true)
		})
	}
}

func testCancelTaskEntryCommitPreservesPriorOutcomeWithoutExecutor(
	t *testing.T,
	previousStatus TaskStatus,
	cancelAfterCommit bool,
) {
	t.Helper()
	db := openConcurrentManagerTestDB(t)
	executor := &successExecutor{}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	commitEntered := make(chan struct{})
	commitRelease := make(chan struct{})
	commitPool := &taskEntryCommitBarrierPool{
		DB: sqlDB, committed: commitEntered, release: commitRelease,
	}
	db.ConnPool = commitPool
	db.Statement.ConnPool = commitPool

	startEntered := make(chan struct{})
	startRelease := make(chan struct{})
	var blockCancelRead atomic.Bool
	cancelReadEntered := make(chan struct{})
	cancelReadRelease := make(chan struct{})
	var cancelReadOnce sync.Once
	callbackName := "test:task-entry-cancel-read"
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "tasks" || !blockCancelRead.CompareAndSwap(true, false) {
			return
		}
		cancelReadOnce.Do(func() { close(cancelReadEntered) })
		<-cancelReadRelease
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

	manager := NewManager(db, stubExecutorFactory{executor: executor}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)

	var startReleaseOnce sync.Once
	releaseStart := func() { startReleaseOnce.Do(func() { close(startRelease) }) }
	var cancelReadReleaseOnce sync.Once
	releaseCancelRead := func() { cancelReadReleaseOnce.Do(func() { close(cancelReadRelease) }) }
	var commitReleaseOnce sync.Once
	releaseCommit := func() { commitReleaseOnce.Do(func() { close(commitRelease) }) }
	t.Cleanup(func() {
		releaseStart()
		releaseCancelRead()
		releaseCommit()
	})

	taskEntity := seedTaskForManagerTest(t, db)
	previousLastRunAt := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Millisecond)
	previousNextRunAt := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Millisecond)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]interface{}{
		"status":      string(previousStatus),
		"last_run_at": &previousLastRunAt,
		"next_run_at": &previousNextRunAt,
		"last_error":  "previous durable outcome",
		"retry_count": 3,
		"skip_next":   true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskRun{
		TaskID: taskEntity.ID, TriggerType: "manual", Status: "success",
	}).Error; err != nil {
		t.Fatal(err)
	}
	var previous model.Task
	if err := db.First(&previous, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	manager.SetNodeWriteAdmission(&nodeWriteAdmissionFake{
		startEntered: startEntered,
		startRelease: startRelease,
	})

	runID, err := manager.TriggerManual(taskEntity.ID)
	if err != nil {
		t.Fatalf("trigger ordinary task: %v", err)
	}
	select {
	case <-startEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("runner did not reach the TaskRun start transaction")
	}

	commitPool.armed.Store(true)
	if !cancelAfterCommit {
		blockCancelRead.Store(true)
		cancelResult := make(chan error, 1)
		go func() { cancelResult <- manager.Cancel(taskEntity.ID) }()
		select {
		case <-cancelReadEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("Cancel did not read the prior terminal Task outcome")
		}

		releaseStart()
		select {
		case <-commitEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("executor-entry transaction did not durably commit")
		}
		releaseCancelRead()
		select {
		case err := <-cancelResult:
			if err != nil {
				t.Fatalf("cancel task after executor-entry commit: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Cancel did not return after the executor-entry commit")
		}
	} else {
		releaseStart()
		select {
		case <-commitEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("executor-entry transaction did not durably commit")
		}

		blockCancelRead.Store(true)
		cancelResult := make(chan error, 1)
		go func() { cancelResult <- manager.Cancel(taskEntity.ID) }()
		select {
		case <-cancelReadEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("Cancel did not read durable running Task state")
		}
		releaseCancelRead()
		select {
		case err := <-cancelResult:
			if err != nil {
				t.Fatalf("cancel task after executor-entry commit: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Cancel did not return after reading durable running Task state")
		}
	}
	releaseCommit()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer shutdownCancel()
	if err := manager.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown task manager: %v", err)
	}
	if executor.Calls() != 0 {
		t.Fatalf("canceled task entered executor %d time(s)", executor.Calls())
	}

	var finalRun model.TaskRun
	if err := db.First(&finalRun, runID).Error; err != nil {
		t.Fatal(err)
	}
	if finalRun.Status != "canceled" {
		t.Fatalf("TaskRun status=%q, want canceled", finalRun.Status)
	}
	if finalRun.StartedAt != nil {
		t.Fatalf("TaskRun started_at=%v, want nil because executor never began", finalRun.StartedAt)
	}
	var finalTask model.Task
	if err := db.First(&finalTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if finalTask.Status != previous.Status {
		t.Fatalf("Task status=%q, want preserved %q", finalTask.Status, previous.Status)
	}
	if finalTask.LastRunAt == nil || previous.LastRunAt == nil || !finalTask.LastRunAt.Equal(*previous.LastRunAt) {
		t.Fatalf("Task last_run_at=%v, want preserved %v", finalTask.LastRunAt, previous.LastRunAt)
	}
	if finalTask.NextRunAt == nil || previous.NextRunAt == nil || !finalTask.NextRunAt.Equal(*previous.NextRunAt) {
		t.Fatalf("Task next_run_at=%v, want preserved %v", finalTask.NextRunAt, previous.NextRunAt)
	}
	if finalTask.LastError != previous.LastError || finalTask.RetryCount != previous.RetryCount || finalTask.SkipNext != previous.SkipNext {
		t.Fatalf("Task prior outcome fields changed: got error=%q retry=%d skip=%v", finalTask.LastError, finalTask.RetryCount, finalTask.SkipNext)
	}
}

func TestNoExecutorCompensationAfterDurableEntryRestoresPendingAndRetryingTasks(t *testing.T) {
	for _, previousStatus := range []TaskStatus{StatusPending, StatusRetrying} {
		for _, stop := range []struct {
			name     string
			shutdown bool
		}{
			{name: "shutdown", shutdown: true},
			{name: "deadline"},
		} {
			t.Run(string(previousStatus)+"/"+stop.name, func(t *testing.T) {
				testNoExecutorCompensationAfterDurableEntry(t, previousStatus, stop.shutdown, false)
			})
		}
	}
}

func TestLegacyRestoreNoExecutorCompensationAfterDurableEntry(t *testing.T) {
	for _, stop := range []struct {
		name     string
		shutdown bool
	}{
		{name: "shutdown", shutdown: true},
		{name: "deadline"},
	} {
		t.Run(stop.name, func(t *testing.T) {
			testNoExecutorCompensationAfterDurableEntry(t, StatusSuccess, stop.shutdown, true)
		})
	}
}

func testNoExecutorCompensationAfterDurableEntry(
	t *testing.T,
	previousStatus TaskStatus,
	shutdown bool,
	legacyRestore bool,
) {
	t.Helper()
	db := openConcurrentManagerTestDB(t)
	ordinaryExecutor := &successExecutor{}
	restoreExecutor := &trackingRestoreExecutor{}
	factoryExecutor := taskexec.Executor(ordinaryExecutor)
	if legacyRestore {
		factoryExecutor = restoreExecutor
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	commitEntered := make(chan struct{})
	commitRelease := make(chan struct{})
	commitPool := &taskEntryCommitBarrierPool{
		DB: sqlDB, committed: commitEntered, release: commitRelease,
	}
	db.ConnPool = commitPool
	db.Statement.ConnPool = commitPool
	startEntered := make(chan struct{})
	startRelease := make(chan struct{})

	manager := NewManager(db, stubExecutorFactory{executor: factoryExecutor}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)

	var releaseStartOnce sync.Once
	releaseStart := func() { releaseStartOnce.Do(func() { close(startRelease) }) }
	var releaseCommitOnce sync.Once
	releaseCommit := func() { releaseCommitOnce.Do(func() { close(commitRelease) }) }
	t.Cleanup(func() {
		releaseStart()
		releaseCommit()
	})

	taskEntity := seedTaskForManagerTest(t, db)
	previousLastRunAt := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Millisecond)
	previousNextRunAt := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Millisecond)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]interface{}{
		"status":      string(previousStatus),
		"last_run_at": &previousLastRunAt,
		"next_run_at": &previousNextRunAt,
		"last_error":  "previous no-executor outcome",
		"retry_count": 3,
		"skip_next":   true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if legacyRestore {
		taskEntity.ExecutorType = "rsync"
	}
	var previous model.Task
	if err := db.First(&previous, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}

	runID := createTestTaskRun(t, db, taskEntity.ID, map[bool]string{true: "restore", false: "manual"}[legacyRestore])
	manager.SetNodeWriteAdmission(&nodeWriteAdmissionFake{
		startEntered: startEntered,
		startRelease: startRelease,
	})
	var precheckCalls atomic.Int32
	manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
		precheckCalls.Add(1)
		return nil
	}

	var runCtx context.Context
	var runCancel context.CancelFunc
	var deadlineCtx *taskEntryDeadlineContext
	if shutdown {
		runCtx, runCancel = context.WithCancel(context.Background())
		manager.chainRunner.Store(taskEntity.ID, runCancel)
	} else {
		deadlineCtx = newTaskEntryDeadlineContext()
		runCtx = deadlineCtx
		runCancel = func() {}
	}

	runDone := make(chan struct{})
	manager.taskWG.Add(1)
	go func() {
		defer manager.taskWG.Done()
		defer close(runDone)
		if legacyRestore {
			restoreTask := taskEntity
			restoreTask.RsyncSource = taskEntity.RsyncTarget
			restoreTask.RsyncTarget = "/tmp/no-executor-restore"
			manager.runRestoreTaskWithContext(taskEntity.ID, runID, restoreTask, runCtx, nil, runCancel)
			return
		}
		manager.runTaskWithContext(taskEntity.ID, runID, "manual", generateChainRunID(), runCtx, nil, runCancel)
	}()

	select {
	case <-startEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("runner did not reach executor-entry transaction")
	}
	commitPool.armed.Store(true)
	releaseStart()
	select {
	case <-commitEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("executor-entry transaction did not durably commit")
	}

	if shutdown {
		shutdownResult := make(chan error, 1)
		go func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			shutdownResult <- manager.Shutdown(shutdownCtx)
		}()
		select {
		case <-runCtx.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("Shutdown did not cancel committed no-executor runner")
		}
		releaseCommit()
		select {
		case err := <-shutdownResult:
			if err != nil {
				t.Fatalf("shutdown task manager: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Shutdown did not join no-executor runner")
		}
	} else {
		deadlineCtx.Expire()
		releaseCommit()
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
			t.Fatal("deadline-canceled runner did not return")
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("shutdown task manager after deadline: %v", err)
		}
	}

	if ordinaryExecutor.Calls() != 0 {
		t.Fatalf("ordinary no-executor runner entered executor %d time(s)", ordinaryExecutor.Calls())
	}
	if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
		t.Fatalf("legacy no-executor runner entered executor %d time(s)", got)
	}
	if got := precheckCalls.Load(); got != 0 {
		t.Fatalf("legacy no-executor runner entered precheck %d time(s)", got)
	}

	var finalRun model.TaskRun
	if err := db.First(&finalRun, runID).Error; err != nil {
		t.Fatal(err)
	}
	if finalRun.Status != "canceled" {
		t.Fatalf("TaskRun status=%q, want canceled", finalRun.Status)
	}
	if finalRun.StartedAt != nil {
		t.Fatalf("TaskRun started_at=%v, want nil because executor never began", finalRun.StartedAt)
	}

	var finalTask model.Task
	if err := db.First(&finalTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if finalTask.Status != previous.Status || finalTask.LastError != previous.LastError ||
		finalTask.RetryCount != previous.RetryCount || finalTask.SkipNext != previous.SkipNext {
		t.Fatalf("Task outcome changed: got status=%q error=%q retry=%d skip=%v",
			finalTask.Status, finalTask.LastError, finalTask.RetryCount, finalTask.SkipNext)
	}
	if finalTask.LastRunAt == nil || previous.LastRunAt == nil || !finalTask.LastRunAt.Equal(*previous.LastRunAt) {
		t.Fatalf("Task last_run_at=%v, want preserved %v", finalTask.LastRunAt, previous.LastRunAt)
	}
	if finalTask.NextRunAt == nil || previous.NextRunAt == nil || !finalTask.NextRunAt.Equal(*previous.NextRunAt) {
		t.Fatalf("Task next_run_at=%v, want preserved %v", finalTask.NextRunAt, previous.NextRunAt)
	}
}

func TestCancelWhileTriggerReservesRunPreventsDurableStart(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		restore bool
	}{
		{name: "ordinary"},
		{name: "legacy_restore", restore: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db := openConcurrentManagerTestDB(t)
			ordinaryExecutor := newBlockingExecutor()
			restoreExecutor := &trackingRestoreExecutor{}
			factoryExecutor := taskexec.Executor(ordinaryExecutor)
			if testCase.restore {
				factoryExecutor = restoreExecutor
			}
			manager := NewManager(db, stubExecutorFactory{executor: factoryExecutor}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			taskEntity := seedTaskForManagerTest(t, db)
			if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).
				Update("status", string(StatusSuccess)).Error; err != nil {
				t.Fatal(err)
			}
			createSuccessfulBackupTaskRun(t, db, taskEntity.ID)

			admitEntered := make(chan struct{})
			admitRelease := make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(admitRelease) }) }
			defer release()
			manager.SetNodeWriteAdmission(&nodeWriteAdmissionFake{
				admitEntered: admitEntered,
				admitRelease: admitRelease,
			})
			manager.ensureRemoteTargetReadyFunc = func(ctx context.Context, _ model.Node, _ string) error {
				<-ctx.Done()
				return ctx.Err()
			}

			type triggerResult struct {
				runID uint
				err   error
			}
			resultCh := make(chan triggerResult, 1)
			go func() {
				var result triggerResult
				if testCase.restore {
					result.runID, result.err = manager.TriggerRestore(taskEntity.ID, "/tmp/restore-test")
				} else {
					result.runID, result.err = manager.TriggerManual(taskEntity.ID)
				}
				resultCh <- result
			}()

			select {
			case <-admitEntered:
			case <-time.After(3 * time.Second):
				t.Fatal("trigger did not reach its durable TaskRun reservation")
			}
			cancelErr := manager.Cancel(taskEntity.ID)
			release()
			var result triggerResult
			select {
			case result = <-resultCh:
			case <-time.After(3 * time.Second):
				t.Fatal("trigger did not return after reservation release")
			}

			if cancelErr != nil && result.err == nil {
				deadline := time.After(3 * time.Second)
				for {
					if _, ok := manager.chainRunner.Load(taskEntity.ID); ok {
						_ = manager.Cancel(taskEntity.ID)
						break
					}
					select {
					case <-deadline:
						t.Fatal("scheduled runner never registered its cancel owner for cleanup")
					case <-time.After(time.Millisecond):
					}
				}
			}
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer shutdownCancel()
			shutdownErr := manager.Shutdown(shutdownCtx)

			if cancelErr != nil {
				t.Fatalf("Cancel could not reach the trigger reservation: %v", cancelErr)
			}
			if !errors.Is(result.err, context.Canceled) {
				t.Fatalf("canceled trigger error=%v, want context cancellation", result.err)
			}
			if result.runID != 0 {
				t.Fatalf("canceled trigger returned durable TaskRun ID %d", result.runID)
			}
			if shutdownErr != nil {
				t.Fatalf("shutdown task manager: %v", shutdownErr)
			}
			var activeRuns int64
			if err := db.Model(&model.TaskRun{}).
				Where("task_id = ? AND status IN ?", taskEntity.ID, []string{"pending", "running"}).
				Count(&activeRuns).Error; err != nil {
				t.Fatal(err)
			}
			if activeRuns != 0 {
				t.Fatalf("canceled trigger left %d active TaskRun(s)", activeRuns)
			}
			if ordinaryExecutor.Calls() != 0 {
				t.Fatalf("canceled ordinary trigger entered executor %d time(s)", ordinaryExecutor.Calls())
			}
			if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
				t.Fatalf("canceled legacy restore entered executor %d time(s)", got)
			}
		})
	}
}

func TestRunTaskCanceledAfterInitialCheckCannotResurrectOrEnterExecutor(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")

	strategyLock := manager.strategyLock(taskEntity.NodeID, taskEntity.PolicyID)
	strategyLock.Lock()
	lockReleased := false
	defer func() {
		if !lockReleased {
			strategyLock.Unlock()
		}
	}()

	observed := make(chan struct{})
	var observedOnce sync.Once
	callbackName := fmt.Sprintf("test:observe-task-run-status-%d", runID)
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "task_runs" {
			observedOnce.Do(func() { close(observed) })
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

	done := make(chan struct{})
	go func() {
		manager.runTask(taskEntity.ID, runID, "manual", generateChainRunID())
		close(done)
	}()

	select {
	case <-observed:
	case <-time.After(3 * time.Second):
		t.Fatal("runTask did not complete its initial TaskRun status observation")
	}
	if err := manager.Cancel(taskEntity.ID); err != nil {
		t.Fatalf("cancel pending task: %v", err)
	}
	var canceled model.TaskRun
	if err := db.First(&canceled, runID).Error; err != nil {
		t.Fatal(err)
	}
	if canceled.Status != "canceled" {
		t.Fatalf("cancel committed TaskRun status=%q, want canceled", canceled.Status)
	}

	strategyLock.Unlock()
	lockReleased = true
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("runTask did not return after the cancellation barrier released")
	}

	if exec.Calls() != 0 {
		t.Fatalf("canceled pending TaskRun entered executor %d time(s)", exec.Calls())
	}
	var finalRun model.TaskRun
	if err := db.First(&finalRun, runID).Error; err != nil {
		t.Fatal(err)
	}
	if finalRun.Status != "canceled" {
		t.Fatalf("canceled TaskRun resurrected to %q", finalRun.Status)
	}
}

func TestRunRestoreTaskCanceledBeforeStartCannotEnterPrecheckOrExecutor(t *testing.T) {
	db := openConcurrentManagerTestDB(t)
	restoreExecutor := &trackingRestoreExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: restoreExecutor}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("status", string(StatusSuccess)).Error; err != nil {
		t.Fatal(err)
	}
	taskEntity.Status = string(StatusSuccess)
	runID := createTestTaskRun(t, db, taskEntity.ID, "restore")

	enteredRunningUpdate := make(chan struct{})
	releaseRunningUpdate := make(chan struct{})
	var enteredOnce sync.Once
	callbackName := fmt.Sprintf("test:block-restore-running-%d", runID)
	if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		updates, ok := tx.Statement.Dest.(map[string]interface{})
		if !ok || tx.Statement.Table != "task_runs" || updates["status"] != "running" {
			return
		}
		enteredOnce.Do(func() { close(enteredRunningUpdate) })
		<-releaseRunningUpdate
	}); err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseRunningUpdate) }) }
	t.Cleanup(func() {
		release()
		_ = db.Callback().Update().Remove(callbackName)
	})

	var precheckCalls atomic.Int32
	manager.ensureRemoteTargetReadyFunc = func(ctx context.Context, _ model.Node, _ string) error {
		precheckCalls.Add(1)
		return ctx.Err()
	}
	done := make(chan struct{})
	go func() {
		manager.runRestoreTask(taskEntity.ID, runID, taskEntity)
		close(done)
	}()

	select {
	case <-enteredRunningUpdate:
	case <-time.After(3 * time.Second):
		t.Fatal("runRestoreTask did not reach its pending-to-running update")
	}
	if err := manager.Cancel(taskEntity.ID); err != nil {
		t.Fatalf("cancel queued restore: %v", err)
	}
	release()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("runRestoreTask did not return after cancellation")
	}

	if got := precheckCalls.Load(); got != 0 {
		t.Fatalf("canceled restore entered remote precheck %d time(s)", got)
	}
	if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
		t.Fatalf("canceled restore entered executor %d time(s)", got)
	}
	var finalRun model.TaskRun
	if err := db.First(&finalRun, runID).Error; err != nil {
		t.Fatal(err)
	}
	if finalRun.Status != "canceled" {
		t.Fatalf("canceled restore TaskRun ended in %q", finalRun.Status)
	}
}

func TestRunTaskExecutorEntryAdmissionFailureDoesNotEnterExecutor(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	admission := &nodeWriteAdmissionFake{startErrs: []error{ErrNodeWriteConflict}}
	manager.SetNodeWriteAdmission(admission)

	manager.runTask(taskEntity.ID, runID, "manual", generateChainRunID())

	if exec.Calls() != 0 {
		t.Fatalf("executor-entry conflict reached executor %d time(s)", exec.Calls())
	}
	startCalls, runIDs, nodeIDs := admission.startSnapshot()
	if startCalls != 1 || len(runIDs) != 1 || runIDs[0] != runID || len(nodeIDs) != 1 || nodeIDs[0] != taskEntity.NodeID {
		t.Fatalf("executor-entry calls=%d run IDs=%v node IDs=%v", startCalls, runIDs, nodeIDs)
	}
	reservationCalls, _, _ := admission.snapshot()
	if reservationCalls != 0 {
		t.Fatalf("direct runner unexpectedly changed reservation calls=%d", reservationCalls)
	}
	var finalRun model.TaskRun
	if err := db.First(&finalRun, runID).Error; err != nil {
		t.Fatal(err)
	}
	if finalRun.Status != "failed" {
		t.Fatalf("executor-entry conflict left TaskRun status=%q, want failed", finalRun.Status)
	}
}

func TestRunRestoreTaskExecutorEntryAdmissionFailureDoesNotEnterPrecheckOrExecutor(t *testing.T) {
	db := openManagerTestDB(t)
	restoreExecutor := &trackingRestoreExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: restoreExecutor}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	runID := createTestTaskRun(t, db, taskEntity.ID, "restore")
	admission := &nodeWriteAdmissionFake{startErrs: []error{ErrNodeWriteConflict}}
	manager.SetNodeWriteAdmission(admission)
	var precheckCalls atomic.Int32
	manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
		precheckCalls.Add(1)
		return nil
	}

	manager.runRestoreTask(taskEntity.ID, runID, taskEntity)

	if got := precheckCalls.Load(); got != 0 {
		t.Fatalf("executor-entry conflict reached restore precheck %d time(s)", got)
	}
	if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
		t.Fatalf("executor-entry conflict reached restore executor %d time(s)", got)
	}
	startCalls, runIDs, nodeIDs := admission.startSnapshot()
	if startCalls != 1 || len(runIDs) != 1 || runIDs[0] != runID || len(nodeIDs) != 1 || nodeIDs[0] != taskEntity.NodeID {
		t.Fatalf("restore executor-entry calls=%d run IDs=%v node IDs=%v", startCalls, runIDs, nodeIDs)
	}
	reservationCalls, _, _ := admission.snapshot()
	if reservationCalls != 0 {
		t.Fatalf("direct restore runner unexpectedly changed reservation calls=%d", reservationCalls)
	}
	var finalRun model.TaskRun
	if err := db.First(&finalRun, runID).Error; err != nil {
		t.Fatal(err)
	}
	if finalRun.Status != "failed" {
		t.Fatalf("restore executor-entry conflict left TaskRun status=%q, want failed", finalRun.Status)
	}
}

func TestTriggerManualRejectsConcurrentDuplicate(t *testing.T) {
	db := openManagerTestDB(t)
	exec := newBlockingExecutor()
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)

	for i := 0; i < cap(m.semaphore); i++ {
		m.semaphore <- struct{}{}
	}

	const attempts = 64
	start := make(chan struct{})
	resultCh := make(chan error, attempts)
	for i := 0; i < attempts; i++ {
		go func() {
			<-start
			_, err := m.TriggerManual(taskEntity.ID)
			resultCh <- err
		}()
	}
	close(start)

	successCount := 0
	for i := 0; i < attempts; i++ {
		err := <-resultCh
		if err == nil {
			successCount++
		}
	}

	if successCount != 1 {
		t.Fatalf("期望并发触发仅 1 次成功，实际成功: %d", successCount)
	}

	for i := 0; i < cap(m.semaphore); i++ {
		<-m.semaphore
	}

	select {
	case <-exec.started:
	case <-time.After(2 * time.Second):
		t.Fatal("等待任务开始执行超时")
	}
	close(exec.release)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("关闭 manager 失败: %v", err)
	}

	if exec.Calls() != 1 {
		t.Fatalf("期望执行器仅执行 1 次，实际: %d", exec.Calls())
	}
}

func TestRunTaskPersistsTrafficSamplesWithMinuteThrottle(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	now := time.Now().UTC().Truncate(time.Minute).Add(-2 * time.Minute)
	exec := &sampleExecutor{samples: []taskexec.ProgressSample{
		{ObservedAt: now, ThroughputMbps: 100},
		{ObservedAt: now.Add(20 * time.Second), ThroughputMbps: 120},
		{ObservedAt: now.Add(65 * time.Second), ThroughputMbps: 80},
	}}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)

	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	m.runTask(taskEntity.ID, runID, "manual", generateChainRunID())

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("关闭 manager 失败: %v", err)
	}

	var samples []model.TaskTrafficSample
	if err := db.Order("sampled_at asc").Find(&samples).Error; err != nil {
		t.Fatalf("查询采样失败: %v", err)
	}
	if got := atomic.LoadInt32(&exec.called); got != 1 {
		t.Fatalf("executor calls: got %d, want 1", got)
	}
	if len(samples) != 3 {
		t.Fatalf("before cleanup: got %d samples, want 3", len(samples))
	}
	forceSampleCleanup(m.sampleWriter)
	m.sampleWriter.cleanupExpired()
	samples = nil
	if err := db.Order("sampled_at asc").Find(&samples).Error; err != nil {
		t.Fatalf("查询采样失败: %v", err)
	}
	if len(samples) != 3 {
		t.Fatalf("after cleanup: got %d samples, want 3", len(samples))
	}
	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatalf("查询任务运行失败: %v", err)
	}
	if run.StartedAt == nil || run.StartedAt.IsZero() || run.FinishedAt == nil {
		t.Fatalf("任务运行开始或结束时间缺失: started=%v finished=%v", run.StartedAt, run.FinishedAt)
	}
	want := []struct {
		at   time.Time
		rate float64
	}{
		{now, 100},
		{now.Add(20 * time.Second), 120},
		{now.Add(65 * time.Second), 80},
	}
	for i, sample := range samples {
		if !sample.SampledAt.Equal(want[i].at) || sample.ThroughputMbps != want[i].rate {
			t.Errorf("样本 %d: 时间=%v 吞吐=%v, 期望时间=%v 吞吐=%v", i, sample.SampledAt, sample.ThroughputMbps, want[i].at, want[i].rate)
		}
		if sample.RunStartedAt.IsZero() || !sample.RunStartedAt.Equal(*run.StartedAt) {
			t.Errorf("样本 %d: run_started_at=%v, 期望 %v", i, sample.RunStartedAt, *run.StartedAt)
		}
	}
}

func TestTriggerCreatesTaskRun(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)

	runID, err := m.TriggerManual(taskEntity.ID)
	if err != nil {
		t.Fatalf("触发任务失败: %v", err)
	}
	if runID == 0 {
		t.Fatalf("期望返回非零 runID")
	}

	// 等待任务完成
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("关闭 manager 失败: %v", err)
	}

	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatalf("查询 TaskRun 失败: %v", err)
	}
	if run.TaskID != taskEntity.ID {
		t.Fatalf("TaskRun.TaskID 期望 %d，实际 %d", taskEntity.ID, run.TaskID)
	}
	if run.TriggerType != "manual" {
		t.Fatalf("TaskRun.TriggerType 期望 manual，实际 %s", run.TriggerType)
	}
}

func TestTriggerManualPauseRaceRechecksEnabledBeforeReservation(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)

	entered := make(chan struct{})
	release := make(chan struct{})
	manager.beforeTaskRunReservation = func() {
		close(entered)
		<-release
	}
	resultCh := make(chan struct {
		runID uint
		err   error
	}, 1)
	go func() {
		runID, err := manager.TriggerManual(taskEntity.ID)
		resultCh <- struct {
			runID uint
			err   error
		}{runID: runID, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("trigger did not reach reservation gate")
	}
	if err := manager.Pause(taskEntity.ID, false); err != nil {
		t.Fatalf("pause task during trigger race: %v", err)
	}
	close(release)
	select {
	case result := <-resultCh:
		if result.err == nil {
			t.Fatalf("paused trigger unexpectedly succeeded with run %d", result.runID)
		}
		if result.runID != 0 {
			t.Fatalf("paused trigger returned run %d", result.runID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("paused trigger did not finish")
	}
	var runCount int64
	if err := db.Model(&model.TaskRun{}).Where("task_id = ?", taskEntity.ID).Count(&runCount).Error; err != nil {
		t.Fatal(err)
	}
	if runCount != 0 {
		t.Fatalf("paused trigger left %d TaskRun rows", runCount)
	}
	if exec.Calls() != 0 {
		t.Fatalf("paused trigger reached executor %d time(s)", exec.Calls())
	}
}

func TestQueuedTaskEntryAfterPauseCancelsWithoutExecutor(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	queued, err := manager.reserveTaskRun(context.Background(), taskEntity.NodeID, model.TaskRun{
		TaskID:      taskEntity.ID,
		TriggerType: "manual",
		Status:      model.TaskRunStatusPending,
	})
	if err != nil {
		t.Fatalf("reserve queued task: %v", err)
	}
	if err := manager.Pause(taskEntity.ID, false); err != nil {
		t.Fatalf("pause queued task: %v", err)
	}
	manager.runTask(taskEntity.ID, queued.ID, "manual", generateChainRunID())
	terminal := waitTaskRunTerminal(t, db, queued.ID)
	if terminal.Status != model.TaskRunStatusCanceled {
		t.Fatalf("paused queued TaskRun status=%q, want canceled", terminal.Status)
	}
	if exec.Calls() != 0 {
		t.Fatalf("paused queued TaskRun reached executor %d time(s)", exec.Calls())
	}
}

func TestTriggerManualNodeWriteConflictLeavesNoReservationOrMarker(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	admission := &nodeWriteAdmissionFake{errs: []error{ErrNodeWriteConflict}}
	manager.SetNodeWriteAdmission(admission)

	runID, err := manager.TriggerManual(taskEntity.ID)
	if !errors.Is(err, ErrNodeWriteConflict) {
		t.Fatalf("TriggerManual error=%v, want node-write conflict", err)
	}
	if runID != 0 {
		t.Fatalf("conflicted TriggerManual run ID=%d, want zero", runID)
	}
	calls, nodeIDs, counts := admission.snapshot()
	if calls != 1 || len(nodeIDs) != 1 || nodeIDs[0] != taskEntity.NodeID {
		t.Fatalf("admission calls=%d node IDs=%v", calls, nodeIDs)
	}
	if len(counts) != 1 || counts[0] != 0 {
		t.Fatalf("TaskRun counts at admission=%v, want [0]", counts)
	}
	var runCount int64
	if err := db.Model(&model.TaskRun{}).Count(&runCount).Error; err != nil {
		t.Fatal(err)
	}
	if runCount != 0 {
		t.Fatalf("conflicted TriggerManual left %d TaskRun rows", runCount)
	}
	if _, ok := manager.pendingRuns.Load(taskEntity.ID); ok {
		t.Fatal("conflicted TriggerManual leaked pendingRuns marker")
	}
	if manager.isNodeRestoring(taskEntity.NodeID) {
		t.Fatal("conflicted TriggerManual leaked restoreNodes marker")
	}
	if exec.Calls() != 0 {
		t.Fatalf("conflicted TriggerManual reached executor %d time(s)", exec.Calls())
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
}

func TestReserveTaskRunRejectsUnknownOrMismatchedNodeBeforeAdmission(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		nodeID func(model.Task) uint
	}{
		{name: "legacy_unknown", nodeID: func(model.Task) uint { return model.TaskRunNodeIDLegacyUnknown }},
		{name: "mismatch", nodeID: func(taskEntity model.Task) uint { return taskEntity.NodeID + 1 }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			taskEntity := seedTaskForManagerTest(t, db)
			admission := &nodeWriteAdmissionFake{}
			manager.SetNodeWriteAdmission(admission)

			_, err := manager.reserveTaskRun(context.Background(), testCase.nodeID(taskEntity), model.TaskRun{
				TaskID:      taskEntity.ID,
				TriggerType: "manual",
				Status:      model.TaskRunStatusPending,
			})
			if !errors.Is(err, ErrNodeWriteStartLost) {
				t.Fatalf("reserveTaskRun error=%v, want ErrNodeWriteStartLost", err)
			}
			calls, _, _ := admission.snapshot()
			if calls != 0 {
				t.Fatalf("invalid snapshot reached admission %d time(s)", calls)
			}
			var runCount int64
			if err := db.Model(&model.TaskRun{}).Count(&runCount).Error; err != nil {
				t.Fatal(err)
			}
			if runCount != 0 {
				t.Fatalf("invalid snapshot created %d TaskRun rows", runCount)
			}
		})
	}
}

func TestCancelPendingTaskRunsIgnoresNonAuthoritativeSnapshots(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	authoritative := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: model.TaskRunStatusPending}
	legacy := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: model.TaskRunStatusPending}
	mismatched := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: model.TaskRunStatusPending}
	for _, run := range []*model.TaskRun{&authoritative, &legacy, &mismatched} {
		if err := db.Create(run).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", legacy.ID).
		UpdateColumn("node_id_snapshot", model.TaskRunNodeIDLegacyUnknown).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", mismatched.ID).
		UpdateColumn("node_id_snapshot", taskEntity.NodeID+1).Error; err != nil {
		t.Fatal(err)
	}

	count, err := manager.cancelPendingTaskRuns(taskEntity.ID, "task canceled")
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("canceled TaskRuns=%d, want one authoritative row", count)
	}
	for _, run := range []struct {
		id         uint
		wantStatus string
	}{
		{id: authoritative.ID, wantStatus: model.TaskRunStatusCanceled},
		{id: legacy.ID, wantStatus: model.TaskRunStatusPending},
		{id: mismatched.ID, wantStatus: model.TaskRunStatusPending},
	} {
		var stored model.TaskRun
		if err := db.First(&stored, run.id).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != run.wantStatus {
			t.Fatalf("TaskRun %d status=%q, want %q", run.id, stored.Status, run.wantStatus)
		}
	}
}

func TestTriggerRestoreRejectsComposedBeforeSideEffects(t *testing.T) {
	for _, changeAfterLoad := range []bool{false, true} {
		t.Run(fmt.Sprintf("change_after_load=%t", changeAfterLoad), func(t *testing.T) {
			db := openManagerTestDB(t)
			restoreExecutor := &trackingRestoreExecutor{}
			manager := NewManager(db, stubExecutorFactory{executor: restoreExecutor}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			taskEntity := seedTaskForManagerTest(t, db)
			setComposed := func() {
				if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("executor_type", backupsource.ExecutorType).Error; err != nil {
					t.Fatal(err)
				}
			}
			if changeAfterLoad {
				manager.afterTriggerRestoreLoad = setComposed
			} else {
				setComposed()
			}
			admission := &nodeWriteAdmissionFake{}
			manager.SetNodeWriteAdmission(admission)
			var precheckCalls atomic.Int32
			manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
				precheckCalls.Add(1)
				return nil
			}

			runID, err := manager.TriggerRestore(taskEntity.ID, "/tmp/composed-restore")
			if runID != 0 || !errors.Is(err, errComposedLegacyRestore) {
				t.Fatalf("TriggerRestore run ID=%d error=%v, want composed restore rejection", runID, err)
			}
			calls, _, _ := admission.snapshot()
			var restoreRuns int64
			if err := db.Model(&model.TaskRun{}).Where("task_id = ? AND trigger_type = ?", taskEntity.ID, "restore").Count(&restoreRuns).Error; err != nil {
				t.Fatal(err)
			}
			if calls != 0 || restoreRuns != 0 || precheckCalls.Load() != 0 || atomic.LoadInt32(&restoreExecutor.calls) != 0 {
				t.Fatalf("rejected restore reached admission=%d runs=%d prechecks=%d executor=%d", calls, restoreRuns, precheckCalls.Load(), atomic.LoadInt32(&restoreExecutor.calls))
			}
			if _, ok := manager.pendingRuns.Load(taskEntity.ID); ok {
				t.Fatal("rejected restore leaked pending run ownership")
			}
			if manager.isNodeRestoring(taskEntity.NodeID) {
				t.Fatal("rejected restore leaked node restore marker")
			}
		})
	}
}

func TestRestoreReservationRejectsComposedBeforeAdmission(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("executor_type", backupsource.ExecutorType).Error; err != nil {
		t.Fatal(err)
	}
	admission := &nodeWriteAdmissionFake{}
	manager.SetNodeWriteAdmission(admission)
	run, err := manager.reserveTaskRun(context.Background(), taskEntity.NodeID, model.TaskRun{TaskID: taskEntity.ID, TriggerType: "restore"})
	if run.ID != 0 || !errors.Is(err, errComposedLegacyRestore) {
		t.Fatalf("reserveTaskRun ID=%d error=%v, want composed restore rejection", run.ID, err)
	}
	calls, _, _ := admission.snapshot()
	var runs int64
	if err := db.Model(&model.TaskRun{}).Count(&runs).Error; err != nil {
		t.Fatal(err)
	}
	if calls != 0 || runs != 0 {
		t.Fatalf("rejected reservation reached admission=%d runs=%d", calls, runs)
	}
}

func TestTriggerRestoreRejectsLegacyUnknownSuccessBeforeAdmission(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	run := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "scheduled", Status: model.TaskRunStatusSuccess}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).UpdateColumn("node_id_snapshot", model.TaskRunNodeIDLegacyUnknown).Error; err != nil {
		t.Fatal(err)
	}
	admission := &nodeWriteAdmissionFake{errs: []error{ErrNodeWriteConflict}}
	manager.SetNodeWriteAdmission(admission)

	runID, err := manager.TriggerRestore(taskEntity.ID, "/tmp/legacy-unknown-restore")
	if err == nil || !errors.Is(err, ErrRestoreRequiresNewBackup) || !strings.Contains(err.Error(), "没有成功的执行记录") {
		t.Fatalf("TriggerRestore legacy_unknown prerequisite run ID=%d error=%v", runID, err)
	}
	calls, _, _ := admission.snapshot()
	if calls != 0 {
		t.Fatalf("legacy_unknown restore prerequisite reached admission %d time(s)", calls)
	}
}

func TestTriggerManualRetriesRawSQLiteBusyAroundWholeReservationTransaction(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	admission := &nodeWriteAdmissionFake{errs: []error{sqlite3.Error{Code: sqlite3.ErrBusy}, nil}}
	manager.SetNodeWriteAdmission(admission)
	var retryWaits atomic.Int32
	manager.nodeWriteRetryWait = func(ctx context.Context, _ int) error {
		retryWaits.Add(1)
		return ctx.Err()
	}
	for range cap(manager.semaphore) {
		manager.semaphore <- struct{}{}
	}

	runID, err := manager.TriggerManual(taskEntity.ID)
	if err != nil {
		t.Fatalf("TriggerManual after SQLite busy retry: %v", err)
	}
	if runID == 0 {
		t.Fatal("TriggerManual returned zero run ID after retry")
	}
	calls, _, counts := admission.snapshot()
	if calls != 2 || len(counts) != 2 || counts[0] != 0 || counts[1] != 0 {
		t.Fatalf("admission calls=%d TaskRun counts=%v, want two pre-insert attempts", calls, counts)
	}
	if retryWaits.Load() != 1 {
		t.Fatalf("reservation retry waits=%d, want one", retryWaits.Load())
	}
	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != "pending" {
		t.Fatalf("reserved run status=%q, want pending before goroutine starts", run.Status)
	}
	var runCount int64
	if err := db.Model(&model.TaskRun{}).Where("task_id = ?", taskEntity.ID).Count(&runCount).Error; err != nil {
		t.Fatal(err)
	}
	if runCount != 1 {
		t.Fatalf("SQLite retry created %d TaskRun rows, want one", runCount)
	}

	for range cap(manager.semaphore) {
		<-manager.semaphore
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
}

func TestTriggerRestoreNodeWriteConflictLeavesNoRunMarkerPrecheckOrExecutor(t *testing.T) {
	db := openManagerTestDB(t)
	restoreExecutor := &trackingRestoreExecutor{}
	manager := NewManager(db, stubExecutorFactory{executor: restoreExecutor}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	createSuccessfulBackupTaskRun(t, db, taskEntity.ID)
	admission := &nodeWriteAdmissionFake{errs: []error{ErrNodeWriteConflict}}
	manager.SetNodeWriteAdmission(admission)
	var precheckCalls atomic.Int32
	manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
		precheckCalls.Add(1)
		return nil
	}

	runID, err := manager.TriggerRestore(taskEntity.ID, "/tmp/node-write-conflict")
	if !errors.Is(err, ErrNodeWriteConflict) {
		t.Fatalf("TriggerRestore error=%v, want node-write conflict", err)
	}
	if runID != 0 {
		t.Fatalf("conflicted TriggerRestore run ID=%d, want zero", runID)
	}
	calls, nodeIDs, counts := admission.snapshot()
	if calls != 1 || len(nodeIDs) != 1 || nodeIDs[0] != taskEntity.NodeID {
		t.Fatalf("admission calls=%d node IDs=%v", calls, nodeIDs)
	}
	if len(counts) != 1 || counts[0] != 1 {
		t.Fatalf("TaskRun counts at restore admission=%v, want only the successful prerequisite", counts)
	}
	var restoreRuns int64
	if err := db.Model(&model.TaskRun{}).Where("trigger_type = ?", "restore").Count(&restoreRuns).Error; err != nil {
		t.Fatal(err)
	}
	if restoreRuns != 0 {
		t.Fatalf("conflicted TriggerRestore left %d restore TaskRun rows", restoreRuns)
	}
	if _, ok := manager.pendingRuns.Load(taskEntity.ID); ok {
		t.Fatal("conflicted TriggerRestore leaked pendingRuns marker")
	}
	if manager.isNodeRestoring(taskEntity.NodeID) {
		t.Fatal("conflicted TriggerRestore leaked restoreNodes marker")
	}
	if got := precheckCalls.Load(); got != 0 {
		t.Fatalf("conflicted TriggerRestore reached precheck %d time(s)", got)
	}
	if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
		t.Fatalf("conflicted TriggerRestore reached executor %d time(s)", got)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
}

func TestRunTaskAttachesCredentialAuditRuntimeContext(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &contextAuditExecutor{}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)

	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	m.runTask(taskEntity.ID, runID, "manual", generateChainRunID())

	var event model.CredentialAuditEvent
	if err := db.Where("action = ?", "task.credential.use").First(&event).Error; err != nil {
		t.Fatalf("期望写入运行时凭据审计事件: %v", err)
	}
	if event.TaskID == nil || *event.TaskID != taskEntity.ID || event.TaskRunID == nil || *event.TaskRunID != runID || event.NodeID == nil || *event.NodeID != taskEntity.NodeID {
		t.Fatalf("审计上下文未包含任务/执行/节点标识: %+v", event)
	}
	if event.Purpose != sshutil.PurposeTaskBackup || event.CredentialSource != "ssh_key_id=42" || event.Outcome != credentialaudit.OutcomeSuccess {
		t.Fatalf("审计事件字段不符合预期: %+v", event)
	}
	if strings.Contains(event.Metadata, "FAKE_COMMAND_FOR_TEST_ONLY") || strings.Contains(event.Metadata, "command") {
		t.Fatalf("审计 metadata 不应保存命令文本或 command 键: %s", event.Metadata)
	}
	if !strings.Contains(event.Metadata, "test_boundary") || !strings.Contains(event.Metadata, "manual") {
		t.Fatalf("审计 metadata 应保留安全上下文字段: %s", event.Metadata)
	}
}

func TestRunTaskDualWriteSuccess(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)

	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	m.runTask(taskEntity.ID, runID, "manual", generateChainRunID())

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)

	// 验证 Task 状态
	var task model.Task
	db.First(&task, taskEntity.ID)
	if task.Status != string(StatusSuccess) {
		t.Fatalf("Task 状态期望 success，实际 %s", task.Status)
	}

	// 验证 TaskRun 状态
	var run model.TaskRun
	db.First(&run, runID)
	if run.Status != "success" {
		t.Fatalf("TaskRun 状态期望 success，实际 %s", run.Status)
	}
	if run.StartedAt == nil {
		t.Fatalf("TaskRun.StartedAt 不应为空")
	}
	if run.FinishedAt == nil {
		t.Fatalf("TaskRun.FinishedAt 不应为空")
	}
	if run.DurationMs < 0 {
		t.Fatalf("TaskRun.DurationMs 不应为负数: %d", run.DurationMs)
	}
}

func TestRunTaskDualWriteFailed(t *testing.T) {
	db := openManagerTestDB(t)
	failExec := &failingExecutor{err: fmt.Errorf("模拟执行失败")}
	m := NewManager(db, stubExecutorFactory{executor: failExec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)

	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	m.runTask(taskEntity.ID, runID, "manual", generateChainRunID())

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)

	// TaskRun 应标记为 failed
	var run model.TaskRun
	db.First(&run, runID)
	if run.Status != "failed" {
		t.Fatalf("TaskRun 状态期望 failed，实际 %s", run.Status)
	}
	if run.LastError == "" {
		t.Fatalf("TaskRun.LastError 不应为空")
	}
	if run.FinishedAt == nil {
		t.Fatalf("TaskRun.FinishedAt 不应为空")
	}
}

func TestCancelBeforeRunStartsDoesNotExecute(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)

	for i := 0; i < cap(m.semaphore); i++ {
		m.semaphore <- struct{}{}
	}
	runID, err := m.TriggerManual(taskEntity.ID)
	if err != nil {
		t.Fatalf("触发任务失败: %v", err)
	}
	if err := m.Cancel(taskEntity.ID); err != nil {
		t.Fatalf("启动前取消任务失败: %v", err)
	}
	for i := 0; i < cap(m.semaphore); i++ {
		<-m.semaphore
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("关闭 manager 失败: %v", err)
	}
	if exec.Calls() != 0 {
		t.Fatalf("启动前取消后执行器不应被调用，实际: %d", exec.Calls())
	}
	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatalf("查询 TaskRun 失败: %v", err)
	}
	if run.Status != "canceled" {
		t.Fatalf("TaskRun 状态期望 canceled，实际 %s", run.Status)
	}
}

func TestCancelUpdatesTaskRunToCanceled(t *testing.T) {
	db := openManagerTestDB(t)
	exec := newBlockingExecutor()
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)

	runID, err := m.TriggerManual(taskEntity.ID)
	if err != nil {
		t.Fatalf("触发任务失败: %v", err)
	}

	// 等待执行器开始
	select {
	case <-exec.started:
	case <-time.After(3 * time.Second):
		t.Fatal("等待执行器开始超时")
	}

	// 取消任务
	if err := m.Cancel(taskEntity.ID); err != nil {
		t.Fatalf("取消任务失败: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)

	// TaskRun 应标记为 canceled
	var run model.TaskRun
	db.First(&run, runID)
	if run.Status != "canceled" {
		t.Fatalf("TaskRun 状态期望 canceled，实际 %s", run.Status)
	}
}

func TestCleanupExpiredTaskRuns(t *testing.T) {
	db := openManagerTestDB(t)
	m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 1) // 1 天保留
	shutdownManagerOnCleanup(t, m)

	taskEntity := seedTaskForManagerTest(t, db)

	// 创建过期的 TaskRun
	oldTime := time.Now().AddDate(0, 0, -3)
	oldRun := model.TaskRun{
		TaskID:      taskEntity.ID,
		TriggerType: "manual",
		Status:      "success",
		CreatedAt:   oldTime,
	}
	db.Create(&oldRun)

	// 创建关联的 TaskLog
	oldLog := model.TaskLog{
		TaskID:    taskEntity.ID,
		TaskRunID: &oldRun.ID,
		Level:     "info",
		Message:   "test log",
	}
	db.Create(&oldLog)

	// 创建关联的 Alert
	oldAlert := model.Alert{
		NodeID:      1,
		NodeName:    "test",
		TaskRunID:   &oldRun.ID,
		Severity:    "warning",
		Status:      "resolved",
		ErrorCode:   "XR-TEST",
		Message:     "test",
		TriggeredAt: oldTime,
	}
	db.Create(&oldAlert)

	// 创建新的 TaskRun（不应被清理）
	newRun := model.TaskRun{
		TaskID:      taskEntity.ID,
		TriggerType: "manual",
		Status:      "success",
	}
	db.Create(&newRun)

	// 重置清理时间以允许执行
	m.lastTaskRunCleanupAt = time.Time{}

	m.cleanupExpiredTaskRuns()

	// 旧 TaskRun 应被删除
	var runCount int64
	db.Model(&model.TaskRun{}).Where("id = ?", oldRun.ID).Count(&runCount)
	if runCount != 0 {
		t.Fatalf("过期 TaskRun 应被删除")
	}

	// 关联 TaskLog 应被删除
	var logCount int64
	db.Model(&model.TaskLog{}).Where("task_run_id = ?", oldRun.ID).Count(&logCount)
	if logCount != 0 {
		t.Fatalf("过期 TaskRun 关联的 TaskLog 应被删除")
	}

	// 关联 Alert 的 task_run_id 应被清空
	var alert model.Alert
	db.First(&alert, oldAlert.ID)
	if alert.TaskRunID != nil {
		t.Fatalf("过期 TaskRun 关联的 Alert.TaskRunID 应被清空")
	}

	// 新 TaskRun 应保留
	var newRunCount int64
	db.Model(&model.TaskRun{}).Where("id = ?", newRun.ID).Count(&newRunCount)
	if newRunCount != 1 {
		t.Fatalf("新 TaskRun 不应被删除")
	}
}

func TestEmitLogWritesTaskRunID(t *testing.T) {
	db := openManagerTestDB(t)
	m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)

	taskEntity := seedTaskForManagerTest(t, db)
	runID := uint(42)

	// 直接调用 emitLog
	m.logDispatcher.Dispatch(taskEntity.ID, &runID, "info", "test message", "running")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)

	var logs []model.TaskLog
	db.Where("task_id = ?", taskEntity.ID).Find(&logs)
	if len(logs) == 0 {
		t.Fatalf("期望写入至少一条日志")
	}
	if logs[0].TaskRunID == nil || *logs[0].TaskRunID != runID {
		t.Fatalf("TaskLog.TaskRunID 期望 %d，实际 %v", runID, logs[0].TaskRunID)
	}
}

func TestEmitLogSanitizesTaskRuntimeEvidence(t *testing.T) {
	db := openManagerTestDB(t)
	m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)

	taskEntity := seedTaskForManagerTest(t, db)
	runID := uint(43)
	message := `执行命令: curl https://hooks.example.test/services/FAKE_TASK_LOG_TOKEN_FOR_TEST_ONLY?secret=FAKE_QUERY_FOR_TEST_ONLY && rsync /srv/private/source root@db.internal.example:/backup/tenant-a`

	m.logDispatcher.Dispatch(taskEntity.ID, &runID, "info", message, "running")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)

	var log model.TaskLog
	if err := db.Where("task_id = ?", taskEntity.ID).First(&log).Error; err != nil {
		t.Fatalf("查询任务日志失败: %v", err)
	}
	for _, forbidden := range []string{"curl", "rsync", "hooks.example.test", "FAKE_TASK_LOG_TOKEN_FOR_TEST_ONLY", "FAKE_QUERY_FOR_TEST_ONLY", "/srv/private/source", "db.internal.example", "/backup/tenant-a"} {
		if strings.Contains(log.Message, forbidden) {
			t.Fatalf("TaskLog.Message 泄露敏感片段 %q: %s", forbidden, log.Message)
		}
	}
	if !strings.Contains(log.Message, "[命令已隐藏]") {
		t.Fatalf("TaskLog.Message 缺少命令脱敏占位: %s", log.Message)
	}
}

type failingExecutor struct {
	err error
}

func (e *failingExecutor) Run(_ context.Context, _ model.Task, _ taskexec.LogFunc, _ taskexec.ProgressFunc) (int, error) {
	return 1, e.err
}

type failingRestoreExecutor struct {
	err   error
	calls int32
}

type legacyLineageSessionFake struct {
	publication.LineageSession
	mode   publication.LineageMode
	closed int32
}

func (session *legacyLineageSessionFake) Mode() publication.LineageMode {
	return session.mode
}

func (session *legacyLineageSessionFake) Close() error {
	atomic.AddInt32(&session.closed, 1)
	return nil
}

type legacyLineageGuardFake struct {
	session   publication.LineageSession
	err       error
	calls     int
	operation publication.ResticOperation
}

func (guard *legacyLineageGuardFake) Begin(_ context.Context, _ uint, operation publication.ResticOperation) (publication.LineageSession, error) {
	guard.calls++
	guard.operation = operation
	return guard.session, guard.err
}

type legacyBlockRecorderFake struct {
	blocks []publication.LegacyBlock
	err    error
}

func (recorder *legacyBlockRecorderFake) RecordLegacyBlock(_ context.Context, block publication.LegacyBlock) error {
	recorder.blocks = append(recorder.blocks, block)
	return recorder.err
}

type trackingRestoreExecutor struct {
	calls int32
	err   error
}

func (executor *trackingRestoreExecutor) Run(context.Context, model.Task, taskexec.LogFunc, taskexec.ProgressFunc) (int, error) {
	return 0, nil
}

func (executor *trackingRestoreExecutor) RunRestore(context.Context, model.Task, taskexec.LogFunc, taskexec.ProgressFunc) (int, error) {
	atomic.AddInt32(&executor.calls, 1)
	return 1, executor.err
}

var _ publication.LineageGuard = (*legacyLineageGuardFake)(nil)
var _ publication.LegacyBlockRecorder = (*legacyBlockRecorderFake)(nil)
var _ taskexec.RestoreExecutor = (*trackingRestoreExecutor)(nil)

func TestManagedResticRestoreLatestBlockedBeforeCredentialAndSSH(t *testing.T) {
	db := openManagerTestDB(t)
	restoreExecutor := &trackingRestoreExecutor{err: errors.New("restore must remain unreachable")}
	manager := NewManager(db, stubExecutorFactory{executor: restoreExecutor}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	taskEntity.ExecutorType = "restic"
	runID := createTestTaskRun(t, db, taskEntity.ID, "restore")

	session := &legacyLineageSessionFake{mode: publication.LineageExact}
	guard := &legacyLineageGuardFake{session: session}
	recorder := &legacyBlockRecorderFake{}
	manager.SetLineageGuard(guard)
	manager.SetLegacyBlockRecorder(recorder)
	var precheckCalls int32
	manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
		atomic.AddInt32(&precheckCalls, 1)
		return nil
	}

	manager.runRestoreTask(taskEntity.ID, runID, taskEntity)

	if guard.calls != 1 || guard.operation != publication.OperationLegacyRestoreLatest {
		t.Fatalf("guard calls=%d operation=%q", guard.calls, guard.operation)
	}
	if got := atomic.LoadInt32(&precheckCalls); got != 0 {
		t.Fatalf("managed restore reached remote precheck %d time(s)", got)
	}
	if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
		t.Fatalf("managed restore reached executor %d time(s)", got)
	}
	if len(recorder.blocks) != 1 {
		t.Fatalf("legacy blocks=%d, want 1", len(recorder.blocks))
	}
	block := recorder.blocks[0]
	if block.TaskID != taskEntity.ID || block.TaskRunID == nil || *block.TaskRunID != runID || block.Operation != publication.OperationLegacyRestoreLatest {
		t.Fatalf("unexpected legacy block: %+v", block)
	}
	if got := atomic.LoadInt32(&session.closed); got != 1 {
		t.Fatalf("session close count=%d, want 1", got)
	}

	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatalf("load restore run: %v", err)
	}
	if run.Status != "failed" || run.LastError != string("legacy_operation_blocked") {
		t.Fatalf("managed restore run status=%q last_error=%q", run.Status, run.LastError)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = manager.Shutdown(shutdownCtx)
}

func TestManagedRsyncRestoreLatestBlockedBeforePrecheckAndExecutor(t *testing.T) {
	db := openManagerTestDB(t)
	restoreExecutor := &trackingRestoreExecutor{err: errors.New("restore must remain unreachable")}
	manager := NewManager(db, stubExecutorFactory{executor: restoreExecutor}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	taskEntity.ExecutorType = "rsync"
	runID := createTestTaskRun(t, db, taskEntity.ID, "restore")

	session := &legacyLineageSessionFake{mode: publication.LineageExact}
	guard := &legacyLineageGuardFake{session: session}
	recorder := &legacyBlockRecorderFake{}
	manager.SetLineageGuard(guard)
	manager.SetLegacyBlockRecorder(recorder)
	var precheckCalls int32
	manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
		atomic.AddInt32(&precheckCalls, 1)
		return nil
	}

	manager.runRestoreTask(taskEntity.ID, runID, taskEntity)

	if guard.calls != 1 || guard.operation != publication.OperationLegacyRestoreLatest {
		t.Fatalf("guard calls=%d operation=%q", guard.calls, guard.operation)
	}
	if got := atomic.LoadInt32(&precheckCalls); got != 0 {
		t.Fatalf("managed Rsync restore reached remote precheck %d time(s)", got)
	}
	if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
		t.Fatalf("managed Rsync restore reached executor %d time(s)", got)
	}
	if len(recorder.blocks) != 1 || recorder.blocks[0].Operation != publication.OperationLegacyRestoreLatest {
		t.Fatalf("managed Rsync restore blocks=%+v", recorder.blocks)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = manager.Shutdown(shutdownCtx)
}

func TestPristineResticRestoreLatestRetainsCompatibility(t *testing.T) {
	db := openManagerTestDB(t)
	restoreExecutor := &trackingRestoreExecutor{err: errors.New("expected compatibility restore failure")}
	manager := NewManager(db, stubExecutorFactory{executor: restoreExecutor}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	taskEntity.ExecutorType = "restic"
	runID := createTestTaskRun(t, db, taskEntity.ID, "restore")

	session := &legacyLineageSessionFake{mode: publication.LineageCompatibility}
	guard := &legacyLineageGuardFake{session: session}
	recorder := &legacyBlockRecorderFake{}
	manager.SetLineageGuard(guard)
	manager.SetLegacyBlockRecorder(recorder)
	var precheckCalls int32
	manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
		atomic.AddInt32(&precheckCalls, 1)
		return nil
	}

	manager.runRestoreTask(taskEntity.ID, runID, taskEntity)

	if guard.calls != 1 || guard.operation != publication.OperationLegacyRestoreLatest {
		t.Fatalf("guard calls=%d operation=%q", guard.calls, guard.operation)
	}
	if got := atomic.LoadInt32(&precheckCalls); got != 1 {
		t.Fatalf("pristine restore precheck calls=%d, want 1", got)
	}
	if got := atomic.LoadInt32(&restoreExecutor.calls); got != 1 {
		t.Fatalf("pristine restore executor calls=%d, want 1", got)
	}
	if len(recorder.blocks) != 0 {
		t.Fatalf("pristine restore recorded %d legacy blocks", len(recorder.blocks))
	}
	if got := atomic.LoadInt32(&session.closed); got != 1 {
		t.Fatalf("session close count=%d, want 1", got)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = manager.Shutdown(shutdownCtx)
}

func TestManagedLegacyRestoreBlockCleansReservationMarkers(t *testing.T) {
	db := openManagerTestDB(t)
	restoreExecutor := &trackingRestoreExecutor{err: errors.New("restore must remain unreachable")}
	manager := NewManager(db, stubExecutorFactory{executor: restoreExecutor}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("executor_type", "restic").Error; err != nil {
		t.Fatal(err)
	}
	createSuccessfulBackupTaskRun(t, db, taskEntity.ID)
	manager.SetNodeWriteAdmission(&nodeWriteAdmissionFake{})
	session := &legacyLineageSessionFake{mode: publication.LineageExact}
	manager.SetLineageGuard(&legacyLineageGuardFake{session: session})
	manager.SetLegacyBlockRecorder(&legacyBlockRecorderFake{})
	var precheckCalls atomic.Int32
	manager.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
		precheckCalls.Add(1)
		return nil
	}

	runID, err := manager.TriggerRestore(taskEntity.ID, "/tmp/managed-legacy-block")
	if err != nil {
		t.Fatalf("TriggerRestore: %v", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}

	if _, ok := manager.pendingRuns.Load(taskEntity.ID); ok {
		t.Fatal("managed legacy restore block leaked pendingRuns marker")
	}
	if manager.isNodeRestoring(taskEntity.NodeID) {
		t.Fatal("managed legacy restore block leaked restoreNodes marker")
	}
	if got := precheckCalls.Load(); got != 0 {
		t.Fatalf("managed legacy restore block reached precheck %d time(s)", got)
	}
	if got := atomic.LoadInt32(&restoreExecutor.calls); got != 0 {
		t.Fatalf("managed legacy restore block reached executor %d time(s)", got)
	}
	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != "failed" || run.LastError != "legacy_operation_blocked" {
		t.Fatalf("managed legacy restore run status=%q last_error=%q", run.Status, run.LastError)
	}
}

type exactAnomalySinkFake struct {
	findings []anomaly.Finding
}

func (sink *exactAnomalySinkFake) Raise(_ context.Context, finding anomaly.Finding) error {
	sink.findings = append(sink.findings, finding)
	return nil
}

func TestManagerObserveCommittedDispatchesExactAnomalyBestEffort(t *testing.T) {
	db := openManagerTestDB(t)
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	taskEntity := seedTaskForManagerTest(t, db)
	taskEntity.ExecutorType = "restic"
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("executor_type", "restic").Error; err != nil {
		t.Fatal(err)
	}
	currentID := strings.Repeat("a", 64)
	previousID := strings.Repeat("b", 64)
	var calls int
	manager.SetExactAnomalyAnalyzer(func(_ context.Context, task model.Task, runID uint, current, previous string) ([]anomaly.Finding, error) {
		calls++
		if task.ID != taskEntity.ID || runID != 17 || current != currentID || previous != previousID {
			t.Fatalf("exact anomaly request task=%d run=%d current=%q previous=%q", task.ID, runID, current, previous)
		}
		return []anomaly.Finding{{NodeID: task.NodeID, Detector: "snapshot_diff", Metric: "snapshot_churn"}}, nil
	})
	sink := &exactAnomalySinkFake{}
	manager.SetAnomalySink(sink)

	manager.ObserveCommitted(context.Background(), publication.Outcome{
		TaskID: taskEntity.ID, TaskRunID: 17, State: backupasset.RecoveryPointCommitted,
		NativePointID: currentID, PreviousNativePointID: previousID,
	})

	if calls != 1 || len(sink.findings) != 1 {
		t.Fatalf("exact analyzer calls=%d findings=%+v", calls, sink.findings)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = manager.Shutdown(shutdownCtx)
}

func (e *failingRestoreExecutor) Run(_ context.Context, _ model.Task, _ taskexec.LogFunc, _ taskexec.ProgressFunc) (int, error) {
	return 0, nil
}

func (e *failingRestoreExecutor) RunRestore(_ context.Context, _ model.Task, _ taskexec.LogFunc, _ taskexec.ProgressFunc) (int, error) {
	atomic.AddInt32(&e.calls, 1)
	return 1, e.err
}

func TestRunTaskSanitizesExecutorFailureLastError(t *testing.T) {
	db := openManagerTestDB(t)
	execErr := errors.New(`backup failed for /srv/private/source to root@backup.internal.example:/repo/tenant-a via https://backup.internal.example/api?token=FAKE_EXECUTOR_TOKEN_FOR_TEST_ONLY`)
	m := NewManager(db, stubExecutorFactory{executor: &failingExecutor{err: execErr}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")

	m.runTask(taskEntity.ID, runID, "manual", generateChainRunID())

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)

	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatalf("查询 TaskRun 失败: %v", err)
	}
	if run.Status != "failed" {
		t.Fatalf("期望 TaskRun failed，实际 %q", run.Status)
	}
	assertTaskRuntimeTextSanitized(t, run.LastError, []string{"/srv/private/source", "backup.internal.example", "/repo/tenant-a", "FAKE_EXECUTOR_TOKEN_FOR_TEST_ONLY"})

	var updated model.Task
	if err := db.First(&updated, taskEntity.ID).Error; err != nil {
		t.Fatalf("查询 Task 失败: %v", err)
	}
	assertTaskRuntimeTextSanitized(t, updated.LastError, []string{"/srv/private/source", "backup.internal.example", "/repo/tenant-a", "FAKE_EXECUTOR_TOKEN_FOR_TEST_ONLY"})
}

func TestRunRestoreTaskSanitizesPrecheckFailureLastError(t *testing.T) {
	db := openManagerTestDB(t)
	precheckErr := errors.New(`target /srv/private/restore unavailable on restore-precheck.internal.example output=/tmp/precheck-output token=FAKE_RESTORE_PRECHECK_TOKEN_FOR_TEST_ONLY`)
	restoreExec := &failingRestoreExecutor{err: errors.New("restore executor should not run")}
	m := NewManager(db, stubExecutorFactory{executor: restoreExec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	m.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
		return precheckErr
	}
	taskEntity := seedTaskForManagerTest(t, db)
	taskEntity.RsyncSource = "/backup/private/source"
	taskEntity.RsyncTarget = "/srv/private/restore"
	taskEntity.ExecutorConfig = `{"publication_mode":"versioned_full_copy"}`
	runID := createTestTaskRun(t, db, taskEntity.ID, "restore")

	m.runRestoreTask(taskEntity.ID, runID, taskEntity)
	if atomic.LoadInt32(&restoreExec.calls) != 0 {
		t.Fatalf("恢复前检查失败时不应调用恢复执行器，实际调用 %d 次", atomic.LoadInt32(&restoreExec.calls))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)

	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatalf("查询 TaskRun 失败: %v", err)
	}
	if run.Status != "failed" {
		t.Fatalf("期望恢复前检查 TaskRun failed，实际 %q", run.Status)
	}
	assertTaskRuntimeTextSanitized(t, run.LastError, []string{"/srv/private/restore", "/tmp/precheck-output", "restore-precheck.internal.example", "FAKE_RESTORE_PRECHECK_TOKEN_FOR_TEST_ONLY"})

	var logs []model.TaskLog
	if err := db.Where("task_run_id = ?", runID).Find(&logs).Error; err != nil {
		t.Fatalf("查询恢复日志失败: %v", err)
	}
	if len(logs) == 0 {
		t.Fatalf("期望恢复前检查失败写入任务日志")
	}
	for _, logEntry := range logs {
		assertTaskRuntimeTextSanitized(t, logEntry.Message, []string{"/srv/private/restore", "/tmp/precheck-output", "restore-precheck.internal.example", "FAKE_RESTORE_PRECHECK_TOKEN_FOR_TEST_ONLY"})
	}
}

func TestRunRestoreTaskSanitizesRestoreFailureLastError(t *testing.T) {
	db := openManagerTestDB(t)
	restoreErr := errors.New(`restore failed from /backup/private/source to /srv/private/restore on restore.internal.example via https://restore.internal.example/api?token=FAKE_RESTORE_TOKEN_FOR_TEST_ONLY`)
	restoreExec := &failingRestoreExecutor{err: restoreErr}
	m := NewManager(db, stubExecutorFactory{executor: restoreExec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	m.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error {
		return nil
	}
	taskEntity := seedTaskForManagerTest(t, db)
	taskEntity.RsyncSource = "/backup/private/source"
	taskEntity.RsyncTarget = "/srv/private/restore"
	runID := createTestTaskRun(t, db, taskEntity.ID, "restore")

	m.runRestoreTask(taskEntity.ID, runID, taskEntity)
	if atomic.LoadInt32(&restoreExec.calls) != 1 {
		t.Fatalf("期望执行恢复执行器失败路径，实际调用 %d 次", atomic.LoadInt32(&restoreExec.calls))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)

	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatalf("查询 TaskRun 失败: %v", err)
	}
	if run.Status != "failed" {
		t.Fatalf("期望恢复 TaskRun failed，实际 %q", run.Status)
	}
	assertTaskRuntimeTextSanitized(t, run.LastError, []string{"/backup/private/source", "/srv/private/restore", "restore.internal.example", "FAKE_RESTORE_TOKEN_FOR_TEST_ONLY"})

	var logs []model.TaskLog
	if err := db.Where("task_run_id = ?", runID).Find(&logs).Error; err != nil {
		t.Fatalf("查询恢复日志失败: %v", err)
	}
	if len(logs) == 0 {
		t.Fatalf("期望恢复失败写入任务日志")
	}
	for _, logEntry := range logs {
		assertTaskRuntimeTextSanitized(t, logEntry.Message, []string{"/backup/private/source", "/srv/private/restore", "restore.internal.example", "FAKE_RESTORE_TOKEN_FOR_TEST_ONLY"})
	}
}

func TestMaintenanceMessagesSanitizeRuntimeEvidence(t *testing.T) {
	db := openManagerTestDB(t)
	m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)

	retentionErr := sanitizeTaskLastError(`restic 保留清理失败: remove /srv/private/repo on backup.internal.example token=FAKE_RETENTION_ALERT_TOKEN_FOR_TEST_ONLY, 输出: /tmp/raw-output`)
	m.logDispatcher.Dispatch(0, nil, "error", retentionErr, "")
	_ = m.alertDispatcher.RaiseRetentionFailure(7, "policy-runtime", "node-runtime", 9, retentionErr)

	integrityErr := sanitizeTaskLastError(`rclone 完整性检查失败: compare /srv/private/source to s3:tenant/private on integrity.internal.example token=FAKE_INTEGRITY_ALERT_TOKEN_FOR_TEST_ONLY, 输出: /tmp/raw-output`)
	m.logDispatcher.Dispatch(0, nil, "error", integrityErr, "")
	_ = m.alertDispatcher.RaiseIntegrityCheckFailure(8, "policy-runtime", "node-runtime", 10, integrityErr)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)

	var logs []model.TaskLog
	if err := db.Find(&logs).Error; err != nil {
		t.Fatalf("查询维护日志失败: %v", err)
	}
	if len(logs) != 2 {
		t.Fatalf("期望写入 2 条维护日志，实际 %d", len(logs))
	}
	for _, logEntry := range logs {
		assertTaskRuntimeTextSanitized(t, logEntry.Message, []string{"/srv/private/repo", "/srv/private/source", "s3:tenant/private", "backup.internal.example", "integrity.internal.example", "FAKE_RETENTION_ALERT_TOKEN_FOR_TEST_ONLY", "FAKE_INTEGRITY_ALERT_TOKEN_FOR_TEST_ONLY", "/tmp/raw-output"})
	}

	var alerts []model.Alert
	if err := db.Find(&alerts).Error; err != nil {
		t.Fatalf("查询维护告警失败: %v", err)
	}
	if len(alerts) != 2 {
		t.Fatalf("期望写入 2 条维护告警，实际 %d", len(alerts))
	}
	for _, alert := range alerts {
		assertTaskRuntimeTextSanitized(t, alert.Message, []string{"/srv/private/repo", "/srv/private/source", "s3:tenant/private", "backup.internal.example", "integrity.internal.example", "FAKE_RETENTION_ALERT_TOKEN_FOR_TEST_ONLY", "FAKE_INTEGRITY_ALERT_TOKEN_FOR_TEST_ONLY", "/tmp/raw-output"})
	}
}

// TestRestoreBlockedByInFlightNormalTask 验证即使普通任务已经进入 runTask() 但尚未将
// 自身状态更新为 running，restore 触发仍会被节点级互斥阻塞（无 TOCTOU 竞态窗口）。
func TestRestoreBlockedByInFlightNormalTask(t *testing.T) {
	db := openManagerTestDB(t)
	exec := newBlockingExecutor()
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)

	t1, t2 := seedTwoTasksSameNode(t, db)

	// task2 需要有成功记录才能触发恢复
	createSuccessfulBackupTaskRun(t, db, t2.ID)

	// 触发 task1（普通任务），等待它进入 executor（此时 Task.Status 已更新为 running）
	_, err := m.TriggerManual(t1.ID)
	if err != nil {
		t.Fatalf("触发普通任务失败: %v", err)
	}
	select {
	case <-exec.started:
	case <-time.After(3 * time.Second):
		t.Fatal("等待普通任务开始执行超时")
	}

	// 普通任务正在运行，尝试对同节点另一个任务触发恢复 — 应被 DB 冲突查询阻塞
	_, err = m.TriggerRestore(t2.ID, "")
	if err == nil {
		t.Fatal("同节点有普通任务运行时，恢复应被阻塞")
	}
	if !strings.Contains(err.Error(), "任务正在运行") {
		t.Fatalf("错误信息应提及任务正在运行，实际: %v", err)
	}

	// 释放普通任务
	close(exec.release)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)
}

// seedTwoTasksSameNode 创建同节点、不同策略的两个 rsync 任务，用于互斥测试。
func seedTwoTasksSameNode(t *testing.T, db *gorm.DB) (model.Task, model.Task) {
	t.Helper()
	node := model.Node{Name: "node-mutex-test", Host: "", Port: 22, Username: "root", AuthType: "key"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	p1 := model.Policy{Name: "policy-mutex-1", SourcePath: "/src1", TargetPath: "/dst1", CronSpec: "@daily"}
	p2 := model.Policy{Name: "policy-mutex-2", SourcePath: "/src2", TargetPath: "/dst2", CronSpec: "@daily"}
	db.Create(&p1)
	db.Create(&p2)
	t1 := model.Task{Name: "t-mutex-1", NodeID: node.ID, ExecutorType: "rsync", Status: string(StatusPending), RsyncSource: t.TempDir() + "/", RsyncTarget: t.TempDir(), PolicyID: &p1.ID}
	t2 := model.Task{Name: "t-mutex-2", NodeID: node.ID, ExecutorType: "rsync", Status: string(StatusPending), RsyncSource: t.TempDir() + "/", RsyncTarget: t.TempDir(), PolicyID: &p2.ID}
	db.Create(&t1)
	db.Create(&t2)
	return t1, t2
}

// TestRestoreNodeMutexBlocksNormalTask 验证恢复期间同节点的普通任务被阻塞。
func TestRestoreNodeMutexBlocksNormalTask(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)

	t1, t2 := seedTwoTasksSameNode(t, db)

	// 模拟 task1 有恢复任务正在运行
	m.restoreNodes.Store(t1.NodeID, t1.ID)

	// 触发 task2（同节点不同策略）应被阻塞
	_, err := m.TriggerManual(t2.ID)
	if err == nil {
		t.Fatal("同节点有恢复任务时，普通任务应被阻塞")
	}
	if !strings.Contains(err.Error(), "恢复任务正在运行") {
		t.Fatalf("错误信息应提及恢复任务，实际: %v", err)
	}

	// 恢复完成，解除节点互斥
	m.restoreNodes.Delete(t1.NodeID)

	// 现在触发应成功
	runID, err := m.TriggerManual(t2.ID)
	if err != nil {
		t.Fatalf("恢复完成后触发应成功: %v", err)
	}
	if runID == 0 {
		t.Fatal("期望返回非零 runID")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)
}

// TestRestoreNodeMutexBlocksConcurrentRestore 验证同节点不允许并发恢复。
func TestRestoreNodeMutexBlocksConcurrentRestore(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)

	t1, t2 := seedTwoTasksSameNode(t, db)

	// task1 和 task2 都需要有成功记录才能触发恢复
	createSuccessfulBackupTaskRun(t, db, t1.ID)
	createSuccessfulBackupTaskRun(t, db, t2.ID)

	// 模拟 task1 有恢复正在运行
	m.restoreNodes.Store(t1.NodeID, t1.ID)
	m.pendingRuns.Store(t1.ID, struct{}{}) // 标记 task1 正在执行

	// 尝试对 task2 触发恢复 — 应因节点互斥被拒绝
	_, err := m.TriggerRestore(t2.ID, "")
	if err == nil {
		t.Fatal("同节点已有恢复时，另一个恢复应被阻塞")
	}
	if !strings.Contains(err.Error(), "恢复任务正在运行") {
		t.Fatalf("错误信息应提及恢复任务，实际: %v", err)
	}

	m.restoreNodes.Delete(t1.NodeID)
	m.pendingRuns.Delete(t1.ID)
}

// TestRestoreNodeMutexRegisteredSynchronously 验证节点互斥在 TriggerRestore 同步返回时即已生效，
// 不存在触发到 goroutine 启动之间的竞态窗口。
func TestRestoreNodeMutexRegisteredSynchronously(t *testing.T) {
	db := openManagerTestDB(t)
	exec := &successExecutor{}
	m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)

	t1, t2 := seedTwoTasksSameNode(t, db)

	// task1 需要有成功记录才能触发恢复
	createSuccessfulBackupTaskRun(t, db, t1.ID)

	// 填满 semaphore，使 restore goroutine 阻塞在排队阶段
	for i := 0; i < cap(m.semaphore); i++ {
		m.semaphore <- struct{}{}
	}

	// 触发恢复 — goroutine 会阻塞在 semaphore，但 restoreNodes 已在同步路径中注册
	_, err := m.TriggerRestore(t1.ID, "/tmp/restore-test")
	if err != nil {
		t.Fatalf("触发恢复失败: %v", err)
	}

	// TriggerRestore 同步返回后立即断言（无 sleep），节点已标记为正在恢复
	if !m.isNodeRestoring(t1.NodeID) {
		t.Fatal("TriggerRestore 返回后，节点应立即标记为正在恢复（无竞态窗口）")
	}

	// 同节点普通任务应被阻塞
	_, err = m.TriggerManual(t2.ID)
	if err == nil {
		t.Fatal("恢复排队期间，同节点普通任务应被阻塞")
	}
	if !strings.Contains(err.Error(), "恢复任务正在运行") {
		t.Fatalf("错误信息应提及恢复任务，实际: %v", err)
	}

	// 取消恢复任务并释放 semaphore
	_ = m.Cancel(t1.ID)
	for i := 0; i < cap(m.semaphore); i++ {
		<-m.semaphore
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = m.Shutdown(ctx)

	// 恢复取消后，节点应不再标记
	if m.isNodeRestoring(t1.NodeID) {
		t.Fatal("恢复取消后，节点不应再标记为正在恢复")
	}
}

func TestTaskArchiveSkipsScheduleReloadForArchivedTask(t *testing.T) {
	db := openManagerTestDB(t)
	if err := db.AutoMigrate(&model.BackupRepository{}, &model.TaskRepositoryLink{}, &model.RecoveryPoint{}); err != nil {
		t.Fatalf("migrate archive manager tables: %v", err)
	}
	cron := scheduler.NewCronScheduler()
	manager := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, cron, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	t.Cleanup(cron.Stop)
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&taskEntity).Updates(map[string]any{
		"enabled":     true,
		"cron_spec":   "*/5 * * * *",
		"archived_at": time.Date(2026, 8, 18, 14, 0, 0, 0, time.UTC),
	}).Error; err != nil {
		t.Fatalf("seed archived enabled task: %v", err)
	}

	if err := manager.LoadSchedules(context.Background()); err != nil {
		t.Fatalf("LoadSchedules: %v", err)
	}
	var reloaded model.Task
	if err := db.First(&reloaded, taskEntity.ID).Error; err != nil {
		t.Fatalf("reload archived task: %v", err)
	}
	if reloaded.NextRunAt != nil {
		t.Fatalf("archived task was rescheduled, next_run_at=%v", reloaded.NextRunAt)
	}

	live := model.Task{
		Name:         "live-archive-source",
		NodeID:       taskEntity.NodeID,
		ExecutorType: "rsync",
		Status:       string(StatusPending),
		RsyncSource:  "/tmp/src",
		RsyncTarget:  "/tmp/dst",
		CronSpec:     "*/5 * * * *",
		Enabled:      true,
	}
	if err := db.Create(&live).Error; err != nil {
		t.Fatalf("seed live archive source: %v", err)
	}
	result, err := manager.Archive(context.Background(), live.ID)
	if err != nil {
		t.Fatalf("Manager.Archive: %v", err)
	}
	if !result.Archived || result.ProviderBytesDeleted {
		t.Fatalf("manager archive result=%+v", result)
	}
	var archived model.Task
	if err := db.First(&archived, live.ID).Error; err != nil {
		t.Fatalf("reload manager-archived task: %v", err)
	}
	if archived.Enabled || archived.ArchivedAt == nil {
		t.Fatalf("manager archive left task enabled=%v archived_at=%v", archived.Enabled, archived.ArchivedAt)
	}

	if err := manager.Resume(archived.ID); !errors.Is(err, ErrTaskArchived) {
		t.Fatalf("Resume archived task error=%v, want ErrTaskArchived", err)
	}
	if runID, err := manager.TriggerRestore(archived.ID, ""); !errors.Is(err, ErrTaskArchived) || runID != 0 {
		t.Fatalf("TriggerRestore archived task runID=%d error=%v, want ErrTaskArchived", runID, err)
	}
	var stillArchived model.Task
	if err := db.First(&stillArchived, archived.ID).Error; err != nil {
		t.Fatalf("reload after archived resume: %v", err)
	}
	if stillArchived.Enabled || stillArchived.ArchivedAt == nil || stillArchived.NextRunAt != nil {
		t.Fatalf("archived resume mutated schedule: enabled=%v archived_at=%v next_run_at=%v", stillArchived.Enabled, stillArchived.ArchivedAt, stillArchived.NextRunAt)
	}
}

func TestRunTaskFlushesThroughputOnSuccessAndWarning(t *testing.T) {
	t.Run("success_flushes_immediately", func(t *testing.T) {
		db := openManagerTestDB(t)
		exec := &sampleExecutor{samples: []taskexec.ProgressSample{
			{ThroughputMbps: 88.5, Percent: 100},
		}}
		m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
		shutdownManagerOnCleanup(t, m)

		node := model.Node{Name: "throughput-node", Host: "10.0.30.1", Username: "root", AuthType: "key", BackupDir: "tp-node"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		taskEntity := model.Task{
			Name: "throughput-success", NodeID: node.ID, ExecutorType: "command",
			Command: "true", Status: string(StatusPending), Enabled: true,
		}
		if err := db.Create(&taskEntity).Error; err != nil {
			t.Fatal(err)
		}
		runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
		m.runTask(taskEntity.ID, runID, "manual", generateChainRunID())

		var run model.TaskRun
		if err := db.First(&run, runID).Error; err != nil {
			t.Fatal(err)
		}
		if run.Status != model.TaskRunStatusSuccess || run.ThroughputMbps != 88.5 {
			t.Fatalf("success run status=%q throughput=%v, want success and 88.5", run.Status, run.ThroughputMbps)
		}
	})

	t.Run("warning_persists_throughput", func(t *testing.T) {
		db := openManagerTestDB(t)
		exec := &sampleExecutor{samples: []taskexec.ProgressSample{
			{ThroughputMbps: 64.25, Percent: 100},
		}}
		m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
		shutdownManagerOnCleanup(t, m)

		node := model.Node{Name: "throughput-warn-node", Host: "10.0.30.2", Username: "root", AuthType: "key", BackupDir: "tp-warn-node"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		policy := model.Policy{
			Name: "warn-verify-policy", SourcePath: "/nonexistent/source", TargetPath: "/nonexistent/target",
			VerifyEnabled: true, VerifySampleRate: 100, Enabled: true,
		}
		if err := model.CreatePolicyWithExplicitValues(db, &policy, model.PolicyCreateExplicitColumns()...); err != nil {
			t.Fatal(err)
		}
		// Command task with verify_enabled=true & unsupported verify target produces warning status via verifier.
		taskEntity := model.Task{
			Name: "throughput-warning", NodeID: node.ID, PolicyID: &policy.ID,
			ExecutorType: "restic", RsyncSource: "/nonexistent/src", RsyncTarget: "/nonexistent/target",
			Status: string(StatusPending), Enabled: true,
		}
		if err := db.Create(&taskEntity).Error; err != nil {
			t.Fatal(err)
		}
		runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
		m.runTask(taskEntity.ID, runID, "manual", generateChainRunID())

		var run model.TaskRun
		if err := db.First(&run, runID).Error; err != nil {
			t.Fatal(err)
		}
		if run.Status != model.TaskRunStatusWarning || run.ThroughputMbps != 64.25 {
			t.Fatalf("warning run status=%q throughput=%v, want warning and 64.25", run.Status, run.ThroughputMbps)
		}
	})
}

func TestManagerPausePropagatesCancelErrorWhenCancelRunningTrue(t *testing.T) {
	db := openManagerTestDB(t)
	m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)

	node := model.Node{Name: "pause-cancel-err-node", Host: "10.0.31.1", Username: "root", AuthType: "key", BackupDir: "pause-cancel-err"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	taskEntity := model.Task{
		Name: "pause-cancel-err-task", NodeID: node.ID, ExecutorType: "command",
		Command: "true", Status: string(StatusRunning), Enabled: true,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatal(err)
	}
	futureLease := time.Now().UTC().Add(time.Hour)
	run := model.TaskRun{
		TaskID: taskEntity.ID, NodeIDSnapshot: node.ID, TriggerType: "manual",
		Status: model.TaskRunStatusRunning, ExecutionOwnerID: "foreign-owner-id",
		ExecutionLeaseUntil: &futureLease,
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}

	err := m.Pause(taskEntity.ID, true)
	if err == nil || !errors.Is(err, errTaskCancelConflict) {
		t.Fatalf("Pause(cancelRunning=true) with foreign active lease error=%v, want errTaskCancelConflict", err)
	}
	var updated model.Task
	if err := db.First(&updated, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updated.Enabled {
		t.Fatalf("task should still be disabled even when cancel fails: %+v", updated)
	}
}

func TestManagerPauseCancelRunningCoversRestoreAndRetryingRuns(t *testing.T) {
	t.Run("active restore TaskRun on success task is canceled and keeps task success", func(t *testing.T) {
		db := openManagerTestDB(t)
		m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
		shutdownManagerOnCleanup(t, m)

		node := model.Node{Name: "pause-restore-node", Host: "10.0.31.2", Username: "root", AuthType: "key", BackupDir: "pause-restore"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		taskEntity := model.Task{
			Name: "pause-restore-task", NodeID: node.ID, ExecutorType: "command",
			Command: "true", Status: string(StatusSuccess), Enabled: true,
		}
		if err := db.Create(&taskEntity).Error; err != nil {
			t.Fatal(err)
		}
		startedAt := time.Now().UTC().Add(-time.Second)
		run := model.TaskRun{
			TaskID: taskEntity.ID, NodeIDSnapshot: node.ID, TriggerType: "restore",
			Status: model.TaskRunStatusRunning, StartedAt: &startedAt, ExecutionOwnerID: m.executionOwnerID,
		}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}

		if err := m.Pause(taskEntity.ID, true); err != nil {
			t.Fatalf("Pause(cancelRunning=true) on active restore run failed: %v", err)
		}

		var updatedTask model.Task
		if err := db.First(&updatedTask, taskEntity.ID).Error; err != nil {
			t.Fatal(err)
		}
		if updatedTask.Enabled || updatedTask.Status != string(StatusSuccess) {
			t.Fatalf("updatedTask = %+v, want enabled=false status=success", updatedTask)
		}
		var updatedRun model.TaskRun
		if err := db.First(&updatedRun, run.ID).Error; err != nil {
			t.Fatal(err)
		}
		if updatedRun.Status != model.TaskRunStatusCanceled {
			t.Fatalf("restore run status = %q, want canceled", updatedRun.Status)
		}
	})

	t.Run("foreign-owned restore TaskRun on disabled task propagates cancel error", func(t *testing.T) {
		db := openManagerTestDB(t)
		m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
		shutdownManagerOnCleanup(t, m)

		node := model.Node{Name: "pause-restore-foreign-node", Host: "10.0.31.3", Username: "root", AuthType: "key", BackupDir: "pause-restore-foreign"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		taskEntity := model.Task{
			Name: "pause-restore-foreign-task", NodeID: node.ID, ExecutorType: "command",
			Command: "true", Status: string(StatusSuccess), Enabled: false,
		}
		if err := db.Create(&taskEntity).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("enabled", false).Error; err != nil {
			t.Fatal(err)
		}
		futureLease := time.Now().UTC().Add(time.Hour)
		run := model.TaskRun{
			TaskID: taskEntity.ID, NodeIDSnapshot: node.ID, TriggerType: "restore",
			Status: model.TaskRunStatusRunning, ExecutionOwnerID: "foreign-restore-owner",
			ExecutionLeaseUntil: &futureLease,
		}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}

		err := m.Pause(taskEntity.ID, true)
		if err == nil || !errors.Is(err, errTaskCancelConflict) {
			t.Fatalf("Pause(cancelRunning=true) on foreign restore run error=%v, want errTaskCancelConflict", err)
		}
	})

	t.Run("retrying task with active run and cancelRunning=true invokes Cancel before marking canceled", func(t *testing.T) {
		db := openManagerTestDB(t)
		m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
		shutdownManagerOnCleanup(t, m)

		node := model.Node{Name: "pause-retrying-node", Host: "10.0.31.4", Username: "root", AuthType: "key", BackupDir: "pause-retrying"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		taskEntity := model.Task{
			Name: "pause-retrying-task", NodeID: node.ID, ExecutorType: "command",
			Command: "true", Status: string(StatusRetrying), Enabled: true,
		}
		if err := db.Create(&taskEntity).Error; err != nil {
			t.Fatal(err)
		}
		futureLease := time.Now().UTC().Add(time.Hour)
		run := model.TaskRun{
			TaskID: taskEntity.ID, NodeIDSnapshot: node.ID, TriggerType: "retry",
			Status: model.TaskRunStatusRetrying, ExecutionOwnerID: "foreign-retry-owner",
			ExecutionLeaseUntil: &futureLease,
		}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}

		err := m.Pause(taskEntity.ID, true)
		if err == nil || !errors.Is(err, errTaskCancelConflict) {
			t.Fatalf("Pause(cancelRunning=true) on foreign retrying run error=%v, want errTaskCancelConflict", err)
		}
	})
}
