package task

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"xirang/backend/internal/model"
	taskexec "xirang/backend/internal/task/executor"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type delayedRestoreExecutor struct {
	entered  chan struct{}
	canceled chan struct{}
	release  chan struct{}
}

func (e *delayedRestoreExecutor) Run(context.Context, model.Task, taskexec.LogFunc, taskexec.ProgressFunc) (int, error) {
	return 0, nil
}

func (e *delayedRestoreExecutor) RunRestore(ctx context.Context, _ model.Task, _ taskexec.LogFunc, _ taskexec.ProgressFunc) (int, error) {
	close(e.entered)
	<-ctx.Done()
	close(e.canceled)
	<-e.release
	return -1, ctx.Err()
}

func TestRestoreCancellationRetainsLeaseUntilProviderReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := openConcurrentManagerTestDB(t)
		exec := &delayedRestoreExecutor{entered: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
		m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
		shutdownManagerOnCleanup(t, m)
		m.executionLeaseDuration = 120 * time.Millisecond
		m.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error { return nil }
		taskEntity := seedTaskForManagerTest(t, db)
		if err := db.Model(&taskEntity).Updates(map[string]interface{}{"executor_type": "command", "status": string(StatusSuccess)}).Error; err != nil {
			t.Fatal(err)
		}
		taskEntity.ExecutorType = "command"
		runID := createTestTaskRun(t, db, taskEntity.ID, "restore")
		ctx, ownership, ok := m.claimPendingRunOwnership(taskEntity.ID)
		if !ok {
			t.Fatal("claim ownership")
		}
		m.releasePendingRunAdmission(ownership)
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(exec.release) }) }
		finished := make(chan struct{})
		defer func() {
			ownership.cancel()
			release()
			<-finished
		}()
		go func() {
			defer close(finished)
			m.runRestoreTaskWithContext(taskEntity.ID, runID, taskEntity, ctx, ownership, ownership.cancel)
		}()
		select {
		case <-exec.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("restore did not start")
		}
		var before model.TaskRun
		if err := db.First(&before, runID).Error; err != nil || before.ExecutionLeaseUntil == nil || !before.ExecutionLeaseUntil.After(time.Now()) {
			t.Fatalf("read live pre-cancel lease: lease=%v err=%v", before.ExecutionLeaseUntil, err)
		}
		if err := m.Cancel(taskEntity.ID); err != nil {
			t.Fatal(err)
		}
		select {
		case <-exec.canceled:
		case <-time.After(3 * time.Second):
			t.Fatal("provider did not receive cancellation")
		}
		synctest.Wait()
		var canceled model.TaskRun
		if err := db.First(&canceled, runID).Error; err != nil || canceled.ExecutionLeaseUntil == nil || !canceled.ExecutionLeaseUntil.After(time.Now()) {
			t.Fatalf("read live cancellation lease: lease=%v err=%v", canceled.ExecutionLeaseUntil, err)
		}
		// Cross the original expiry and the expiry of a single renewal while the provider drains.
		checkpoint := time.NewTimer(time.Until(*before.ExecutionLeaseUntil) + m.executionLeaseDuration/2)
		defer checkpoint.Stop()
		select {
		case <-checkpoint.C:
		case <-finished:
			t.Fatal("restore finished before provider returned")
		case <-time.After(3 * time.Second):
			t.Fatal("lease checkpoint did not arrive")
		}
		synctest.Wait()
		select {
		case <-finished:
			t.Fatal("restore finished before provider returned")
		default:
		}
		var run model.TaskRun
		if err := db.First(&run, runID).Error; err != nil {
			t.Fatal(err)
		}
		if run.Status != model.TaskRunStatusRunning || run.ExecutionOwnerID != m.executionOwnerID || run.ExecutionLeaseUntil == nil || !run.ExecutionLeaseUntil.After(*canceled.ExecutionLeaseUntil) || !run.ExecutionLeaseUntil.After(time.Now()) {
			t.Fatalf("provider still draining but fence lost: status=%s owner=%s before=%v lease=%v now=%v", run.Status, run.ExecutionOwnerID, canceled.ExecutionLeaseUntil, run.ExecutionLeaseUntil, time.Now())
		}
		other := &Manager{db: db, executionOwnerID: "other-owner"}
		if claimed, err := other.claimTaskRunOwner(context.Background(), taskEntity.ID, runID); err != nil || claimed {
			t.Fatalf("foreign claim=%v err=%v", claimed, err)
		}
		release()
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			t.Fatal("restore did not finish")
		}
		var final model.TaskRun
		if err := db.First(&final, runID).Error; err != nil {
			t.Fatal(err)
		}
		if final.Status != model.TaskRunStatusCanceled || final.FinishedAt == nil || final.ExecutionOwnerID != "" || final.ExecutionLeaseUntil != nil {
			t.Fatalf("restore did not release lease: status=%s finished=%v owner=%s lease=%v", final.Status, final.FinishedAt, final.ExecutionOwnerID, final.ExecutionLeaseUntil)
		}
	})
}

