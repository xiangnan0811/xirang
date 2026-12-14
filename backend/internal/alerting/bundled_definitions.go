package alerting

import (
	"context"
	"errors"
	"sync"
	"time"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

const (
	bundledDefinitionsWarningCode = "XR-CLAMAV-DEFINITIONS-EXPIRING"
	bundledDefinitionsStaleCode   = "XR-CLAMAV-DEFINITIONS-STALE"
)

// The official bundled supervisor has one observer per Core process. Serialize
// its observations, including transitions between warning and stale states.
var bundledDefinitionsMu sync.Mutex

// ReconcileBundledDefinitions records the health of the verified active daily
// database. Download errors are deliberately not inputs: a fresh active database
// remains usable even when an individual update check fails.
func (d *Dispatcher) ReconcileBundledDefinitions(ctx context.Context, enabled bool, builtAt time.Time, valid bool, now time.Time) error {
	if d == nil || d.DB == nil {
		return errors.New("alert persistence unavailable")
	}
	bundledDefinitionsMu.Lock()
	defer bundledDefinitionsMu.Unlock()

	var code, severity, message string
	if enabled {
		switch {
		case !valid || builtAt.IsZero() || builtAt.After(now) || !now.Before(builtAt.Add(7*24*time.Hour)):
			code, severity, message = bundledDefinitionsStaleCode, "critical", "内置病毒库已过期或无法验证，病毒扫描暂不可用"
		case !now.Before(builtAt.Add(5 * 24 * time.Hour)):
			code, severity, message = bundledDefinitionsWarningCode, "warning", "内置病毒库即将过期，请检查更新状态"
		}
	}

	var created model.Alert
	err := d.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		query := tx.Model(&model.Alert{}).Where("node_id = ? AND error_code IN ? AND status IN ?", 0,
			[]string{bundledDefinitionsWarningCode, bundledDefinitionsStaleCode}, []string{"open", "acked"})
		if code != "" {
			query = query.Where("error_code <> ?", code)
		}
		if err := query.Updates(map[string]interface{}{"status": "resolved", "retryable": false, "last_notified_at": now}).Error; err != nil {
			return err
		}
		if code == "" {
			return nil
		}
		var existing model.Alert
		result := tx.Where("node_id = ? AND error_code = ? AND status IN ?", 0, code, []string{"open", "acked"}).Limit(1).Find(&existing)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 0 {
			return nil
		}
		created = model.Alert{NodeID: 0, NodeName: "localhost", Severity: severity, Status: "open",
			ErrorCode: code, Message: message, Retryable: false, TriggeredAt: now,
			DeliveryDecision: model.AlertDeliveryDecisionPending}
		return tx.Create(&created).Error
	})
	if err != nil || created.ID == 0 {
		return err
	}
	alertsTotal.WithLabelValues(created.Severity).Inc()
	return d.dispatchCreatedAlert(&created)
}
