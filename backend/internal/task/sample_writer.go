package task

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"
	"xirang/backend/internal/task/executor"

	"gorm.io/gorm"
)

const (
	defaultProgressThrottleWindow = 3 * time.Second
	maxUnownedSampleFailures      = 64
)

type sampleRunKey struct {
	taskID           uint
	runStartedAtUnix int64
}

type activeSampleRunState struct {
	firstErr    error
	failedCount int
}

type sampleFlushRequest struct {
	ctx   context.Context
	reply chan error
}

// SampleWriter batches and persists task traffic samples and progress updates
// asynchronously. It owns the sample queue, worker goroutine, throttle state,
// and expired-sample cleanup logic.
type SampleWriter struct {
	db                       *gorm.DB
	settingsSvc              *settings.Service
	queue                    chan queuedTaskSample
	flushCh                  chan sampleFlushRequest
	batchSize                int
	flushInterval            time.Duration
	lifecycleMu              sync.Mutex
	cancel                   context.CancelFunc
	done                     chan struct{}
	started                  atomic.Bool
	drainMu                  sync.Mutex
	persistErrMu             sync.Mutex
	activeRuns               map[sampleRunKey]*activeSampleRunState
	unownedFailures          map[sampleRunKey]error
	unownedOrder             []sampleRunKey
	lastPersistErr           error
	lastSampleBucketByTask   sync.Map
	lastProgressBucketByTask sync.Map
	sampleRetentionDays      int
	lastSampleCleanupAt      time.Time
	sampleCleanupMu          sync.Mutex
}

// NewSampleWriter creates a SampleWriter. A non-nil settings service supplies
// the live traffic retention value; sampleRetentionDays remains the startup
// fallback for callers without settings.
func NewSampleWriter(db *gorm.DB, sampleRetentionDays int, settingsSvc *settings.Service) *SampleWriter {
	return &SampleWriter{
		db:                  db,
		settingsSvc:         settingsSvc,
		queue:               make(chan queuedTaskSample, defaultSampleQueueCapacity),
		flushCh:             make(chan sampleFlushRequest),
		batchSize:           defaultSampleBatchSize,
		flushInterval:       defaultSampleFlushInterval,
		done:                make(chan struct{}),
		sampleRetentionDays: sampleRetentionDays,
	}
}

func resolveRetentionDays(svc *settings.Service, key string, fallback int) (int, error) {
	if svc == nil {
		if fallback <= 0 {
			return 0, nil
		}
		return fallback, nil
	}
	raw, err := svc.ResolveEffective(key)
	return parseRetentionDays(key, raw, err)
}

func resolveRetentionDaysWithContext(ctx context.Context, svc *settings.Service, key string, fallback int) (int, error) {
	if svc == nil {
		if fallback <= 0 {
			return 0, nil
		}
		return fallback, nil
	}

	raw, err := svc.ResolveEffectiveContext(ctx, key)
	return parseRetentionDays(key, raw, err)
}

func parseRetentionDays(key, raw string, err error) (int, error) {
	if err != nil {
		return 0, err
	}
	days, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("retention value is not an integer")
	}
	if days == 0 {
		return 0, nil
	}

	var minDays, maxDays int
	switch key {
	case "retention.task_run_days":
		minDays, maxDays = 1, 3650
	case "retention.task_traffic_days":
		minDays, maxDays = 1, 365
	default:
		return 0, fmt.Errorf("retention setting is unsupported")
	}
	if days < minDays || days > maxDays {
		return 0, fmt.Errorf("retention value is outside the registered range")
	}
	return days, nil
}