func TestCancelDuringMetricFlushPreventsSuccessAndWarning(t *testing.T) {
	for _, warning := range []bool{false, true} {
		name := "success"
		if warning {
			name = "warning"
		}
		t.Run(name, func(t *testing.T) {
			db := openConcurrentManagerTestDB(t)
			exec := &sampleExecutor{samples: []taskexec.ProgressSample{{ThroughputMbps: 10}}}
			m := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, m)
			if err := m.sampleWriter.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			writer := NewSampleWriter(db, 8, nil)
			writer.started.Store(true)
			m.sampleWriter = writer
			entered, release := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(writer.done)
				select {
				case reply := <-writer.flushCh:
					close(entered)
					<-release
					reply.reply <- nil
				case <-release:
				}
			}()
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			taskEntity := seedTaskForManagerTest(t, db)
			updates := map[string]interface{}{"executor_type": "command", "command": "true", "enabled": true}
			if warning {
				policy := model.Policy{Name: "flush-warning", SourcePath: "/nonexistent/source", TargetPath: "/nonexistent/target", VerifyEnabled: true, VerifySampleRate: 100, Enabled: true}
				if err := model.CreatePolicyWithExplicitValues(db, &policy, model.PolicyCreateExplicitColumns()...); err != nil {
					t.Fatal(err)
				}
				updates["executor_type"] = "restic"
				updates["policy_id"] = policy.ID
				updates["rsync_source"] = "/nonexistent/source"
				updates["rsync_target"] = "/nonexistent/target"
			}
			if err := db.Model(&taskEntity).Updates(updates).Error; err != nil {
				t.Fatal(err)
			}
			downstream := model.Task{Name: "flush-downstream", NodeID: taskEntity.NodeID, ExecutorType: "command", Command: "true", Status: string(StatusPending), DependsOnTaskID: &taskEntity.ID}
			if err := db.Create(&downstream).Error; err != nil {
				t.Fatal(err)
			}
			runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
			ctx, ownership, ok := m.claimPendingRunOwnership(taskEntity.ID)
			if !ok {
				t.Fatal("claim ownership")
			}
			m.releasePendingRunAdmission(ownership)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				m.runTaskWithContext(taskEntity.ID, runID, "manual", generateChainRunID(), ctx, ownership, ownership.cancel)
			}()
			defer func() {
				ownership.cancel()
				unblock()
				<-finished
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("metric flush not reached")
			}
			if err := m.Cancel(taskEntity.ID); err != nil {
				t.Fatal(err)
			}
			unblock()
			select {
			case <-finished:
			case <-time.After(3 * time.Second):
				t.Fatal("runner did not finish")
			}
			var run model.TaskRun
			if err := db.First(&run, runID).Error; err != nil {
				t.Fatal(err)
			}
			if run.Status != model.TaskRunStatusCanceled {
				t.Fatalf("status=%s, want canceled", run.Status)
			}
			var count int64
			if err := db.Model(&model.TaskRunEffect{}).Where("task_run_id = ?", runID).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("canceled run published %d effects", count)
			}
		})
	}
}

