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

	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"

	"github.com/pkg/sftp"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GuidedProgress is observational only; durable job and delivery outcomes remain authoritative.
type GuidedProgress struct {
	Stage            string    `json:"stage"`
	StartedAt        time.Time `json:"started_at"`
	DeadlineAt       time.Time `json:"deadline_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	ItemIndex        *int      `json:"item_index,omitempty"`
	ItemBytes        *int64    `json:"item_bytes,omitempty"`
	TransferredBytes *int64    `json:"transferred_bytes,omitempty"`
	BytesPerSecond   *int64    `json:"bytes_per_second,omitempty"`
	SSHConnectMS     *int64    `json:"ssh_connect_ms,omitempty"`
	NetworkIssue     string    `json:"network_issue,omitempty"`
}

type guidedProgressContextKey struct{}
type guidedProgressRegistryKey struct{}

type guidedProgressTracker struct {
	mu          sync.Mutex
	value       GuidedProgress
	uploadStart time.Time
	attemptID   string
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
	if value.ItemIndex != nil {
		n := *value.ItemIndex
		value.ItemIndex = &n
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
	now := time.Now().UTC()
	tracker := &guidedProgressTracker{attemptID: claim.AttemptID, value: GuidedProgress{Stage: "preparing", StartedAt: admittedAt.UTC(), UpdatedAt: now, DeadlineAt: claim.AbsoluteDeadline.UTC()}}
	registry.mu.Lock()
	registry.active[claim.JobID] = tracker
	registry.mu.Unlock()
	return context.WithValue(ctx, guidedProgressContextKey{}, tracker), func() {
		registry.mu.Lock()
		if registry.active[claim.JobID] == tracker {
			delete(registry.active, claim.JobID)
		}
		registry.mu.Unlock()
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
	if tracker.value.Stage == "uploading" && stage != "uploading" && tracker.value.TransferredBytes != nil && !tracker.uploadStart.IsZero() {
		tracker.value.BytesPerSecond = guidedUploadRate(*tracker.value.TransferredBytes, time.Since(tracker.uploadStart))
	}
	tracker.value.Stage, tracker.value.UpdatedAt = stage, time.Now().UTC()
	tracker.mu.Unlock()
}

func guidedItem(ctx context.Context, index int, size int64) {
	tracker := guidedTracker(ctx)
	if tracker == nil || index < 1 || size < 0 {
		return
	}
	tracker.mu.Lock()
	tracker.value.ItemIndex, tracker.value.ItemBytes = &index, &size
	tracker.value.TransferredBytes, tracker.value.BytesPerSecond = nil, nil
	tracker.value.Stage, tracker.value.UpdatedAt = "preparing", time.Now().UTC()
	tracker.uploadStart = time.Time{}
	tracker.mu.Unlock()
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
	tracker.value.Stage, tracker.value.UpdatedAt = "uploading", time.Now().UTC()
	tracker.value.TransferredBytes = &zero
	tracker.uploadStart = time.Now()
	tracker.mu.Unlock()
	return &guidedObservedWriter{writer: w, tracker: tracker, counter: &zero}
}

func (writer *guidedObservedWriter) Write(buffer []byte) (int, error) {
	n, err := writer.writer.Write(buffer)
	if n > 0 {
		writer.tracker.mu.Lock()
		if writer.tracker.value.TransferredBytes == writer.counter {
			*writer.counter += int64(n)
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
		_ = coordinator.settleExpiredGuidedJob(ctx, claim.JobID)
	}
	_ = coordinator.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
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
	})
}

// GuidedReceiptProgress projects only well-formed optional diagnostics from an existing receipt.
func GuidedReceiptProgress(delivery model.BackupAssetRecoveryDelivery) *GuidedProgress {
	receipts, err := readGuidedReceipts(delivery)
	if err != nil || receipts.Progress == nil {
		return nil
	}
	p := receipts.Progress
	if !validGuidedProgressStage(p.Stage) || p.StartedAt.IsZero() || p.DeadlineAt.IsZero() || p.UpdatedAt.IsZero() ||
		(p.ItemIndex != nil && *p.ItemIndex < 1) || (p.ItemBytes != nil && *p.ItemBytes < 0) ||
		(p.TransferredBytes != nil && *p.TransferredBytes < 0) || (p.BytesPerSecond != nil && *p.BytesPerSecond < 0) ||
		(p.SSHConnectMS != nil && *p.SSHConnectMS < 0) {
		return nil
	}
	switch p.NetworkIssue {
	case "", "slow_connection", "disconnected", "timeout":
	default:
		return nil
	}
	p.StartedAt, p.DeadlineAt, p.UpdatedAt = p.StartedAt.UTC(), p.DeadlineAt.UTC(), p.UpdatedAt.UTC()
	return p
}
