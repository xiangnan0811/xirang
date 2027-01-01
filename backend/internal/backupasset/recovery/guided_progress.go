package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"sync"
	"syscall"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"

	"github.com/pkg/sftp"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GuidedProgressEvent records an observed stage transition.
type GuidedProgressEvent struct {
	Stage string    `json:"stage"`
	At    time.Time `json:"at"`
}

// GuidedProgress is observational only; durable job and delivery outcomes remain authoritative.
type GuidedProgress struct {
	TransferConfirmedBytes *int64                `json:"transfer_confirmed_bytes,omitempty"`
	AttemptID              string                `json:"attempt_id,omitempty"`
	Stage                  string                `json:"stage"`
	StartedAt              time.Time             `json:"started_at"`
	DeadlineAt             time.Time             `json:"deadline_at"`
	UpdatedAt              time.Time             `json:"updated_at"`
	ItemIndex              *int                  `json:"item_index,omitempty"`
	ItemBytes              *int64                `json:"item_bytes,omitempty"`
	TransferredBytes       *int64                `json:"transferred_bytes,omitempty"`
	BytesPerSecond         *int64                `json:"bytes_per_second,omitempty"`
	SSHConnectMS           *int64                `json:"ssh_connect_ms,omitempty"`
	NetworkIssue           string                `json:"network_issue,omitempty"`
	HeartbeatAt            *time.Time            `json:"heartbeat_at,omitempty"`
	VerifiedBytes          *int64                `json:"verified_bytes,omitempty"`
	Operation              string                `json:"operation,omitempty"`
	Checks                 *int                  `json:"checks,omitempty"`
	Events                 []GuidedProgressEvent `json:"events,omitempty"`
}

type guidedProgressContextKey struct{}
type guidedProgressRegistryKey struct{}
type guidedSettlementAttemptKey struct{}

const guidedProgressEventLimit = 128

var guidedProgressStages = [...]string{"preparing", "uploading", "verifying", "publishing", "starting", "checking"}

type guidedStageSummary struct {
	startedAt time.Time
	endedAt   time.Time
	duration  time.Duration
	bytes     int64
	entries   int
}

type guidedProgressTracker struct {
	mu           sync.Mutex
	value        GuidedProgress
	jobID        string
	stageStarted time.Time
	stageStats   [len(guidedProgressStages)]guidedStageSummary
	eventStart   int
	uploadStart  time.Time
	attemptID    string
}

func guidedStageIndex(stage string) int {
	for index, name := range guidedProgressStages {
		if name == stage {
			return index
		}
	}
	return -1
}

func guidedStageBytes(summary *guidedStageSummary, n int64) {
	if n > math.MaxInt64-summary.bytes {
		summary.bytes = math.MaxInt64
	} else {
		summary.bytes += n
	}
}

// GuidedProgressRegistry is owned by one runtime graph and retains only active attempts.
type GuidedProgressRegistry struct {
	mu     sync.Mutex
	active map[string]*guidedProgressTracker
}

func NewGuidedProgressRegistry() *GuidedProgressRegistry {
	return &GuidedProgressRegistry{active: make(map[string]*guidedProgressTracker)}
}

func WithGuidedProgressRegistry(ctx context.Context, registry *GuidedProgressRegistry) context.Context {
	return context.WithValue(ctx, guidedProgressRegistryKey{}, registry)
}

func (registry *GuidedProgressRegistry) Snapshot(jobID string) *GuidedProgress {
	progress, _ := registry.SnapshotWithAttempt(jobID)
	return progress
}

// SnapshotWithAttempt identifies the observation's attempt for owner-side fencing.
func (registry *GuidedProgressRegistry) SnapshotWithAttempt(jobID string) (*GuidedProgress, string) {
	if registry == nil {
		return nil, ""
	}
	registry.mu.Lock()
	tracker := registry.active[jobID]
	registry.mu.Unlock()
	if tracker == nil {
		return nil, ""
	}
	return tracker.snapshot(), tracker.attemptID
}