func TestPauseLegacyRetryWithoutEffectAndSettledRun(t *testing.T) {
	for _, status := range []TaskStatus{StatusRetrying, StatusSuccess} {
		t.Run(string(status), func(t *testing.T) {
			db := openManagerTestDB(t)
			m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, m)
			taskEntity := seedTaskForManagerTest(t, db)
			if err := db.Model(&taskEntity).Updates(map[string]interface{}{"enabled": true, "status": string(status)}).Error; err != nil {
				t.Fatal(err)
			}
			if err := m.Pause(taskEntity.ID, true); err != nil {
				t.Fatal(err)
			}
			if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			want := status
			if status == StatusRetrying {
				want = StatusCanceled
			}
			if taskEntity.Enabled || taskEntity.Status != string(want) {
				t.Fatalf("enabled=%v status=%s, want disabled %s", taskEntity.Enabled, taskEntity.Status, want)
			}
		})
	}
}

func TestPauseCancellationErrorPreservesCauseWithoutExposingDetails(t *testing.T) {
	cause := errors.New("private database diagnostic")
	err := &pauseCancellationError{category: ErrPauseCancellationUnavailable, cause: cause}
	if !errors.Is(err, cause) || !errors.Is(err, ErrPauseCancellationUnavailable) || err.Error() != ErrPauseCancellationUnavailable.Error() {
		t.Fatalf("unsafe or unwrapped pause error: %v", err)
	}
}

