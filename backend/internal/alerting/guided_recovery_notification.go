package alerting

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GuidedRecoveryNotificationPrefix identifies private delivery receipts. The
// suffix is a one-way digest; the alert contains no recovery identifiers.
const GuidedRecoveryNotificationPrefix = "XR-GUIDED-NOTICE-"

const guidedRecoveryNoticeText = "息壤有恢复结果，请登录备份 → 恢复查看"

func GuidedRecoveryNotificationCode(jobID string) string {
	sum := sha256.Sum256([]byte("guided-recovery-notification:" + jobID))
	return GuidedRecoveryNotificationPrefix + hex.EncodeToString(sum[:16])
}

type GuidedRecoveryNotificationWorker struct {
	db           *gorm.DB
	done         chan struct{}
	enrolledAt   time.Time
	lastScan     time.Time
	lastFullScan time.Time
}

func NewGuidedRecoveryNotificationWorker(db *gorm.DB) *GuidedRecoveryNotificationWorker {
	return &GuidedRecoveryNotificationWorker{db: db, done: make(chan struct{}), enrolledAt: time.Now().UTC()}
}

func (worker *GuidedRecoveryNotificationWorker) Run(ctx context.Context) {
	defer close(worker.done)
	worker.tick(ctx)
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			worker.tick(ctx)
		}
	}
}

// Initialize records the upgrade baseline before recovery workers start.
func (worker *GuidedRecoveryNotificationWorker) Initialize(ctx context.Context) error {
	if worker == nil || worker.db == nil {
		return errors.New("guided recovery notification persistence unavailable")
	}
	return worker.enroll(ctx)
}

func (worker *GuidedRecoveryNotificationWorker) Shutdown(ctx context.Context) error {
	select {
	case <-worker.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (worker *GuidedRecoveryNotificationWorker) tick(ctx context.Context) {
	if err := worker.reconcile(ctx); err != nil && ctx.Err() == nil {
		logger.Module("alerting").Warn().Msg("恢复通知处理暂不可用")
	}
}

// Existing terminal jobs are recorded as already read with no external
// delivery during enrollment. The marker and receipts commit together.
func (worker *GuidedRecoveryNotificationWorker) enroll(ctx context.Context) error {
	return worker.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		marker := model.SystemSetting{Key: settings.GuidedRecoveryEnrollmentKey, Value: worker.enrolledAt.Format(time.RFC3339Nano), UpdatedAt: worker.enrolledAt}
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&marker)
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		var ids []string
		if err := guidedTerminalJobs(tx).Where("j.updated_at < ?", worker.enrolledAt).Where(`COALESCE((
			SELECT a.closed_at FROM backup_asset_recovery_attempts AS a
			WHERE a.job_id = j.id AND a.created_at = (SELECT MAX(a2.created_at) FROM backup_asset_recovery_attempts AS a2 WHERE a2.job_id = j.id)
			AND 1 = (SELECT COUNT(*) FROM backup_asset_recovery_attempts AS a3 WHERE a3.job_id = j.id AND a3.created_at = a.created_at)
		), j.updated_at) < ?`, worker.enrolledAt).Pluck("j.id", &ids).Error; err != nil {
			return err
		}
		for _, id := range ids {
			if err := createGuidedRecoveryReceipt(tx, id, true); err != nil {
				return err
			}
		}
		return nil
	})
}

func guidedTerminalJobs(db *gorm.DB) *gorm.DB {
	return db.Table("backup_asset_recovery_jobs AS j").
		Joins("JOIN backup_asset_recovery_deliveries AS d ON d.job_id = j.id").
		Joins("JOIN backup_asset_recovery_plans AS p ON p.id = j.plan_id AND p.requester_id = d.requester_id").
		Where("p.endpoint = ? AND j.state IN ?", "/api/v1/recovery-plans/guided", []string{"succeeded", "failed", "needs_attention", "canceled"})
}