func (tracker *guidedProgressTracker) snapshot() *GuidedProgress {
	if tracker == nil {
		return nil
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	value := tracker.value
	value.Events = make([]GuidedProgressEvent, len(tracker.value.Events))
	if len(value.Events) != 0 {
		n := copy(value.Events, tracker.value.Events[tracker.eventStart:])
		copy(value.Events[n:], tracker.value.Events[:tracker.eventStart])
	}
	if value.HeartbeatAt != nil {
		t := *value.HeartbeatAt
		value.HeartbeatAt = &t
	}
	if value.VerifiedBytes != nil {
		n := *value.VerifiedBytes
		value.VerifiedBytes = &n
	}
	if value.Checks != nil {
		n := *value.Checks
		value.Checks = &n
	}
	if value.ItemIndex != nil {
		n := *value.ItemIndex
		value.ItemIndex = &n
	}
	if value.TransferConfirmedBytes != nil {
		n := *value.TransferConfirmedBytes
		value.TransferConfirmedBytes = &n
	}
	if value.ItemBytes != nil {
		n := *value.ItemBytes
		value.ItemBytes = &n
	}
	if value.TransferredBytes != nil {
		n := *value.TransferredBytes
		value.TransferredBytes = &n
	}
	if value.SSHConnectMS != nil {
		n := *value.SSHConnectMS
		value.SSHConnectMS = &n
	}
	if value.Stage == "uploading" && value.TransferredBytes != nil && !tracker.uploadStart.IsZero() {
		value.BytesPerSecond = guidedUploadRate(*value.TransferredBytes, time.Since(tracker.uploadStart))
	} else if value.BytesPerSecond != nil {
		n := *value.BytesPerSecond
		value.BytesPerSecond = &n
	}
	return &value
}

func beginGuidedProgress(ctx context.Context, claim RecoveryWorkerClaim, admittedAt time.Time) (context.Context, func()) {
	registry, _ := ctx.Value(guidedProgressRegistryKey{}).(*GuidedProgressRegistry)
	if registry == nil {
		return ctx, func() {}
	}
	now := time.Now()
	tracker := &guidedProgressTracker{jobID: claim.JobID, attemptID: claim.AttemptID, stageStarted: now, value: GuidedProgress{Stage: "preparing", StartedAt: admittedAt.UTC(), UpdatedAt: now.UTC(), DeadlineAt: claim.AbsoluteDeadline.UTC(), Events: []GuidedProgressEvent{{Stage: "preparing", At: now.UTC()}}}}
	if backupasset.ValidateOpaqueID(claim.AttemptID) == nil {
		tracker.value.AttemptID = claim.AttemptID
	}
	tracker.stageStats[0] = guidedStageSummary{startedAt: now, entries: 1}
	logger.Module("backupasset.recovery").Info().Str("job_id", claim.JobID).Str("stage", "preparing").Time("started_at", now.UTC()).Msg("恢复阶段开始")
	registry.mu.Lock()
	registry.active[claim.JobID] = tracker
	registry.mu.Unlock()
	return context.WithValue(ctx, guidedProgressContextKey{}, tracker), func() {
		tracker.finishStages()
		registry.mu.Lock()
		if registry.active[claim.JobID] == tracker {
			delete(registry.active, claim.JobID)
		}
		registry.mu.Unlock()
	}
}

func (tracker *guidedProgressTracker) finishStages() {
	now := time.Now()
	tracker.mu.Lock()
	if index := guidedStageIndex(tracker.value.Stage); index >= 0 {
		summary := &tracker.stageStats[index]
		if !tracker.stageStarted.IsZero() {
			summary.duration += now.Sub(tracker.stageStarted)
			summary.endedAt = now
			tracker.stageStarted = time.Time{}
		}
	}
	stats := tracker.stageStats
	tracker.mu.Unlock()
	for index, summary := range stats {
		if summary.entries == 0 {
			continue
		}
		logger.Module("backupasset.recovery").Info().Str("job_id", tracker.jobID).
			Str("stage", guidedProgressStages[index]).Time("started_at", summary.startedAt.UTC()).
			Time("finished_at", summary.endedAt.UTC()).Int64("duration_ms", summary.duration.Milliseconds()).
			Int64("observed_bytes", summary.bytes).Int("entries", summary.entries).Msg("恢复阶段结束")
	}
}

func guidedTracker(ctx context.Context) *guidedProgressTracker {
	tracker, _ := ctx.Value(guidedProgressContextKey{}).(*guidedProgressTracker)
	return tracker
}

func guidedUploadRate(bytes int64, elapsed time.Duration) *int64 {
	if elapsed <= 0 {
		return nil
	}
	perSecond := float64(bytes) / elapsed.Seconds()
	var rate int64
	if perSecond >= float64(math.MaxInt64) {
		rate = math.MaxInt64
	} else {
		rate = int64(perSecond)
	}
	return &rate
}

func guidedStage(ctx context.Context, stage string) {
	tracker := guidedTracker(ctx)
	if tracker == nil || !validGuidedProgressStage(stage) {
		return
	}
	tracker.mu.Lock()
	tracker.setStageLocked(stage)
	tracker.mu.Unlock()
}

// Publish the stage and its item counters together so a snapshot cannot pair a
// new item with the previous item's upload or verification phase.
func (tracker *guidedProgressTracker) setStageLocked(stage string) {
	now := time.Now()
	if tracker.value.Stage == "uploading" && stage != "uploading" && tracker.value.TransferredBytes != nil && !tracker.uploadStart.IsZero() {
		tracker.value.BytesPerSecond = guidedUploadRate(*tracker.value.TransferredBytes, now.Sub(tracker.uploadStart))
	}
	if tracker.value.Stage != stage {
		tracker.value.Operation = ""
		if index := guidedStageIndex(tracker.value.Stage); index >= 0 && !tracker.stageStarted.IsZero() {
			summary := &tracker.stageStats[index]
			summary.duration += now.Sub(tracker.stageStarted)
			summary.endedAt = now
		}
		index := guidedStageIndex(stage)
		summary := &tracker.stageStats[index]
		if summary.entries == 0 {
			summary.startedAt = now
			logger.Module("backupasset.recovery").Info().Str("job_id", tracker.jobID).Str("stage", stage).Time("started_at", now.UTC()).Msg("恢复阶段开始")
		}
		summary.entries++
		tracker.stageStarted = now
		event := GuidedProgressEvent{Stage: stage, At: now.UTC()}
		if len(tracker.value.Events) < guidedProgressEventLimit {
			tracker.value.Events = append(tracker.value.Events, event)
		} else {
			tracker.value.Events[tracker.eventStart] = event
			tracker.eventStart = (tracker.eventStart + 1) % guidedProgressEventLimit
		}
	}
	tracker.value.Stage, tracker.value.UpdatedAt = stage, now.UTC()
}

func guidedItem(ctx context.Context, index int, size int64) {
	if index < 1 || size < 0 {
		return
	}
	guidedTransferItem(ctx, index, size, nil)
}

// The confirmed base and current file must come from one snapshot. An index
// of zero clears the in-flight counters when the file receipt is committed.
func guidedTransferItem(ctx context.Context, index int, size int64, confirmed *int64) {
	tracker := guidedTracker(ctx)
	if tracker == nil {
		return
	}
	tracker.mu.Lock()
	tracker.setStageLocked("preparing")
	tracker.value.Operation = ""
	tracker.value.TransferConfirmedBytes = confirmed
	if index == 0 {
		tracker.value.ItemIndex, tracker.value.ItemBytes = nil, nil
	} else {
		tracker.value.ItemIndex, tracker.value.ItemBytes = &index, &size
	}
	tracker.value.TransferredBytes, tracker.value.BytesPerSecond, tracker.value.VerifiedBytes = nil, nil, nil
	tracker.uploadStart = time.Time{}
	tracker.mu.Unlock()
}

// guidedVerified records bytes only after successful verification.
func guidedVerified(ctx context.Context, bytes int64) {
	tracker := guidedTracker(ctx)
	if tracker == nil || bytes < 0 {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if tracker.value.ItemBytes == nil {
		return
	}
	var total int64
	if tracker.value.VerifiedBytes != nil {
		total = *tracker.value.VerifiedBytes
	}
	limit := int64(math.MaxInt64)
	if *tracker.value.ItemBytes <= math.MaxInt64/3 {
		limit = *tracker.value.ItemBytes * 3
	}
	if bytes > limit-total {
		bytes = limit - total
	}
	total += bytes
	guidedStageBytes(&tracker.stageStats[guidedStageIndex("verifying")], bytes)
	tracker.value.VerifiedBytes = &total
	tracker.value.UpdatedAt = time.Now().UTC()
}

func guidedOperation(ctx context.Context, operation string, check bool) {
	tracker := guidedTracker(ctx)
	if tracker == nil {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	tracker.value.Operation = operation
	tracker.value.UpdatedAt = time.Now().UTC()
	if check {
		count := 0
		if tracker.value.Checks != nil {
			count = *tracker.value.Checks
		}
		if count < math.MaxInt {
			count++
		}
		tracker.value.Checks = &count
	}
}

// Heartbeat records a successful lease renewal for the same attempt only.
func (registry *GuidedProgressRegistry) Heartbeat(jobID, attemptID string, at time.Time) {
	if registry == nil || at.IsZero() {
		return
	}
	registry.mu.Lock()
	tracker := registry.active[jobID]
	if tracker != nil && tracker.attemptID == attemptID {
		tracker.mu.Lock()
		at = at.UTC()
		tracker.value.HeartbeatAt = &at
		tracker.mu.Unlock()
	}
	registry.mu.Unlock()
}

func guidedSSHObservation(ctx context.Context, elapsed time.Duration, err error) {
	tracker := guidedTracker(ctx)
	if tracker == nil {
		return
	}
	if elapsed < 0 {
		elapsed = 0
	}
	ms := elapsed.Milliseconds()
	tracker.mu.Lock()
	tracker.value.SSHConnectMS = &ms
	tracker.value.UpdatedAt = time.Now().UTC()
	if err == nil {
		tracker.value.NetworkIssue = ""
		if elapsed >= 10*time.Second {
			tracker.value.NetworkIssue = "slow_connection"
		}
	}
	tracker.mu.Unlock()
	guidedNetworkError(ctx, err)
}

func guidedNetworkError(ctx context.Context, err error) {
	tracker := guidedTracker(ctx)
	if tracker == nil || err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return
	}
	var operationError *net.OpError
	if errors.Is(err, context.DeadlineExceeded) && !errors.As(err, &operationError) && !errors.Is(err, sftp.ErrSSHFxConnectionLost) {
		return
	}
	issue := ""
	var networkError net.Error
	switch {
	case errors.Is(err, sftp.ErrSSHFxConnectionLost), errors.Is(err, net.ErrClosed), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, syscall.ECONNREFUSED):
		issue = "disconnected"
	case errors.As(err, &networkError) && networkError.Timeout():
		issue = "timeout"
	}
	if issue == "" {
		return
	}
	tracker.mu.Lock()
	tracker.value.NetworkIssue, tracker.value.UpdatedAt = issue, time.Now().UTC()
	tracker.mu.Unlock()
}

type guidedObservedWriter struct {
	writer  io.Writer
	tracker *guidedProgressTracker
	counter *int64
}

func guidedUploadWriter(ctx context.Context, w io.Writer) io.Writer {
	tracker := guidedTracker(ctx)
	if tracker == nil {
		return w
	}
	tracker.mu.Lock()
	zero := int64(0)
	tracker.value.TransferredBytes = &zero
	tracker.uploadStart = time.Now()
	tracker.setStageLocked("uploading")
	tracker.mu.Unlock()
	return &guidedObservedWriter{writer: w, tracker: tracker, counter: &zero}
}

func (writer *guidedObservedWriter) Write(buffer []byte) (int, error) {
	n, err := writer.writer.Write(buffer)
	if n > 0 {
		writer.tracker.mu.Lock()
		if writer.tracker.value.TransferredBytes == writer.counter {
			*writer.counter += int64(n)
			guidedStageBytes(&writer.tracker.stageStats[guidedStageIndex("uploading")], int64(n))
			writer.tracker.value.UpdatedAt = time.Now().UTC()
		}
		writer.tracker.mu.Unlock()
	}
	return n, err
}

func validGuidedProgressStage(stage string) bool {
	switch stage {
	case "preparing", "uploading", "verifying", "publishing", "starting", "checking":
		return true
	}
	return false
}

// saveGuidedFinalProgress is best effort and cannot change the execution outcome.
// It retains the final observation for expiry settlement or other terminal paths
// that did not write a delivery receipt themselves.
func (coordinator *WorkerCoordinator) saveGuidedFinalProgress(ctx context.Context, claim RecoveryWorkerClaim) {
	if guidedTracker(ctx) == nil || coordinator == nil || coordinator.db == nil || coordinator.now == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if !claim.AbsoluteDeadline.IsZero() && !coordinator.now().Before(claim.AbsoluteDeadline) {
		// Settle while the attempt's last observation is still in the registry.
		if err := coordinator.settleExpiredGuidedJob(ctx, claim.JobID); err != nil && !errors.Is(err, errRecoveryWorkerClaimConflict) {
			logger.Module("backupasset.recovery").Warn().Str("stage", "final_expiry_settlement").Str("job_id", claim.JobID).Msg("恢复作业到期结算失败")
		}
	}
	if err := coordinator.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var job model.BackupAssetRecoveryJob
		result := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Select("id", "state").Where("id = ?", claim.JobID).Find(&job)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return nil
		}
		switch JobState(job.State) {
		case JobStateSucceeded, JobStateFailed, JobStateCanceled, JobStateNeedsAttention:
		default:
			return nil
		}
		var attempt model.BackupAssetRecoveryAttempt
		result = tx.Where("id = ? AND job_id = ? AND owner_id = ? AND fence = ?", claim.AttemptID, claim.JobID, claim.WorkerID, claim.AttemptFence).Find(&attempt)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return nil
		}
		var newer int64
		if err := tx.Model(&model.BackupAssetRecoveryAttempt{}).Where("job_id = ? AND id <> ? AND created_at >= ?", claim.JobID, claim.AttemptID, attempt.CreatedAt).Count(&newer).Error; err != nil {
			return err
		}
		if newer != 0 {
			return nil
		}
		var delivery model.BackupAssetRecoveryDelivery
		result = tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where("job_id = ?", claim.JobID).Find(&delivery)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return nil
		}
		receipts, err := readGuidedReceipts(delivery)
		if err != nil {
			return err
		}
		// A terminal transaction may already have retained its final snapshot.
		// A late executor must not replace that observation after settlement.
		if receipts.Progress != nil {
			return nil
		}
		receipts.Progress = guidedTracker(ctx).snapshot()
		encoded, err := json.Marshal(receipts)
		if err != nil {
			return err
		}
		sealed, err := secure.EncryptIfNeeded(string(encoded))
		if err != nil {
			return err
		}
		return tx.Model(&model.BackupAssetRecoveryDelivery{}).Where("job_id = ? AND revision = ? AND phase = ?", delivery.JobID, delivery.Revision, delivery.Phase).UpdateColumn("encrypted_execution_receipts", sealed).Error
	}); err != nil {
		logger.Module("backupasset.recovery").Warn().Str("stage", "final_progress").Str("job_id", claim.JobID).Msg("恢复进度保存失败")
	}
}