func TestMetricOperationsUseBoundedContexts(t *testing.T) {
	db := openManagerTestDB(t)
	taskEntity := seedTaskForManagerTest(t, db)
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	if err := db.Model(&model.TaskRun{}).Where("id = ?", runID).Update("status", model.TaskRunStatusRunning).Error; err != nil {
		t.Fatal(err)
	}
	writer := NewSampleWriter(db, 8, nil)
	var progressDeadline bool
	if err := db.Callback().Update().Before("gorm:update").Register("test:progress-context", func(tx *gorm.DB) {
		if tx.Statement.Table == "task_runs" {
			_, progressDeadline = tx.Statement.Context.Deadline()
		}
	}); err != nil {
		t.Fatal(err)
	}
	writer.WriteProgress(context.Background(), taskEntity.ID, runID, 50)
	if !progressDeadline {
		t.Fatal("progress update had no deadline")
	}
	var avgDeadline bool
	if err := db.Callback().Row().Before("gorm:row").Register("test:avg-context", func(tx *gorm.DB) {
		if tx.Statement.Table == "task_traffic_samples" {
			_, avgDeadline = tx.Statement.Context.Deadline()
		}
	}); err != nil {
		t.Fatal(err)
	}
	m := &Manager{db: db, sampleWriter: writer}
	_ = m.computeRunAverageThroughput(context.Background(), taskEntity.ID, time.Now().Add(-time.Minute), time.Now())
	if !avgDeadline {
		t.Fatal("average query had no deadline")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	writer.Write(taskEntity.ID, taskEntity.NodeID, time.Now(), taskexec.ProgressSample{ThroughputMbps: 1})
	if err := writer.FlushRun(ctx, taskEntity.ID, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled direct flush error=%v", err)
	}
}

func TestPauseAfterObservedRunSettlesPreservesOutcome(t *testing.T) {
	db := openManagerTestDB(t)
	m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&taskEntity).Updates(map[string]interface{}{"enabled": true, "status": string(StatusRunning)}).Error; err != nil {
		t.Fatal(err)
	}
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	if err := db.Model(&model.TaskRun{}).Where("id = ?", runID).Update("status", model.TaskRunStatusRunning).Error; err != nil {
		t.Fatal(err)
	}
	taskEntity.Status = string(StatusRunning)
	if active, err := m.hasCancelableActiveRun(taskEntity); err != nil || !active {
		t.Fatalf("active=%v err=%v", active, err)
	}
	status := StatusSuccess
	if err := m.terminalizeTaskRun(context.Background(), taskEntity.ID, runID, []string{model.TaskRunStatusRunning}, &status, nil, StatusSuccess, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.Pause(taskEntity.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatal(err)
	}
	if taskEntity.Enabled || taskEntity.Status != string(StatusSuccess) || run.Status != model.TaskRunStatusSuccess {
		t.Fatalf("settled outcome changed: task=%s enabled=%v run=%s", taskEntity.Status, taskEntity.Enabled, run.Status)
	}
}

func TestExecutionDeadlineDuringMetricFlushPreservesOutcome(t *testing.T) {
	for _, warning := range []bool{false, true} {
		name := "success"
		if warning {
			name = "warning"
		}
		t.Run(name, func(t *testing.T) {
			db := openConcurrentManagerTestDB(t)
			m := NewManager(db, stubExecutorFactory{executor: &sampleExecutor{samples: []taskexec.ProgressSample{{ThroughputMbps: 10}}}}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, m)
			if err := m.sampleWriter.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			writer := NewSampleWriter(db, 8, nil)
			writer.started.Store(true)
			m.sampleWriter = writer
			entered, release := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(writer.done)
				select {
				case req := <-writer.flushCh:
					close(entered)
					<-release
					req.reply <- nil
				case <-release:
				}
			}()
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			taskEntity := seedTaskForManagerTest(t, db)
			updates := map[string]interface{}{"executor_type": "command", "command": "true", "enabled": true}
			if warning {
				policy := model.Policy{Name: "deadline-warning", SourcePath: "/nonexistent/source", TargetPath: "/nonexistent/target", VerifyEnabled: true, VerifySampleRate: 100, Enabled: true}
				if err := model.CreatePolicyWithExplicitValues(db, &policy, model.PolicyCreateExplicitColumns()...); err != nil {
					t.Fatal(err)
				}
				updates["executor_type"] = "restic"
				updates["policy_id"] = policy.ID
				updates["rsync_source"] = "/nonexistent/source"
				updates["rsync_target"] = "/nonexistent/target"
			}
			if err := db.Model(&taskEntity).Updates(updates).Error; err != nil {
				t.Fatal(err)
			}
			runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
			launchCtx, ownership, ok := m.claimPendingRunOwnership(taskEntity.ID)
			if !ok {
				t.Fatal("claim ownership")
			}
			m.releasePendingRunAdmission(ownership)
			ctx, cancel := context.WithTimeout(launchCtx, 500*time.Millisecond)
			defer cancel()
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				m.runTaskWithContext(taskEntity.ID, runID, "manual", generateChainRunID(), ctx, ownership, ownership.cancel)
			}()
			defer func() { ownership.cancel(); unblock(); <-finished }()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("metric flush not reached")
			}
			<-ctx.Done()
			unblock()
			select {
			case <-finished:
			case <-time.After(3 * time.Second):
				t.Fatal("runner did not finish")
			}
			var run model.TaskRun
			if err := db.First(&run, runID).Error; err != nil {
				t.Fatal(err)
			}
			want := model.TaskRunStatusSuccess
			if warning {
				want = model.TaskRunStatusWarning
			}
			if run.Status != want {
				t.Fatalf("status=%s, want %s", run.Status, want)
			}
		})
	}
}

type completedRestoreExecutor struct{}

func (completedRestoreExecutor) Run(context.Context, model.Task, taskexec.LogFunc, taskexec.ProgressFunc) (int, error) {
	return 0, nil
}

func (completedRestoreExecutor) RunRestore(context.Context, model.Task, taskexec.LogFunc, taskexec.ProgressFunc) (int, error) {
	return 0, nil
}