func createGuidedRecoveryReceipt(tx *gorm.DB, jobID string, historical bool) error {
	var locked struct{ ID string }
	result := tx.Table("backup_asset_recovery_jobs").Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", jobID).Scan(&locked)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return gorm.ErrRecordNotFound
	}
	code := GuidedRecoveryNotificationCode(jobID)
	var count int64
	if err := tx.Model(&model.Alert{}).Where("node_id = ? AND error_code = ?", 0, code).Count(&count).Error; err != nil || count != 0 {
		return err
	}
	now := time.Now().UTC()
	decision, tags := model.AlertDeliveryDecisionPending, "[]"
	if historical {
		decision, tags = model.AlertDeliveryDecisionNoChannel, `["read"]`
	}
	// Node deletion must not erase the durable deduplication receipt.
	return tx.Create(&model.Alert{NodeID: 0, NodeName: "", Severity: "warning", Status: "resolved", ErrorCode: code,
		Message: guidedRecoveryNoticeText, TriggeredAt: now, Tags: tags, DeliveryDecision: decision}).Error
}

// Resolve the target solely for the silence decision. The receipt and every
// external payload remain independent of the target node.
func (d *Dispatcher) guidedRecoverySilenceNode(code string) (uint, error) {
	var jobs []struct {
		ID           string
		TargetNodeID uint
	}
	err := d.DB.Table("backup_asset_recovery_jobs AS j").Select("j.id, p.target_node_id").
		Joins("JOIN backup_asset_recovery_plans AS p ON p.id = j.plan_id").
		Joins("JOIN backup_asset_recovery_deliveries AS delivery ON delivery.job_id = j.id AND delivery.requester_id = p.requester_id").
		Where("p.endpoint = ?", "/api/v1/recovery-plans/guided").Scan(&jobs).Error
	if err != nil {
		return 0, err
	}
	for _, job := range jobs {
		if GuidedRecoveryNotificationCode(job.ID) == code && job.TargetNodeID != 0 {
			return job.TargetNodeID, nil
		}
	}
	return 0, errors.New("guided notification routing unavailable")
}

func (worker *GuidedRecoveryNotificationWorker) reconcile(ctx context.Context) error {
	if worker == nil || worker.db == nil {
		return errors.New("guided recovery notification persistence unavailable")
	}
	if err := worker.enroll(ctx); err != nil {
		return err
	}
	// Incremental passes avoid repeatedly loading old terminal history. A
	// periodic full pass also catches transactions that commit late with an
	// updated_at from before the prior scan, and restarts always start full.
	scanStarted := time.Now().UTC()
	full := worker.lastFullScan.IsZero() || scanStarted.Sub(worker.lastFullScan) >= time.Minute
	query := guidedTerminalJobs(worker.db.WithContext(ctx))
	if !full {
		query = query.Where("j.updated_at >= ?", worker.lastScan)
	}
	var ids []string
	if err := query.Pluck("j.id", &ids).Error; err != nil {
		return err
	}
	wantedCodes := make([]string, 0, len(ids))
	for _, id := range ids {
		wantedCodes = append(wantedCodes, GuidedRecoveryNotificationCode(id))
	}
	existing := make(map[string]struct{}, len(wantedCodes))
	for start := 0; start < len(wantedCodes); start += 400 {
		end := min(start+400, len(wantedCodes))
		var codes []string
		if err := worker.db.WithContext(ctx).Model(&model.Alert{}).Where("node_id = ? AND error_code IN ?", 0, wantedCodes[start:end]).Pluck("error_code", &codes).Error; err != nil {
			return err
		}
		for _, code := range codes {
			existing[code] = struct{}{}
		}
	}
	var firstErr error
	for _, id := range ids {
		if _, ok := existing[GuidedRecoveryNotificationCode(id)]; ok {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := worker.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return createGuidedRecoveryReceipt(tx, id, false)
		})
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr == nil {
		worker.lastScan = scanStarted
		if full {
			worker.lastFullScan = scanStarted
		}
	}
	return firstErr
}