// GuidedReceiptProgress projects only well-formed optional diagnostics from an existing receipt.
func GuidedReceiptProgress(delivery model.BackupAssetRecoveryDelivery) *GuidedProgress {
	receipts, err := readGuidedReceipts(delivery)
	if err != nil || !validGuidedReceiptProgress(receipts.Progress) {
		return nil
	}
	p := receipts.Progress
	p.StartedAt, p.DeadlineAt, p.UpdatedAt = p.StartedAt.UTC(), p.DeadlineAt.UTC(), p.UpdatedAt.UTC()
	return p
}

func validGuidedReceiptProgress(p *GuidedProgress) bool {
	if p == nil || !validGuidedProgressStage(p.Stage) || p.StartedAt.IsZero() || p.DeadlineAt.IsZero() || p.UpdatedAt.IsZero() ||
		(p.AttemptID != "" && backupasset.ValidateOpaqueID(p.AttemptID) != nil) ||
		(p.TransferConfirmedBytes != nil && (*p.TransferConfirmedBytes < 0 || *p.TransferConfirmedBytes > recoveryAPIMaxSafeInteger)) ||
		(p.ItemIndex != nil && *p.ItemIndex < 1) || (p.ItemBytes != nil && *p.ItemBytes < 0) ||
		(p.TransferredBytes != nil && *p.TransferredBytes < 0) || (p.BytesPerSecond != nil && *p.BytesPerSecond < 0) ||
		(p.SSHConnectMS != nil && *p.SSHConnectMS < 0) || (p.VerifiedBytes != nil && *p.VerifiedBytes < 0) ||
		(p.Checks != nil && *p.Checks < 0) || len(p.Events) > guidedProgressEventLimit {
		return false
	}
	for _, event := range p.Events {
		if !validGuidedProgressStage(event.Stage) || event.At.IsZero() {
			return false
		}
	}
	switch p.Operation {
	case "", "inspect", "prepare", "publish", "describe", "resolve_image", "create_network", "create_container", "connect", "start", "check", "compose_up":
	default:
		return false
	}
	switch p.NetworkIssue {
	case "", "slow_connection", "disconnected", "timeout":
		return true
	default:
		return false
	}
}