func TestRestoreCancelAfterVerificationBeforeTerminalClaim(t *testing.T) {
	db := openConcurrentManagerTestDB(t)
	m := NewManager(db, stubExecutorFactory{executor: completedRestoreExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	if err := m.logDispatcher.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.logDispatcher = &LogDispatcher{db: db, batchSize: 1}
	m.ensureRemoteTargetReadyFunc = func(context.Context, model.Node, string) error { return nil }
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&taskEntity).Updates(map[string]interface{}{"executor_type": "command", "status": string(StatusSuccess)}).Error; err != nil {
		t.Fatal(err)
	}
	taskEntity.ExecutorType = "command"
	taskEntity.RsyncSource, taskEntity.RsyncTarget = "", ""
	runID := createTestTaskRun(t, db, taskEntity.ID, "restore")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	if err := db.Callback().Create().Before("gorm:begin_transaction").Register("test:restore-terminal-boundary", func(tx *gorm.DB) {
		var records []model.TaskLog
		switch value := tx.Statement.Dest.(type) {
		case *[]model.TaskLog:
			records = *value
		case []model.TaskLog:
			records = value
		}
		for _, record := range records {
			if record.Message == "恢复后完整性校验通过" {
				once.Do(func() { close(entered); <-release })
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	ctx, ownership, ok := m.claimPendingRunOwnership(taskEntity.ID)
	if !ok {
		t.Fatal("claim ownership")
	}
	m.releasePendingRunAdmission(ownership)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		m.runRestoreTaskWithContext(taskEntity.ID, runID, taskEntity, ctx, ownership, ownership.cancel)
	}()
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer func() { ownership.cancel(); unblock(); <-finished }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("restore terminal boundary not reached")
	}
	if err := m.Cancel(taskEntity.ID); err != nil {
		t.Fatal(err)
	}
	unblock()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("restore did not finish")
	}
	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != model.TaskRunStatusCanceled {
		t.Fatalf("status=%s, want canceled", run.Status)
	}
	if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if taskEntity.Status != string(StatusSuccess) {
		t.Fatalf("restore changed aggregate status to %s", taskEntity.Status)
	}
}

func TestPauseObservedPendingRunSettlesDuringPreflight(t *testing.T) {
	db := openConcurrentManagerTestDB(t)
	m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&taskEntity).Updates(map[string]interface{}{"enabled": true, "status": string(StatusPending)}).Error; err != nil {
		t.Fatal(err)
	}
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	var once sync.Once
	var settleErr error
	settled := make(chan struct{})
	if err := db.Callback().Query().After("gorm:query").Register("test:pause-settled-preflight", func(tx *gorm.DB) {
		if tx.Statement.Table == "task_runs" && strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "count(") {
			once.Do(func() {
				settleErr = db.Model(&model.TaskRun{}).Where("id = ? AND status = ?", runID, model.TaskRunStatusPending).Update("status", model.TaskRunStatusCanceled).Error
				close(settled)
			})
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Pause(taskEntity.ID, true); err != nil {
		t.Fatalf("Pause after run settled: %v", err)
	}
	select {
	case <-settled:
	default:
		t.Fatal("preflight settlement was not exercised")
	}
	if settleErr != nil {
		t.Fatal(settleErr)
	}
	var run model.TaskRun
	if err := db.First(&run, runID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if taskEntity.Enabled || taskEntity.Status != string(StatusPending) || run.Status != model.TaskRunStatusCanceled {
		t.Fatalf("task enabled=%v status=%s run=%s", taskEntity.Enabled, taskEntity.Status, run.Status)
	}
}

func TestPausePendingAggregateDoesNotIgnoreRetryEffect(t *testing.T) {
	db := openManagerTestDB(t)
	m := NewManager(db, stubExecutorFactory{executor: &successExecutor{}}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, m)
	taskEntity := seedTaskForManagerTest(t, db)
	if err := db.Model(&taskEntity).Updates(map[string]interface{}{"enabled": true, "status": string(StatusPending)}).Error; err != nil {
		t.Fatal(err)
	}
	runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
	if err := db.Model(&model.TaskRun{}).Where("id = ?", runID).Update("status", model.TaskRunStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	effect := model.TaskRunEffect{TaskRunID: runID, EffectKey: "retry", EffectType: model.TaskRunEffectTypeRetry, Status: model.TaskRunEffectStatusPending}
	if err := db.Create(&effect).Error; err != nil {
		t.Fatal(err)
	}
	if err := m.Pause(taskEntity.ID, true); !errors.Is(err, ErrPauseCancellationConflict) {
		t.Fatalf("Pause error=%v, want cancellation conflict", err)
	}
	if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if taskEntity.Enabled {
		t.Fatal("pause did not disable task")
	}
}

// A completed outcome must survive both an elapsed provider deadline and a
// transient Task lock without turning into a failure or publishing failure effects.
func TestCompletedTerminalPersistenceAfterDeadline(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testCompletedTerminalPersistenceAfterDeadline(t, openConcurrentManagerTestDB(t), false)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
		if dsn == "" {
			if strings.TrimSpace(os.Getenv(requirePostgresTaskTerminalTestEnv)) == "1" {
				t.Fatalf("TEST_POSTGRES_DSN is required when %s=1", requirePostgresTaskTerminalTestEnv)
			}
			t.Skip("TEST_POSTGRES_DSN is not configured")
		}
		testCompletedTerminalPersistenceAfterDeadline(t, openTaskTerminalPostgresDB(t, dsn), true)
	})
}

func testCompletedTerminalPersistenceAfterDeadline(t *testing.T, db *gorm.DB, postgres bool) {
	t.Helper()
	workerStuck := false
	for _, restore := range []bool{false, true} {
		for _, outcome := range []TaskStatus{StatusSuccess, StatusWarning} {
			name := "ordinary/" + string(outcome)
			if restore {
				name = "restore/" + string(outcome)
			}
			t.Run(name, func(t *testing.T) {
				node := model.Node{Name: "terminal-deadline-" + strings.ReplaceAll(name, "/", "-"), Host: "127.0.0.1", Port: 22, Username: "root", AuthType: "key", BackupDir: t.TempDir()}
				if err := db.Create(&node).Error; err != nil {
					t.Fatal(err)
				}
				initialStatus := StatusRunning
				trigger := "manual"
				if restore {
					initialStatus = StatusSuccess
					trigger = "restore"
				}
				taskEntity := model.Task{Name: "terminal-deadline", NodeID: node.ID, ExecutorType: "command", Command: "true", Status: string(initialStatus), LastError: "prior outcome"}
				if err := db.Create(&taskEntity).Error; err != nil {
					t.Fatal(err)
				}
				lease := time.Now().Add(time.Hour)
				run := model.TaskRun{TaskID: taskEntity.ID, NodeIDSnapshot: node.ID, TriggerType: trigger, Status: model.TaskRunStatusRunning, ExecutionOwnerID: "terminal-deadline-owner", ExecutionLeaseUntil: &lease}
				if err := db.Create(&run).Error; err != nil {
					t.Fatal(err)
				}
				manager := &Manager{db: db, stateMachine: NewStateMachine(), executionOwnerID: run.ExecutionOwnerID, executionLeaseDuration: time.Minute}
				ownership := &pendingRunOwnership{}

				var lockTx *gorm.DB
				if postgres {
					lockTx = db.Begin()
					if lockTx.Error != nil {
						t.Fatal(lockTx.Error)
					}
					defer lockTx.Rollback()
					var locked model.Task
					if err := lockTx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, taskEntity.ID).Error; err != nil {
						t.Fatal(err)
					}
				}

				type contextObservation struct {
					deadline bool
					err      error
				}
				observed := make(chan contextObservation, 1)
				release := make(chan struct{})
				var releaseOnce, observeOnce sync.Once
				unblock := func() { releaseOnce.Do(func() { close(release) }) }
				callback := "test:completed-terminal-context"
				if err := db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
					if tx.Statement.Schema == nil || tx.Statement.Schema.Table != "tasks" {
						return
					}
					if _, ok := tx.Statement.Clauses["FOR"]; !ok {
						return
					}
					observeOnce.Do(func() {
						_, hasDeadline := tx.Statement.Context.Deadline()
						observed <- contextObservation{deadline: hasDeadline, err: tx.Statement.Context.Err()}
						if !postgres {
							<-release
						}
					})
				}); err != nil {
					t.Fatal(err)
				}

				providerCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer cancel()
				terminalCtx := terminalContextAfterWork(providerCtx, providerCtx)
				type terminalResult struct {
					settled bool
					err     error
				}
				done := make(chan terminalResult, 1)
				consumed := false
				go func() {
					var settled bool
					var err error
					if restore {
						settled, err = manager.terminalizeSuccessfulRestoreTaskRun(terminalCtx, ownership, taskEntity.ID, run.ID, outcome, map[string]interface{}{"progress": 100})
					} else {
						settled, err = manager.terminalizeSuccessfulTaskRun(terminalCtx, ownership, taskEntity, taskEntity.ID, run.ID, &outcome, map[string]interface{}{"last_error": "completed"}, outcome, map[string]interface{}{"progress": 100, "last_error": "completed"})
					}
					done <- terminalResult{settled: settled, err: err}
				}()
				defer func() {
					unblock()
					if lockTx != nil {
						lockTx.Rollback()
					}
					if !consumed {
						select {
						case <-done:
						case <-time.After(3 * time.Second):
							t.Error("terminal writer did not stop during cleanup")
							workerStuck = true
							return
						}
					}
					if err := db.Callback().Query().Remove(callback); err != nil {
						t.Errorf("remove terminal context callback: %v", err)
					}
				}()

				select {
				case got := <-observed:
					if got.deadline || got.err != nil {
						t.Fatalf("terminal transaction context deadline=%v err=%v", got.deadline, got.err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("terminal transaction did not reach Task lock")
				}
				<-providerCtx.Done()
				select {
				case result := <-done:
					consumed = true
					t.Fatalf("terminal write finished before releasing lock: %+v", result)
				default:
				}
				unblock()
				if lockTx != nil {
					if err := lockTx.Commit().Error; err != nil {
						t.Fatal(err)
					}
				}
				select {
				case result := <-done:
					consumed = true
					if result.err != nil || !result.settled {
						t.Fatalf("terminal result=%+v", result)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("terminal write remained blocked after lock release")
				}
				var settledRun model.TaskRun
				if err := db.First(&settledRun, run.ID).Error; err != nil {
					t.Fatal(err)
				}
				if settledRun.Status != string(outcome) || settledRun.Progress != 100 || settledRun.ExecutionOwnerID != "" || settledRun.ExecutionLeaseUntil != nil {
					t.Fatalf("unexpected terminal run: %+v", settledRun)
				}
				if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
					t.Fatal(err)
				}
				wantTaskStatus, wantLastError := outcome, "completed"
				if restore {
					wantTaskStatus, wantLastError = initialStatus, "prior outcome"
				}
				if taskEntity.Status != string(wantTaskStatus) || taskEntity.LastError != wantLastError {
					t.Fatalf("aggregate status=%q last_error=%q, want %q %q", taskEntity.Status, taskEntity.LastError, wantTaskStatus, wantLastError)
				}
				var effects []model.TaskRunEffect
				if err := db.Where("task_run_id = ?", run.ID).Find(&effects).Error; err != nil {
					t.Fatal(err)
				}
				if restore {
					if len(effects) != 0 {
						t.Fatalf("restore published ordinary effects: %+v", effects)
					}
				} else {
					wantAction := "resolve"
					if outcome == StatusWarning {
						wantAction = "verification_failure"
					}
					if len(effects) != 1 || effects[0].EffectType != model.TaskRunEffectTypeAlert || !strings.Contains(effects[0].Payload, `"action":"`+wantAction+`"`) {
						t.Fatalf("unexpected completed outcome effects: %+v", effects)
					}
				}
			})
			if workerStuck {
				return
			}
		}
	}
}