// Start begins the sample worker goroutine.
func (sw *SampleWriter) Start(parentCtx context.Context) {
	if sw == nil {
		return
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	sw.lifecycleMu.Lock()
	if sw.started.Load() {
		sw.lifecycleMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parentCtx)
	sw.cancel = cancel
	sw.started.Store(true)
	sw.lifecycleMu.Unlock()
	go sw.run(ctx)
}

// BeginRun registers an active run's failure ledger and resets per-task sample
// throttling so back-to-back runs are never suppressed by prior run state.
func (sw *SampleWriter) BeginRun(taskID uint, runStartedAt time.Time) {
	if sw == nil || taskID == 0 || runStartedAt.IsZero() {
		return
	}
	key := sampleRunKey{taskID: taskID, runStartedAtUnix: runStartedAt.UTC().UnixNano()}
	sw.persistErrMu.Lock()
	if sw.activeRuns == nil {
		sw.activeRuns = make(map[sampleRunKey]*activeSampleRunState)
	}
	sw.activeRuns[key] = &activeSampleRunState{}
	sw.persistErrMu.Unlock()
	sw.lastSampleBucketByTask.Delete(taskID)
	sw.lastProgressBucketByTask.Delete(taskID)
}

// RetireRun removes a completed run's active failure ledger entry.
func (sw *SampleWriter) RetireRun(taskID uint, runStartedAt time.Time) {
	if sw == nil || taskID == 0 || runStartedAt.IsZero() {
		return
	}
	key := sampleRunKey{taskID: taskID, runStartedAtUnix: runStartedAt.UTC().UnixNano()}
	sw.persistErrMu.Lock()
	delete(sw.activeRuns, key)
	delete(sw.unownedFailures, key)
	sw.persistErrMu.Unlock()
}

// Write enqueues a traffic sample for asynchronous persistence.
func (sw *SampleWriter) Write(taskID uint, nodeID uint, runStartedAt time.Time, sample executor.ProgressSample) {
	if sw == nil || sample.ThroughputMbps <= 0 {
		return
	}
	sampledAt := sample.ObservedAt.UTC()
	if sampledAt.IsZero() {
		sampledAt = time.Now().UTC()
	}
	bucket := sampledAt.Truncate(defaultSampleThrottleWindow)
	if lastRaw, ok := sw.lastSampleBucketByTask.Load(taskID); ok {
		if lastBucket, castOK := lastRaw.(time.Time); castOK && !bucket.After(lastBucket) {
			return
		}
	}
	sw.lastSampleBucketByTask.Store(taskID, bucket)

	entry := queuedTaskSample{
		taskID:         taskID,
		nodeID:         nodeID,
		runStartedAt:   runStartedAt,
		sampledAt:      sampledAt,
		throughputMbps: sample.ThroughputMbps,
	}

	if sw.queue == nil {
		if err := sw.persistBatch([]queuedTaskSample{entry}); err != nil {
			logger.Module("task").Warn().Uint("task_id", taskID).Err(err).Msg("直接写入任务吞吐采样失败")
		}
		return
	}

	select {
	case sw.queue <- entry:
	default:
		logger.Module("task").Warn().Uint("task_id", taskID).Msg("task traffic sample queue full, dropping sample")
	}
}

// WriteProgress throttles and persists a task progress update.
func (sw *SampleWriter) WriteProgress(ctx context.Context, taskID uint, runID uint, percent int) {
	if percent <= 0 || percent > 100 {
		return
	}
	now := time.Now().UTC()
	bucket := now.Truncate(defaultProgressThrottleWindow)
	if lastRaw, ok := sw.lastProgressBucketByTask.Load(taskID); ok {
		if lastBucket, castOK := lastRaw.(time.Time); castOK && !bucket.After(lastBucket) {
			return
		}
	}
	sw.lastProgressBucketByTask.Store(taskID, bucket)
	progressCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	sw.db.WithContext(progressCtx).Model(&model.TaskRun{}).Where("id = ? AND status = ?", runID, model.TaskRunStatusRunning).Update("progress", percent)
}

// ResetThrottle clears throttling state for a task (call when a new run starts).
func (sw *SampleWriter) ResetThrottle(taskID uint) {
	sw.lastSampleBucketByTask.Delete(taskID)
	sw.lastProgressBucketByTask.Delete(taskID)
}

func (sw *SampleWriter) recordPersistFailure(taskID uint, runStartedAt time.Time, err error) {
	if sw == nil || err == nil {
		return
	}
	key := sampleRunKey{taskID: taskID, runStartedAtUnix: runStartedAt.UTC().UnixNano()}
	sw.persistErrMu.Lock()
	defer sw.persistErrMu.Unlock()
	if state, ok := sw.activeRuns[key]; ok {
		if state.firstErr == nil {
			state.firstErr = err
		}
		state.failedCount++
	} else {
		if sw.unownedFailures == nil {
			sw.unownedFailures = make(map[sampleRunKey]error)
		}
		if _, exists := sw.unownedFailures[key]; !exists {
			for len(sw.unownedFailures) >= maxUnownedSampleFailures && len(sw.unownedOrder) > 0 {
				oldest := sw.unownedOrder[0]
				sw.unownedOrder = sw.unownedOrder[1:]
				delete(sw.unownedFailures, oldest)
			}
			sw.unownedOrder = append(sw.unownedOrder, key)
			sw.unownedFailures[key] = err
			if len(sw.unownedOrder) > maxUnownedSampleFailures*2 {
				compacted := make([]sampleRunKey, 0, len(sw.unownedFailures))
				for _, k := range sw.unownedOrder {
					if _, live := sw.unownedFailures[k]; live {
						compacted = append(compacted, k)
					}
				}
				sw.unownedOrder = compacted
			}
		}
	}
	sw.lastPersistErr = err
}

func (sw *SampleWriter) takeRunFailure(taskID uint, runStartedAt time.Time) error {
	if sw == nil {
		return nil
	}
	key := sampleRunKey{taskID: taskID, runStartedAtUnix: runStartedAt.UTC().UnixNano()}
	sw.persistErrMu.Lock()
	defer sw.persistErrMu.Unlock()
	if state, ok := sw.activeRuns[key]; ok {
		err := state.firstErr
		state.firstErr = nil
		state.failedCount = 0
		return err
	}
	err := sw.unownedFailures[key]
	delete(sw.unownedFailures, key)
	return err
}

func (sw *SampleWriter) takeLastPersistErr() error {
	if sw == nil {
		return nil
	}
	sw.persistErrMu.Lock()
	defer sw.persistErrMu.Unlock()
	err := sw.lastPersistErr
	sw.lastPersistErr = nil
	return err
}

func (sw *SampleWriter) clearFailureState() {
	if sw == nil {
		return
	}
	sw.persistErrMu.Lock()
	clear(sw.activeRuns)
	clear(sw.unownedFailures)
	sw.unownedOrder = nil
	sw.lastPersistErr = nil
	sw.persistErrMu.Unlock()
}

func (sw *SampleWriter) flushQueue(ctx context.Context) (persistErr error, waitErr error) {
	if sw == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !sw.started.Load() || sw.flushCh == nil {
		return sw.drainQueueDirect(ctx), nil
	}
	errCh := make(chan error, 1)
	select {
	case sw.flushCh <- sampleFlushRequest{ctx: ctx, reply: errCh}:
		select {
		case err := <-errCh:
			return err, nil
		case <-sw.done:
			return sw.drainQueueDirect(ctx), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	case <-sw.done:
		return sw.drainQueueDirect(ctx), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Flush synchronously drains and persists any queued samples before returning.
// It reports the latest persistence failure without clearing active-run ledgers.
func (sw *SampleWriter) Flush(ctx context.Context) error {
	if sw == nil {
		return nil
	}
	persistErr, waitErr := sw.flushQueue(ctx)
	if waitErr != nil {
		return waitErr
	}
	if prev := sw.takeLastPersistErr(); prev != nil {
		return prev
	}
	return persistErr
}

// FlushRun synchronously drains queued samples and reports any persistence error
// observed for the specified task run, including prior background flushes.
func (sw *SampleWriter) FlushRun(ctx context.Context, taskID uint, runStartedAt time.Time) error {
	if sw == nil {
		return nil
	}
	persistErr, waitErr := sw.flushQueue(ctx)
	if waitErr != nil {
		return waitErr
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(persistErr, context.DeadlineExceeded) || errors.Is(persistErr, context.Canceled) {
		return persistErr
	}
	return sw.takeRunFailure(taskID, runStartedAt)
}

func (sw *SampleWriter) drainQueueDirect(ctx context.Context) error {
	if sw == nil || sw.queue == nil {
		return nil
	}
	for !sw.drainMu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	defer sw.drainMu.Unlock()
	batchSize := sw.batchSize
	if batchSize <= 0 {
		batchSize = defaultSampleBatchSize
	}
	batch := make([]queuedTaskSample, 0, batchSize)
	var errs []error
	for {
		if err := ctx.Err(); err != nil {
			for _, item := range batch {
				sw.recordPersistFailure(item.taskID, item.runStartedAt, err)
			}
			return errors.Join(append(errs, err)...)
		}
		select {
		case item := <-sw.queue:
			batch = append(batch, item)
			if len(batch) >= batchSize {
				if err := sw.persistBatchWithContext(ctx, batch); err != nil {
					errs = append(errs, err)
				}
				batch = batch[:0]
			}
		default:
			if len(batch) > 0 {
				if err := sw.persistBatchWithContext(ctx, batch); err != nil {
					errs = append(errs, err)
				}
			}
			return errors.Join(errs...)
		}
	}
}

// Stop cancels the sample worker and waits for it to drain.
func (sw *SampleWriter) Stop(ctx context.Context) error {
	if sw == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sw.lifecycleMu.Lock()
	cancel := sw.cancel
	done := sw.done
	started := sw.started.Load()
	sw.lifecycleMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if started && done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	sw.clearFailureState()
	return nil
}

func (sw *SampleWriter) run(ctx context.Context) {
	defer close(sw.done)

	ticker := time.NewTicker(sw.flushInterval)
	defer ticker.Stop()

	batch := make([]queuedTaskSample, 0, sw.batchSize)
	flush := func(flushCtx context.Context) error {
		if len(batch) == 0 {
			return nil
		}
		err := sw.persistBatchWithContext(flushCtx, batch)
		batch = batch[:0]
		return err
	}
	drain := func(flushCtx context.Context) error {
		var errs []error
		for {
			if err := flushCtx.Err(); err != nil {
				for _, item := range batch {
					sw.recordPersistFailure(item.taskID, item.runStartedAt, err)
				}
				batch = batch[:0]
				return errors.Join(append(errs, err)...)
			}
			select {
			case item := <-sw.queue:
				batch = append(batch, item)
				if len(batch) >= sw.batchSize {
					if err := flush(flushCtx); err != nil {
						errs = append(errs, err)
					}
				}
			default:
				if err := flush(flushCtx); err != nil {
					errs = append(errs, err)
				}
				return errors.Join(errs...)
			}
		}
	}

	for {
		select {
		case <-ctx.Done():
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = drain(drainCtx)
			cancel()
			return
		case req := <-sw.flushCh:
			flushCtx, cancel := context.WithTimeout(req.ctx, 5*time.Second)
			err := drain(flushCtx)
			cancel()
			req.reply <- err
		case item := <-sw.queue:
			batch = append(batch, item)
			if len(batch) >= sw.batchSize {
				flushCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				_ = flush(flushCtx)
				cancel()
			}
		case <-ticker.C:
			cleanupCtx, cleanupCancel := context.WithTimeout(ctx, 5*time.Second)
			sw.cleanupExpiredWithContext(cleanupCtx)
			cleanupCancel()
			flushCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = flush(flushCtx)
			cancel()
		}
	}
}

func (sw *SampleWriter) persistBatch(batch []queuedTaskSample) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return sw.persistBatchWithContext(ctx, batch)
}

func (sw *SampleWriter) persistBatchWithContext(ctx context.Context, batch []queuedTaskSample) error {
	if len(batch) == 0 || sw.db == nil {
		return nil
	}
	// Cleanup is best effort and is driven by the worker; it must not extend
	// a caller's synchronous flush budget.

	records := make([]model.TaskTrafficSample, 0, len(batch))
	for _, item := range batch {
		records = append(records, model.TaskTrafficSample{
			TaskID:         item.taskID,
			NodeID:         item.nodeID,
			RunStartedAt:   item.runStartedAt,
			SampledAt:      item.sampledAt,
			ThroughputMbps: item.throughputMbps,
		})
	}

	if err := sw.db.WithContext(ctx).CreateInBatches(&records, sw.batchSize).Error; err != nil {
		logger.Module("task").Warn().Err(err).Msg("批量写入吞吐采样失败，回退单条写入")
		var errs []error
		for i := range records {
			if ctx.Err() != nil {
				for j := i; j < len(records); j++ {
					sw.recordPersistFailure(records[j].TaskID, records[j].RunStartedAt, ctx.Err())
				}
				errs = append(errs, ctx.Err())
				break
			}
			if oneErr := sw.db.WithContext(ctx).Create(&records[i]).Error; oneErr != nil {
				logger.Module("task").Error().Uint("task_id", records[i].TaskID).Int("batch_index", i).Err(oneErr).Msg("写入吞吐采样失败")
				sw.recordPersistFailure(records[i].TaskID, records[i].RunStartedAt, oneErr)
				errs = append(errs, oneErr)
			}
		}
		return errors.Join(errs...)
	}
	return nil
}

func (sw *SampleWriter) cleanupExpired() {
	sw.cleanupExpiredWithContext(context.Background())
}

func (sw *SampleWriter) cleanupExpiredWithContext(ctx context.Context) {
	if sw == nil || sw.db == nil {
		return
	}

	sw.sampleCleanupMu.Lock()
	defer sw.sampleCleanupMu.Unlock()

	now := time.Now().UTC()
	if !sw.lastSampleCleanupAt.IsZero() && now.Sub(sw.lastSampleCleanupAt) < defaultSampleCleanupInterval {
		return
	}

	retentionDays, err := resolveRetentionDaysWithContext(ctx, sw.settingsSvc, "retention.task_traffic_days", sw.sampleRetentionDays)
	if err != nil {
		logger.Module("task").Warn().Str("setting", "retention.task_traffic_days").Msg("吞吐采样保留设置不可用，本轮跳过清理")
		return
	}
	if retentionDays <= 0 {
		return
	}

	cutoff := now.AddDate(0, 0, -retentionDays)
	for {
		var ids []uint
		if err := sw.db.WithContext(ctx).Model(&model.TaskTrafficSample{}).Where("sampled_at < ?", cutoff).Order("id asc").Limit(defaultSampleCleanupBatchSize).Pluck("id", &ids).Error; err != nil {
			logger.Module("task").Warn().Err(err).Msg("查询过期吞吐采样失败")
			return
		}
		if len(ids) == 0 {
			break
		}
		if err := sw.db.WithContext(ctx).Where("id IN ?", ids).Delete(&model.TaskTrafficSample{}).Error; err != nil {
			logger.Module("task").Warn().Err(err).Msg("清理过期吞吐采样失败")
			return
		}
		if len(ids) < defaultSampleCleanupBatchSize {
			break
		}
	}
	sw.lastSampleCleanupAt = now
}
